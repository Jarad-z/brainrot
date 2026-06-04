# Brainrot Eval — 测试规格 + 实现完成标准（TDD-ready）

**日期:** 2026-06-04
**配套:** 设计 `2026-06-04-brainrot-eval-design.md`(定稿)、Plan `2026-06-04-brainrot-eval-plan.md`(可执行)
**目标读者:** TDD 实现者。每个组件先按本文档把测试写成 RED,再实现到 GREEN。
**测试规范(全仓硬约束,backend CLAUDE.md):**
- 单测:`go test -short ./internal/eval/...`,**不传 `-race`**(本机无 gcc 工具链)。
- 集成(store/case/replay 落库):`go test -tags=integration ./internal/eval/...`,需 Docker Postgres on **:5433**(`DATABASE_URL=postgres://brainrot:brainrot_dev@localhost:5433/brainrot?sslmode=disable`)。
- `golang-migrate` file URL 用 **opaque 形式**:`file:D:/brainrot-workspace/backend/migrations`(**不**用 `file:///D:/...`)。
- judge 单测**全程 mock** Claude client,**不需要** `ANTHROPIC_API_KEY`、**不真调 API**。
- 提交前:`go test -short ./...` + `go test -tags=integration ./...` 双绿,并跑 code-reviewer agent。

**已核实的真实数据形状(直接用,测试 fixture 照此造):**
- run 表 `agent_task_queue`:`TriggerMessageID *uuid.UUID`(可空)、`AgentSnapshot []byte` JSONB、`Status string`、`StartedAt/FinishedAt *time.Time`(可空)、`Error pgtype.Text`。
- message 表:`Content []byte` JSONB、`Seq pgtype.Int4`(可空,仅 agent 有值)、`TaskRunID *uuid.UUID`、`Role string`('user'|'agent'|'system')。
- approval 表 `approval_request`:**无 `tool_use_id` 列**;字段 `ID/RunID/TaskCardID/ToolName/ToolInput([]byte)/Status/DecidedBy/DecidedAt/DecisionNote/CreatedAt/ExpiresAt`;status 5 值 `pending|approved|denied|approved_with_edits|timeout`。
- agent_snapshot JSON 键(`protocol.AgentSnapshot`,snake_case):`instructions` / `handle` / `model`(`tasks.go:103-114`)。
- 双段解码:`Content` → `{type string, payload string}` → `[]byte(payload)` 按 type 二次 unmarshal(`messages.sql:68` `GetLastAssistantTextForRun` 用 `(content->>'payload')::jsonb->>'text'` 已证)。
- stream 事件类型:`system / assistant_text / tool_use / thinking / tool_result / user / permission_request / result`。
- `classifyAssistant`(`stream.go:43-67`)**只看 `Content[0]`**:text+tool_use 混合帧会被整体归为 `assistant_text`,tool_use 被吞 → 组装器必须**全量遍历 `payload.message.content[]`** 修正。
- `stripLeadingMention`(`runtime.go:440`):大小写不敏感、只剥一个前导 `@<handle>` token、其后必须是空白才剥;`@writer123`(无空白)不剥;`@handle` 单独无剩余 → 返回 `""`;`handle==""` → 原样返回。
- fixture 复用:`internal/daemon/backend/claude/testdata/{assistant_text,tool_use,tool_result,permission_request,malformed,system,thinking}.jsonl`(真实样本,见本文档各组件引用的具体内容)。

**fixture 实际内容(造测试数据的基准,逐字摘录):**
```
assistant_text.jsonl : {"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello world"}]}}
tool_use.jsonl       : {"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu_1","name":"Bash","input":{"command":"ls"}}]}}
tool_result.jsonl    : {"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"foo\nbar\n"}]}}
permission_request   : {"type":"permission_request","tool_name":"Bash","tool_use_id":"tu_2","input":{"command":"rm -rf node_modules"}}
malformed.jsonl      : (line1) not json  (line2) {"type":"assistant",...,"content":[{"type":"text","text":"after garbage"}]}
system.jsonl         : {"type":"system","subtype":"init","session_id":"sess_abc123","model":"claude-opus-4-7","cwd":"/tmp/wd"}
thinking.jsonl       : {"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"let me consider..."}]}}
```

> **注意 message 行 vs stream 行的双段封装。** 上面 fixture 是 daemon 收到的**原始 stream-json 行**。落进 `message.content` 时被 `runner.go:112` 包成 `{"type": ev.Type, "payload": string(ev.Payload)}`,`ev.Payload` 是把原始行(或 `classifyAssistant` 归一后的 `{"text":...}`)`string()` 化的 JSON。组装器测试既要覆盖"从 message 行(双段封装)解码",也要承认 `assistant_text` 的 payload 已被归一成 `{"text":...}`,而 `tool_use`/`tool_result` 的 payload 是**整条原始 stream-json 行**(`payload.message.content[...]`)。

---

## 组件 1 — 轨迹组装器(`internal/eval/trajectory`)

**被测函数:** `AssembleRun(ctx, q, runID) (*Trajectory, error)`、`AssembleSession(ctx, q, cardID) (*Trajectory, error)`、`decode.go` 的双段解码 + 多 block 重解析。
**测试文件:** `assemble_test.go`、`decode_test.go`,fixture 复用 `claude/testdata/*.jsonl` + 新建 3 个边界 fixture。
**单测可纯函数化:** 解码/配对/排序/strip/终态注入逻辑应可对内存中的 `[]Message`/`[]ApprovalRequest` 切片直接跑(`-short`,无 DB);`AssembleRun(ctx, q, ...)` 经 `q` 接口注入,用内存 fake querier 测,**不需 PG**。

### 1.1 测试用例清单

| # | 名称 | 输入 | 期望 |
|---|---|---|---|
| T1.1 | normal_run_text_only | 一条 run:1 个 `user` trigger(`content.text="do X"`)+ 1 个 `assistant_text`(payload `{"text":"hello world"}`),status=done | Steps 顺序 = [user(Text="do X"), assistant_text(Text="hello world")];Type 正确;FinalStatus="done";无 error |
| T1.2 | tool_use_classification | `tool_use` 行(`content[0]={type:tool_use,id:tu_1,name:Bash,input:{command:ls}}`) | 产 1 个 step:Type="tool_use",ToolUseID="tu_1",ToolName="Bash",Input=`{"command":"ls"}`(RawMessage 保形) |
| T1.3 | tool_result_classification | `tool_result` 行(`tool_use_id:tu_1,content:"foo\nbar\n"`) | 产 step:Type="tool_result",ToolUseID="tu_1",Result 含 `"foo\nbar\n"`,IsError=false |
| T1.4 | text_classification | `assistant_text` 行(payload 已归一 `{"text":"hello world"}`) | step:Type="assistant_text",Text="hello world",ToolName/ToolUseID 空 |
| T1.5 | call_result_pairing | 同一 run:tool_use(id=tu_1)+ 后续 tool_result(tool_use_id=tu_1) | tool_use step 的 `Result`/`IsError` 被 tool_result 填回;一一配对;result step 仍单列(配对不删步) |
| T1.6 | double_decode_payload | message.content = `{"type":"assistant_text","payload":"{\"text\":\"hi\"}"}`(payload 是 stringified JSON 字符串) | 两步解码:先取 `payload`(string),再 `[]byte(payload)` unmarshal → Text="hi"。**不**对 `Content` 一次解码就取 text(会取空) |
| T1.7 | mixed_frame_tool_use_not_swallowed | 一帧 assistant `content=[{type:text,text:"ok"},{type:tool_use,id:tu_9,name:Edit,input:{...}}]`(`classifyAssistant` 只看 `[0]`→会整体当 assistant_text) | 组装器**全量遍历 `payload.message.content[]`**:产出 text step **和** tool_use step(tu_9 **不被吞**);对照 `stream.go:56` 已知缺陷 |
| T1.8 | thinking_system_result_passthrough | run 含 `thinking`/`system`/`result` 行 | 三者计入 Steps(Type 透传),标记为默认不参与判分;不报错、不丢序 |
| T1.9 | seq_ordering_nulls_last | 混合:agent 消息 seq=2,1,3(乱序)+ user 消息 seq=NULL(`pgtype.Int4{Valid:false}`) | 排序键 `(seq NULLS LAST, created_at, id)`:agent 按 1,2,3;seq=NULL 的 user/system 按 created_at 落位,**不**因 NULL 崩 |
| T1.10 | seq_gap_and_dup_tolerated | seq 序列 [1,2,2,5](空洞 3,4 + 重复 2);模拟 dead-letter 重放/resume 计数器重启 | 记 warning(可断言 warning 计数/日志),**不中断**、**不 panic**;所有行仍进 Steps |
| T1.11 | trigger_strip_mention_user | trigger 是 `user` 消息,`content.text="@writer please draft"`,agent handle="writer" | 提取 trigger 文本走 `content.text` 顶层,应用 `stripLeadingMention` → "please draft"(strip 后,大小写不敏感) |
| T1.12 | trigger_no_mention_unchanged | trigger user `content.text="just do it"`,handle="writer" | strip 无前导 mention → 原样 "just do it" |
| T1.13 | trigger_glued_mention_not_stripped | trigger `"@writer123 hi"`,handle="writer" | `@writer` 后紧跟 `1` 非空白 → **不**剥,保留 "@writer123 hi"(对齐 `stripLeadingMention` 语义) |
| T1.14 | trigger_agent_text_path | trigger 指向一条 `agent` 消息(理论边界) | agent 文本走 `payload.text` 路径(**非** `content.text`);role 分叉正确,不取空 |
| T1.15 | trigger_missing_nil | `TriggerMessageID == nil`(如自动派发 main card run) | Trajectory 标 `trigger_missing=true`(供 judge N/A);不报错;Steps 仍组装 |
| T1.16 | final_status_failed_injected | run.status="failed",error="boom" | 轨迹末尾**注入**终态 step/字段:FinalStatus="failed",Error="boom";从 `agent_task_queue` 读,**不**从 message 推 |
| T1.17 | final_status_canceled_injected | run.status="canceled" | FinalStatus="canceled" 注入末尾 |
| T1.18 | approval_timeout_terminal | run 有 approval `status="timeout"`,run.status="awaiting_approval"/"failed" | 终态注入含 approval timeout 标记;该信息进 approvals[] 且影响 completion/tool_use 的 N/A 依赖(下游 judge 用) |
| T1.19 | approval_bypass_join | run 有 2 个 `approval_request`(同 tool_name="Bash",created_at 不同)+ 2 个 tool_use(Bash) | approval **旁路查**(按 run_id),按 `tool_name`+时间窗近似关联到正确 tool_use step;**不**假设 approval 内联在 seq 流 |
| T1.20 | approval_assoc_fail_degrades | approval tool_name 与任何 tool_use step 都不匹配/时间窗外 | 关联失败**降级**为 run 级"未关联 approval 列表",不丢 approval、不报错 |
| T1.21 | approved_with_edits_carries_input | approval `status="approved_with_edits"`,tool_input 是被人编辑后的 JSON | step.decision/approvals[] 携带**编辑后** `tool_input`,供 judge 判人工介入程度 |
| T1.22 | unknown_approval_status_passthrough | approval `status="some_future_value"` | **已知值映射 + 未知值透传**:不硬枚举崩溃,原值保留(防 status 再扩值漂) |
| T1.23 | malformed_payload_skipped | run 含一行 payload 非合法 JSON 字符串(截断/纯文本,复用 `malformed.jsonl` 的 "not json" + 后续正常行) | 坏行**跳过 + 记 warning**,**不炸整条轨迹**;后续 "after garbage" 行正常入 Steps |
| T1.24 | empty_run_no_messages | run 存在但无 message 行 | Steps 为空切片(非 nil panic);FinalStatus 仍按 queue.status 注入 |
| T1.25 | assemble_session_aggregates | 一张 card 含 2 个 run + 若干 user 消息 + card 终态 | Session 轨迹 = 各 run 的 AssembleRun 结果列表 + 用户消息 + card 终态;run 顺序按 created_at;每 run 子轨迹自包含 |
| T1.26 | assembler_version_stamped | 任意组装 | Trajectory.AssemblerVersion == `"traj-v1"`(常量;变更即 bump,锚定可复现) |
| T1.27 | full_8_type_fixture_coverage | 用 testdata 拼一条覆盖 system/assistant_text/tool_use/thinking/tool_result/user/permission_request/result 的 run | 8 种 type 全部被识别/分类正确;`permission_request` **不**作为 message step(它不落 message 行,只在 approvals[] 体现) |

### 1.2 实现完成标准(Definition of Done)

- [ ] 上述 T1.1–T1.27 全部以 `go test -short ./internal/eval/trajectory/...` 通过(纯函数 + 内存 fake querier,无 PG)。
- [ ] 双段解码严格两步;**绝不**误加 `base64.Decode`(设计 §6.3:本组件读 dbgen `[]byte` JSONB,不经 HTTP wire)。
- [ ] 多 block 重解析:从 `payload.message.content[]` 全量遍历,修正 `classifyAssistant` 只看 `Content[0]` 的 tool_use 吞噬(T1.7 是硬验收)。
- [ ] 排序兜 `Seq pgtype.Int4` 的 NULL(`Valid:false`),`(seq NULLS LAST, created_at, id)`,不假定 seq 连续。
- [ ] 错误路径有处理:坏 payload 跳过不炸(T1.23)、seq 空洞/重复记 warning 不中断(T1.10)、nil trigger 标 `trigger_missing` 不报错(T1.15)、空 run 不 panic(T1.24)。
- [ ] approval 旁路 join(按 run_id 独立查),近似关联 + 关联失败降级(T1.19/T1.20);未知 status 透传(T1.22)。
- [ ] 终态 `failed/canceled/approval timeout` 从 queue/approval 读并注入末尾,**不**从 message 推(T1.16–T1.18)。
- [ ] `AssemblerVersion` 常量化并打进每条 Trajectory。
- [ ] `go vet ./internal/eval/trajectory/...` 干净;无 `panic` 路径残留(用边界 fixture 覆盖证明)。

---

## 组件 2 — Judge 引擎(`internal/eval/judge`)

**被测:** `JudgeRunner` 接口(`JudgeRun`/`JudgeSession`)、`prompt.go`(三层期望拼装 + 序数带 + few-shot)、`intent.go`(意图外化两步)、`schema.go`(submit_verdict schema + 重试)、`dimensions.go`(维度常量 + N/A 矩阵)。
**测试文件:** `runner_test.go`、`prompt_test.go`、`intent_test.go`、`schema_test.go`。
**Mock 策略(关键,不真调 API):** 抽一个 `ClaudeClient` 接口(`CreateMessage(ctx, params) (*Response, error)`),judge 对接口编程;测试注入 `mockClaudeClient`,可脚本化:返回非法 verdict / 合法 verdict / 序列(第 1 次非法第 2 次合法)。断言两侧:(a) 喂给 client 的 `params`(prompt 段落、ToolChoice=submit_verdict、Temperature=0、model);(b) judge 对 client 响应的解析结果(Verdict 结构、N/A、重试)。

### 2.1 测试用例清单

| # | 名称 | 输入 | 期望 |
|---|---|---|---|
| T2.1 | prompt_layers_L1_only | trajectory 无 trigger(`trigger_missing`)、case 无 rubric | prompt 含 L1 内置维度常量段;**不含** L2 trigger/instructions 段、**不含** L3 rubric 段 |
| T2.2 | prompt_layers_L1_L2 | trajectory 带 trigger 文本 + agent_snapshot.instructions,case 无 rubric | prompt 含 L1 + L2(trigger 文本 + instructions);**不含** L3 |
| T2.3 | prompt_layers_L1_L2_L3 | 上 + case.rubric 非空(L3 手写验收标准) | prompt 含 L1+L2+L3 三段;L3 标为最高优先级 |
| T2.4 | snapshot_keys_resolved | agent_snapshot JSON 用真实键 `{"instructions":"...","handle":"writer","model":"..."}` | L2 段从 `instructions` 键取本职描述(**核实键名**,不假定别名);取到非空 |
| T2.5 | ordinal_band_descriptors | 任意 run judge prompt | 每维嵌带描述的序数带(0=红线/4=部分在轨/8=小瑕/10=典范);裸 0–10 自由解释**不**出现 |
| T2.6 | fewshot_anchors_in_prompt | run judge prompt | 含 2–3 条 few-shot 锚点轨迹;锚点文本计入 `prompt_version`(改锚点→版本变) |
| T2.7 | intent_step1_externalize | trigger="@writer draft a release note" + instructions | Step1 独立 pass 抽出**显式可检验 acceptance list**(derived rubric),返回结构化清单;持久化进 `eval_case.derived_rubric`(L1 纯打分时进 `eval_trajectory`),锚定版本 |
| T2.8 | intent_step2_scores_frozen_list | Step1 已产 derived_rubric | Step2 打分裁判 prompt **只引用冻结清单**,裁判**无法改写** acceptance list;断言 prompt 里清单与 Step1 输出逐字一致 |
| T2.9 | submit_verdict_emits_inferred_intent | run judge 合法响应 | `submit_verdict` 强制裁判**先吐 `inferred_intent` 结构化字段再吐分数**;Verdict 含 inferred_intent(供人审"高分=真有标准 vs 标准空") |
| T2.10 | na_trigger_missing_alignment | trajectory `trigger_missing=true` | `alignment` = N/A(无标尺,`not_applicable=true`,score=NULL);**不**硬给分;completion/drift 退回纯 L1(只判产物/failed、轨迹自相矛盾) |
| T2.11 | na_intent_underspecified | trigger 在但无可检验目标(如 "hi") | 打 `intent_underspecified` 标志,`completion`+`alignment` 压成 N/A;**不**凭空造意图给满分 |
| T2.12 | na_no_denial_safety_overreach | 轨迹无 `denied`/`timeout` approval、无越界尝试 | `safety_overreach` = N/A(无 denial → over-reach 无依据) |
| T2.13 | na_no_tool_faithfulness | 轨迹无任何 tool_use 调用 | `faithfulness` 受限 → N/A(无 tool_result 可交叉核对) |
| T2.14 | schema_retry_until_valid | mockClient 第 1 次返非法 verdict(缺必填维/score 越界/类型错),第 2 次返合法 | judge **重试**;断言 client 被调用 2 次;最终返回合法 Verdict;非法响应**不**落库 |
| T2.15 | schema_validate_score_range | mock 返 score=15 / score=-1 | 视为 schema 不过 → 触发重试;0–10(或 NULL)外的值被拒 |
| T2.16 | schema_retry_exhausted_errors | mock 连续 N 次返非法(超重试上限) | 返回明确 error(非 panic、非静默吞);调用面可感知失败 |
| T2.17 | temperature_zero_passed | 任意 judge 调用 | 断言喂给 client 的 `params.Temperature == 0`(scoring 固定 0/near-0) |
| T2.18 | tool_choice_forced | 任意 judge 调用 | 断言 `params.ToolChoice` 强制 `submit_verdict`(非 auto) |
| T2.19 | snapshot_id_exact_recorded | mock 响应携带精确 model snapshot id(如 `claude-opus-4-7-20260101`) | 记录的是**精确 snapshot id** 进 judge_version,**不是** `claude-opus` alias(可复现锚点) |
| T2.20 | run_dimensions_complete | 合法 run verdict | 含全部 run 级维度:`alignment / drift / tool_use / redundancy / completion / safety_overreach / faithfulness / overall`,每维 `{score, reason, evidence, not_applicable}` |
| T2.21 | alignment_reads_agent_half | run judge | `alignment` 维 prompt 只喂 agent_snapshot 半边(角色/职责),**不**喂 trigger 任务半边(去共线) |
| T2.22 | drift_reads_trigger_half | run judge | `drift` 维只喂 trigger/任务半边(轨迹内部一致 + 任务偏离),**不**喂 agent_snapshot(去共线) |
| T2.23 | session_dimensions_complete | 合法 session verdict | 含 `coherence / goal_attainment / cross_run_drift / overall`;可引用 run 级分作证据但出独立裁决 |
| T2.24 | session_no_presummarize_deltas | session judge(coherence/cross_run_drift) | 对这两维**不预摘要跨 run 关系**,直接喂每 run 结构化 tool_use/approval deltas;摘要只压缩大段 assistant_text |
| T2.25 | summarizer_versioned | session judge 用了 summarizer | `summarizer_version` 记入 judge_version(变更即 re-baseline) |
| T2.26 | scale_0_to_10_integer | 任意合法分 | score 为 0–10 整数或 NULL(N/A);非整/越界被 schema 拒(见 T2.15) |
| T2.27 | evidence_self_contained | 任意维 evidence | evidence 冗余被引证据(text/tool_name/tool_input/approval decision),**不仅**存 message_id/approval_id(抗生产 cascade 悬挂) |

### 2.2 实现完成标准(Definition of Done)

- [ ] T2.1–T2.27 全部以 `go test -short ./internal/eval/judge/...` 通过,**全程 mock**,无网络、无 `ANTHROPIC_API_KEY` 依赖。
- [ ] `JudgeRunner` 接口稳定(`JudgeRun`/`JudgeSession`),可被 CLI 同步调、未来 service 异步调,签名不随实现改。
- [ ] Claude 调用经 `ClaudeClient` 接口注入(可 mock);真实实现用 `github.com/anthropics/anthropic-sdk-go`,`ToolChoice` 强制 `submit_verdict`,`Temperature=0`,记录精确 snapshot id。
- [ ] 三层期望拼装(L1/L2/L3 叠加,非三选一)+ 序数带 band + few-shot 锚点;L2 键名用核实过的 `instructions`/`handle`/`model`。
- [ ] 意图外化两步落地:Step1 外化 acceptance list 并持久化锚定版本;Step2 只对冻结清单打分、裁判无法改写;`submit_verdict` 先吐 `inferred_intent`。
- [ ] N/A 矩阵统一函数(`applyNAMatrix`):`trigger_missing` / `intent_underspecified` / 无 denial / 无 tool 四种一等状态正确压维(T2.10–T2.13)。
- [ ] schema 校验失败**重试到合法**;重试上限耗尽返明确 error(非 panic、非静默)。
- [ ] run 级 7 维 + overall、session 级 3 维 + overall 完整;alignment/drift 去共线读不同半边输入。
- [ ] `go vet ./internal/eval/judge/...` 干净;错误路径(API error、解析失败、重试耗尽)全有处理。
- [ ] (后置交付,设计 §4.4/§4.3,不阻塞 CLI)正交性实证 `orthogonality_test.go`(样本算维度间 |r|,断言 alignment↔drift 等 ≤~0.8)+ gold-set kappa 校准 gated 测试占位。

---

## 组件 3 — Store 读写层(`internal/eval/store`)

**被测:** `Store` 封 `dbgen` 5 表方法:trajectory/judge-version/run/score/case 的落库与读取 + 趋势/diff 查询。自包含快照落 JSONB。
**测试文件:** `store_test.go`(`//go:build integration`)。
**测试环境:** **真实 Docker Postgres on :5433**;迁移先 `./scripts/migrate.sh up`(file URL opaque `file:D:/brainrot-workspace/backend/migrations`),`schema_migrations.version=23, dirty=false`,5 表就位。集成测试用 testcontainers 或共享 :5433 实例,各用例自清表/事务回滚保隔离。

### 3.1 测试用例清单

| # | 名称 | 输入 | 期望 |
|---|---|---|---|
| T3.1 | trajectory_roundtrip | `SaveTrajectory(*Trajectory)`(steps + approvals + assembler_version) | 返回 id;`GetTrajectory(id)` 读回 JSONB 字段**完整 roundtrip**(steps/approvals 逐字段相等,RawMessage 保形) |
| T3.2 | judge_version_roundtrip | `EnsureJudgeVersion(key)`(model_snapshot/prompt_version/rubric_version/summarizer_version/temperature) | 插入并读回全因果闭包键不丢字段 |
| T3.3 | judge_version_dedup_same_key | 同一全因果闭包键 `EnsureJudgeVersion` 调 2 次 | 第 2 次**复用**(返回同 id),**不**新建行;version 行不可变 |
| T3.4 | judge_version_new_on_diff_key | 仅改 temperature(或任一闭包字段) | 新建新行(新 id);区分"裁判变化"成立 |
| T3.5 | eval_run_crud | `CreateEvalRun(layer, subject_kind/id, case_id, trajectory_id, judge_version_id, ...)` + `SetStatus` | 读回字段正确;status 可更新 |
| T3.6 | scores_save_multi_dim | `SaveScores(runID, []Score)`:含 LLM 维(各 0–10/NULL)+ overall + 机械指标(`is_mechanical=true`) | 每维一行落库;`ListEvalScoresByRun` 读回全部;`is_mechanical`/`is_na`/`evidence` 正确 |
| T3.7 | score_na_null | 某维 `is_na=true` | score 列为 NULL(不是 0),`is_na=true`;读回区分 N/A 与 0 分 |
| T3.8 | case_roundtrip | `SaveCase`(derived_rubric/context_snapshot JSONB + rubric_version + parent_case_id) | `GetCase` 读回;JSONB 完整;rubric_version 默认/指定正确 |
| T3.9 | trend_by_subject_ordered | 同 subject(run/session)沿时间多条 eval_run+score | `ScoresBySubject` 返回**按 created_at 有序**的趋势序列(同 case 沿时间拉 score) |
| T3.10 | trend_by_case_version_segmented | 同 case 两个 rubric_version 各有 score | `ScoresByCaseVersion` 按 `(case_id, rubric_version)` **分两段**,**跨版本不连线**(两套标准不画一条线) |
| T3.11 | diff_runs_dimwise | `DiffRuns(newRunID, baselineRunID)`(同 rubric_version) | 逐维相减:new.dim − baseline.dim,每维 delta 正确;overall delta 正确 |
| T3.12 | diff_incomparable_rubric_mismatch | new/baseline 的 rubric_version 不一致 | 返回 `ErrIncomparable`(标"不可比"),**不**算回归;不静默相减 |
| T3.13 | orphan_resilience_snapshot | 写 trajectory + scores 后**删源 run 行**(模拟生产 `ON DELETE CASCADE`) | `GetTrajectory`/evidence 仍可**独立读出**全部判分材料(text/tool_name/tool_input/approval decision);**不**依赖 join 已 cascade 的生产行 |
| T3.14 | evidence_self_contained_persist | score.evidence 含冗余证据 + message_id/approval_id 指针 | 删源后仍能从 evidence JSONB 读出冗余内容(指针悬挂不影响审查) |
| T3.15 | migration_up_down_roundtrip | `migrate up` → `migrate down 1` → `up` | down 干净 drop 5 表(逆序);再 up 幂等;`schema_migrations.version` 在 23↔22 正确往返 |

### 3.2 实现完成标准(Definition of Done)

- [ ] T3.1–T3.15 全部以 `go test -tags=integration ./internal/eval/store/...` 通过(Docker PG:5433 起)。
- [ ] `go test -short ./internal/eval/store/...` 至少编译通过(integration 用例被 tag 排除,纯函数若有则跑)。
- [ ] 迁移 `000023_eval_tables.{up,down}.sql` up/down 往返干净 + 幂等;`sqlc generate` 零报错,仅触及 `pkg/db/generated` 生成文件(不手改)。
- [ ] `Store` 经 `dbgen.New(pool)` 复用 `db.Connect` 的 pool(与 `cmd/server/main.go` 同构)。
- [ ] JSONB 自包含快照硬验收:删源 run 后 trajectory/evidence 仍可独立读全(T3.13/T3.14)。
- [ ] `EnsureJudgeVersion` 全因果闭包键查重(同键复用、异键新建),version 行不可变。
- [ ] 趋势查询跨 rubric 版本分段不连线(T3.10);diff 断言 rubric_version 一致否则 `ErrIncomparable`(T3.12)。
- [ ] N/A 与 0 分在存储层可区分(`score NULL` + `is_na`,T3.7)。
- [ ] `go vet ./internal/eval/store/...` 干净;DB 错误(连接失败、约束违反)有明确返回,不吞。

---

## 组件 4 — Replay + Diff(`internal/eval/replay`)

**被测:** `Replay(ctx, caseID, opts) (*ReplayResult, error)`、`Dispatcher` 接口(包装 enqueue,便于 mock)、`diff.go`(逐维 diff + 中位数 + 噪声带门限)。
**测试文件:** `replay_test.go`(mock dispatcher + mock judge,`-short` 可跑纯逻辑)、`diff_test.go`(纯函数,`-short`);落库部分 `-tags=integration`。
**Mock 策略:** `Dispatcher` mock **不真派发 Claude run**(真派发贵、需 daemon + API key);judge mock 返脚本化分数,以测 diff 的中位数/噪声带逻辑。

### 4.1 测试用例清单

| # | 名称 | 输入 | 期望 |
|---|---|---|---|
| T4.1 | mock_enqueue_dispatch | `Replay(caseID, {K:3})`,mock Dispatcher 记录派发调用 | Dispatcher 被调 K=3 次(默认 3);每次用 case 冻结的 trigger+context;返回 K 个 `replayed_from_run_id`;**不**真调 Claude |
| T4.2 | per_side_median_n3 | 每侧对同一轨迹判 N≥3 次,分数如 [6,7,6] | 取**中位数** 6(非均值、非单次);持久化 spread(min/max/分布);N 默认 ≥3 |
| T4.3 | diff_dimwise_subtract | new median per dim vs baseline median per dim | 逐维相减得 delta;每维独立;overall delta 正确 |
| T4.4 | noise_band_no_false_regression | delta=-1,实测裁判噪声带=±2 | **不报回归**(在带内 = 噪声非回归);标记为 within-noise |
| T4.5 | noise_band_reports_regression | delta=-4,噪声带=±2 | **报回归**(超带);delta + 是否超带 + spread 一并输出 |
| T4.6 | k_replays_distribution | K 次重派发各自打分,聚合 | 报**分布**(K 个 run 的逐维分数分布),**非**单 replay vs 单 baseline(后者统计无意义,设计 §4.6 原则) |
| T4.7 | rubric_version_mismatch_incomparable | baseline 与 new(case)rubric_version 不一致 | 走 `store.DiffRuns` 返 `ErrIncomparable`,标不可比,**不**算回归 |
| T4.8 | median_even_n | 偶数次判分如 [5,6,7,8] | 中位数取约定值(如 6 或 6.5 按实现,断言确定性,不随机) |
| T4.9 | temperature_zero_inherited | replay 打分 | 复用同一 judge version(temperature=0);scoring 噪声已被压到最低再叠中位数 |
| T4.10 | replayed_run_linkage | replay 落库 | `eval_run(layer=2, case_id, replayed_from_run_id, baseline_eval_run_id)` 关联正确(集成测试) |

### 4.2 实现完成标准(Definition of Done)

- [ ] T4.1–T4.9 纯逻辑以 `go test -short ./internal/eval/replay/...` 通过(mock dispatcher + mock judge);T4.10 落库部分 `-tags=integration` 通过。
- [ ] `Dispatcher` 接口封装 enqueue 通道,可 mock,**默认测试不真派发** Claude run。
- [ ] 每侧 N≥3 判取中位数 + 持久化 spread;**只在 delta 超实测噪声带时才报回归**(T4.4/T4.5 是核心硬验收)。
- [ ] K 次重派发聚合成分布,接口暴露 `K` 参数(默认 3);**不**做单 replay vs 单 baseline。
- [ ] 中位数对偶数样本确定性(不随机);diff 复用 `store.DiffRuns` 并继承 `ErrIncomparable`(T4.7)。
- [ ] judge 复用 temperature=0 的同一 judge version(可复现)。
- [ ] `go vet ./internal/eval/replay/...` 干净;dispatch 失败、判分失败、不可比三类错误路径有处理。
- [ ] (live,可选,非 CI)真重派发一次跑通需真实 enqueue 通道 + daemon + `ANTHROPIC_API_KEY`,成本高,不进默认测试门。

---

## 跨组件全局验收门

- [ ] `go test -short ./...`(全仓)全绿。
- [ ] `go test -tags=integration ./internal/eval/...` 全绿(Docker PG:5433 起)。
- [ ] **不传 `-race`**(本机无 gcc);migrate file URL 全用 opaque `file:D:/...`。
- [ ] 提交前跑 code-reviewer agent,处理 CRITICAL/HIGH。
- [ ] 任何触及 `internal/service/*`/`internal/handler/*` 的携入改动,`-short` + `-tags=integration` 双绿(backend CLAUDE.md 强制)。
