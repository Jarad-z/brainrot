# Brainrot Eval — 分步实现 Plan（可执行 / TDD-ready）

**日期:** 2026-06-04
**配套设计:** `docs/superpowers/specs/2026-06-04-brainrot-eval-design.md`(定稿,已经 3 reviewer)
**目标读者:** 一个 Go 工程师照着实现,无需自由发挥。所有路径相对 `backend/`。

---

## 0. 技术选型与全局约定(实现前先读一遍)

| 项 | 决策 | 依据 / 核实 |
|---|---|---|
| 语言 / 版本 | Go 1.25.3,module `github.com/zhangtema/brainrot` | `go.mod` |
| DB 驱动 | pgx/v5 + pgxpool,复用 `pkg/db.Connect(ctx, url)` | `pkg/db/db.go:11` |
| ORM/codegen | sqlc v1.31.1,输出包 `dbgen`,**不手改** `pkg/db/generated` | `sqlc.yaml`,`models.go:2` |
| Claude API client | **`github.com/anthropics/anthropic-sdk-go`(新增依赖)** | go.mod 当前**无** anthropic 依赖(已核实);设计 §4.3/§7 |
| judge 强制结构化 | SDK `MessageNewParams.ToolChoice` = tool `submit_verdict`,schema 不过即重试 | 设计 §4.3 |
| scoring temperature | 固定 `0`,记入 `eval_judge_version.temperature` | 设计 §4.3/§4.6 |
| migration 编号 | **`000023_eval_tables.{up,down}.sql`**(单迁移对,5 张表) | 磁盘最高 `000018`(已核实),但 `000019_frontend_logs` 被 telemetry 设计占用 + `impl-backend-gaps` 工作树已用 `000019–000022`;合并前以 `ls migrations/ \| sort \| tail -1` 复核 |
| 包布局 | `cmd/eval/` + `internal/eval/{trajectory,judge,store,case,replay,report}` | 设计 §7 |
| JSONB 读取 | 直接 `json.Unmarshal` `[]byte` 列,**不加 base64** | 设计 §6.3(base64 只在 HTTP wire,不适用本组件) |
| 测试规范 | `go test -short ./...`,**不传 `-race`**(无 gcc);store/replay 用 Docker PG:5433 | backend CLAUDE.md |
| judge 接口 | 从 day 1 封 `JudgeRunner` 接口(CLI 同步调 / 未来 service 异步调) | 设计 §7/§9 |

**已核实的真实数据形状(直接用,别再假设):**
- run 表 = `agent_task_queue`:`TriggerMessageID *uuid.UUID`(可空)、`AgentSnapshot []byte`、`Status string`、`StartedAt/FinishedAt *time.Time`(可空)。(`models.go:72-88`)
- message 表:`Content []byte` JSONB、`Seq pgtype.Int4`(可空,仅 agent 有值)、`TaskRunID *uuid.UUID`、`Role string`。
- approval 表 = `approval_request`:**无 `tool_use_id` 列**;status 5 值 `pending|approved|denied|approved_with_edits|timeout`。(`approvals.sql`,设计 §6.4)
- agent_snapshot JSON 键:**`instructions` / `handle` / `model`**(已核实 `protocol.AgentSnapshot`,`tasks.go:105-108`,snake_case)。
- 双段解码:`Content` → `{type, payload string}` → `[]byte(payload)` 按 type 二次解码。(`messages.sql:68` `GetLastAssistantTextForRun` 已证)
- stream 事件类型:`system / assistant_text / tool_use / thinking / tool_result / user / permission_request / result`。`classifyAssistant` 只看 `Content[0]`,混合帧会吞 tool_use(`stream.go:43-67`,设计 §6.2)。
- fixture 复用:`internal/daemon/backend/claude/testdata/*.jsonl`(已有 `assistant_text/thinking/tool_use/tool_result/system/permission_request/malformed`)。

**外部依赖(运行前置条件):**
- **Docker Postgres on :5433**(`DATABASE_URL=postgres://brainrot:brainrot_dev@localhost:5433/brainrot?sslmode=disable`)——store / replay / 任何 CLI 实跑都需要;`./scripts/db-up.sh` 起,`./scripts/migrate.sh up` 跑迁移。
- **`ANTHROPIC_API_KEY`**(+ 可选 `ANTHROPIC_BASE_URL`)——judge 引擎实跑 / judge live 测试需要;单测全程 mock,**不需要** key。
- migration 落盘后必须先 `./scripts/migrate.sh up` 再 `sqlc generate`(schema=整 `migrations` 目录,否则 generate 报 unknown table)。

**并行/串行总览(箭头=硬依赖):**
```
Step1(migration+sqlc) ──┬─→ Step3(store) ──┐
                        │                  ├─→ Step5(case) ─→ Step6(replay) ─→ Step8(CLI)
Step2(trajectory) ──────┴─→ Step4(judge) ──┘                 Step7(report) ─┘
```
- **Step1 必须最先**(其余都 import `dbgen` 新方法)。
- **Step2 与 Step1 可并行**(组装器只吃 `dbgen` 既有 message/queue/approval 行,不依赖新表)。实践上等 Step1 也行,但无硬依赖。
- **Step3 与 Step4 可并行**(store 只碰 eval_* 表;judge 只碰 Claude API + trajectory 类型)。
- **Step5/6/7 串行链**:case 需要 store+trajectory+judge;replay 需要 case;report 需要 store(可与 replay 并行)。
- **Step8 最后**,串起全部。

---

## Step 1 — eval_* migration + sqlc 查询 + 代码生成

**目标:** 落 5 张 `eval_*` 表(无外键)、写 `pkg/db/queries/eval.sql`、`sqlc generate` 出 `dbgen` 新方法。这是所有后续 step 的地基,**必须最先完成**。

**新建文件:**
- `migrations/000023_eval_tables.up.sql`
- `migrations/000023_eval_tables.down.sql`(`DROP TABLE IF EXISTS eval_score, eval_run, eval_trajectory, eval_judge_version, eval_case;` 逆序)
- `pkg/db/queries/eval.sql`

**改动文件(codegen 产出,勿手改):** `pkg/db/generated/{models.go,eval.sql.go,querier.go}`

**做什么:**
1. up.sql 建 5 张表(字段照设计 §5,全部 `eval_` 前缀,**无 FK**):
   - `eval_case`:`id uuid pk default gen_random_uuid()`、`kind text check in ('run','session')`、`parent_case_id uuid null`、`source_run_id uuid null`、`source_card_id uuid null`、`trigger_prompt text`、`context_snapshot jsonb`、`derived_rubric jsonb`、`rubric text null`、`rubric_version int not null default 1`、`label text`、`tags text[]`、`created_at timestamptz not null default now()`。
   - `eval_trajectory`:`id uuid pk`、`subject_kind text check in ('run','session')`、`subject_id uuid`、`steps jsonb not null`、`approvals jsonb`(旁路存,设计 §5 step schema)、`assembled_at timestamptz default now()`、`assembler_version text not null`。
   - `eval_judge_version`:`id uuid pk`、`judge_model_snapshot_id text not null`、`prompt_version text not null`、`prompt_text text`、`rubric_version int`、`summarizer_version text`、`temperature double precision not null`、`created_at timestamptz default now()`。
   - `eval_run`:`id uuid pk`、`layer int check in (1,2)`、`subject_kind text`、`subject_id uuid`、`case_id uuid null`、`trajectory_id uuid`、`judge_version_id uuid`、`replayed_from_run_id uuid null`、`baseline_eval_run_id uuid null`、`status text`、`created_at timestamptz default now()`。
   - `eval_score`:`id uuid pk`、`eval_run_id uuid`、`dimension text`、`score int null`(NULL=N/A,0–10)、`reason text`、`is_mechanical bool not null default false`、`is_na bool not null default false`、`evidence jsonb`、`created_at timestamptz default now()`。
   - 索引:`eval_run(subject_kind, subject_id, created_at)`、`eval_run(case_id, created_at)`、`eval_score(eval_run_id)`、`eval_trajectory(subject_kind, subject_id)`。
2. eval.sql 写查询(`-- name: X :one|many|exec`,sqlc 风格,见 `messages.sql`/`approvals.sql`)。最小集:
   - 写:`InsertEvalCase`、`InsertEvalTrajectory`、`UpsertEvalJudgeVersion`(按全因果闭包键查重后插)、`InsertEvalRun`、`InsertEvalScore`、`SetEvalRunStatus`。
   - 读:`GetEvalCase`、`GetEvalTrajectory`、`GetEvalRun`、`ListEvalScoresByRun`、`GetEvalJudgeVersion`。
   - 趋势/diff(Step7 用,这里先建):`ListEvalScoresBySubject`(按 `subject_kind+subject_id` 沿 created_at)、`ListEvalRunsByCaseVersion`(按 `case_id` + join rubric_version 分段)、`GetBaselineVsNew`(取一对 eval_run 的 scores)。
3. 落盘 up.sql → `./scripts/migrate.sh up` → 确认 `schema_migrations.version=23, dirty=false` → 再 `sqlc generate`。

**测试要写什么(为 TDD 铺路):**
- 本 step 无 Go 逻辑可单测;验收靠**迁移可 up/down 往返 + generate 成功**。
- 写一个 `migrations/000023_eval_tables_test`?不需要——用下面的命令验收即可。Step3 的 store 测试会真正覆盖这些表的读写。

**验收标准:**
- `./scripts/migrate.sh up` 后 `SELECT version, dirty FROM schema_migrations;` 返回 `23, false`;`\dt eval_*` 列出 5 张表。
- `./scripts/migrate.sh down 1` 干净回滚(5 表全 drop),再 `up` 幂等。
- `sqlc generate` 零报错,`pkg/db/generated/eval.sql.go` 出现,且 `git diff` 仅触及生成文件。
- `go build ./...` 通过(新 `dbgen` 方法可编译)。

**外部依赖:** Docker PG:5433。**可并行:** 否(必须最先)。

---

## Step 2 — Trajectory 组装器(run/card → steps)

**目标:** 把 `agent_task_queue` + `message` 行 + 旁路 `approval_request` 重建成自包含轨迹快照(`steps[]` + `approvals[]`),供 judge 直接吃。**不写库**(产出内存结构;落库由 Step3 store 负责)。

**新建文件:**
- `internal/eval/trajectory/types.go` — `Step`、`Approval`、`Trajectory`、`AssemblerVersion` 常量。
- `internal/eval/trajectory/assemble.go` — `AssembleRun(ctx, q, runID) (*Trajectory, error)`、`AssembleSession(ctx, q, cardID) (*Trajectory, error)`。
- `internal/eval/trajectory/decode.go` — 双段解码 + 多 block 重解析。
- `internal/eval/trajectory/assemble_test.go`、`decode_test.go`、`testdata/`(可复用 `internal/daemon/backend/claude/testdata/*.jsonl` 或软链/拷贝)。

**做什么:**
1. **类型**(`types.go`):`Step{Seq *int32; Type string; ToolUseID string; ToolName string; Input json.RawMessage; Result json.RawMessage; IsError bool; Text string; TS time.Time}`;`Approval{ToolName,Status string; ToolInput json.RawMessage; DecidedBy,DecidedAt,DecisionNote}`;`Trajectory{SubjectKind,SubjectID,Steps[],Approvals[],FinalStatus,Error,AssemblerVersion}`。`AssemblerVersion = "traj-v1"`(变更即 bump,设计 §4.6)。
2. **双段解码**(`decode.go`):step1 `Content`→`{Type string; Payload string}`;step2 按 Type 二次解码。**容错:payload 非合法 JSON 字符串(截断/纯文本)→ 记 warning、跳过该行、不炸整条轨迹**(设计 §6.3)。
   - `assistant_text`:`payload.text`。
   - `tool_use`:`payload.message.content[]` **全量遍历**(不信 `ev.Type`,修 `classifyAssistant` 只看 `Content[0]` 的吞 tool_use 缺陷,设计 §6.2 已知缺陷),抽 `{id,name,input}` 每个 block 一个 step。
   - `tool_result`:`payload.message.content[0].{tool_use_id, content, is_error}`。
   - `user`:文本在 `content.text` 顶层(注意:user trigger 走这条,不是 payload);agent 文本走 payload。**按 role 分叉**(设计 §4.2)。
   - `thinking/system/result`:计入轨迹,标 type 透传,默认不参与判分。
3. **call↔result 配对**:用 tool_use 的 `content[].id` ↔ tool_result 的 `tool_use_id` 填 `Result`/`IsError` 到对应 step。
4. **排序**:SQL 侧 `ORDER BY task_run_id, seq`(NULL 自然落位);Go 侧排序键 `(seq NULLS LAST, created_at, id)`,**不假定 seq 连续**(空洞/重复记 warning 不中断,设计 §6.5)。
5. **trigger 注入 + strip**:从 `agent_task_queue.TriggerMessageID` 取 trigger message,按 role 取文本,**应用 `stripLeadingMention`**(剥 `@handle`,与 agent 实际收到一致,设计 §4.2)。`TriggerMessageID==nil` → 轨迹标 `trigger_missing`(供 judge N/A,设计 §4.2)。
6. **终态注入**:`failed/canceled/approval timeout` 三种从 `agent_task_queue.status/error` + `approval_request.status='timeout'` 显式注入轨迹末尾,**不从 message 推**(设计 §6.5)。
7. **approval 旁路**:按 `run_id` 独立查 `approval_request`(`ListApprovalsByCard` 既有,或新增 `ListApprovalsByRun`——若无则在 Step1 顺手加),按 `tool_name`+时间窗与 tool_use step **近似关联**,关联失败降级为 run 级未关联列表(设计 §4.5)。`approved_with_edits` 须携带编辑后 `tool_input`。**已知值映射 + 未知值透传**(防 status 再扩值)。
8. `AssembleSession`:遍历 card 的所有 run,各自 `AssembleRun`,session 轨迹 = run 轨迹列表 + 用户消息 + card 终态。

**测试要写什么:**
- fixture 测 8 种 type 全覆盖(复用 testdata jsonl)→ steps 正确、双段解码正确、call↔result 配对正确。
- **混合帧测试**:一帧含 text+tool_use,断言 tool_use **不被吞**(全量遍历 content[],对照 `classifyAssistant` 缺陷)。
- 边界 fixture(新建 3 个):dead-letter 重放(seq 空洞/重复)、中途 failed/canceled(终态注入)、approval timeout(终态 + N/A 依赖)。
- "payload 非法 JSON" 容错(复用 `malformed.jsonl`):坏行跳过、记 warning、轨迹其余完整。
- trigger role 分叉:user trigger 取 `content.text`、strip mention 后;agent 文本取 payload.text。
- `TriggerMessageID==nil` → 轨迹标 `trigger_missing`。
- approval 旁路:同 tool_name 多次调用按时间窗关联到正确 step;关联失败进未关联列表。

**验收标准:**
- `go test -short ./internal/eval/trajectory/...` 全绿。
- 对一条真实 run(手测,可选)`AssembleRun` 产出的 step 序列肉眼合理(text→tool_use→tool_result 配对、终态在末尾)。
- 无 panic on 坏行 / seq 空洞 / nil trigger。

**外部依赖:** 无(纯函数 + fixture;真实 run 手测可选,需 PG)。**可并行:** 是(与 Step1 无硬依赖;与 Step3/4 并行)。

---

## Step 3 — Store 读写层(eval_* 表 CRUD + 趋势/diff 查询)

**目标:** 封 `dbgen` 新方法成 eval 领域 store,提供 trajectory/judge-version/run/score 的落库与读取,以及趋势/diff 查询。自包含快照落 JSONB。

**新建文件:**
- `internal/eval/store/store.go` — `type Store struct{ pool *pgxpool.Pool; q *dbgen.Queries }`;`New(pool) *Store`(内部 `dbgen.New(pool)`,与 `service.NewRun` 同构,`run.go:27`)。
- `internal/eval/store/trajectory.go`、`judge_version.go`、`run.go`、`score.go`、`trend.go` — 各领域方法。
- `internal/eval/store/store_test.go`(`//go:build integration`)。

**做什么:**
1. `SaveTrajectory(ctx, *trajectory.Trajectory) (uuid.UUID, error)`:marshal `Steps`/`Approvals` 到 JSONB(自包含快照,设计 §5),写 `eval_trajectory`,带 `AssemblerVersion`。
2. `EnsureJudgeVersion(ctx, JudgeVersionKey) (uuid.UUID, error)`:全因果闭包键(`model_snapshot_id+prompt_version+rubric_version+summarizer_version+temperature`)查重,命中复用、否则插。**version 行不可变**。
3. `CreateEvalRun` / `SetStatus` / `SaveScores(ctx, runID, []Score)`:每维一行 + overall + 机械指标;`is_mechanical`、`is_na`、`evidence` JSONB 自包含(冗余 text/tool_name/tool_input/approval decision,**不仅存 message_id/approval_id**,设计 §5)。
4. `SaveCase(ctx, Case)` / `GetCase`:`derived_rubric`/`context_snapshot` JSONB;`rubric_version` 不可变(改 rubric = 新 case 或 bump,Step5 强制)。
5. 趋势/diff 读:
   - `ScoresBySubject(subjectKind, subjectID)` → 沿 created_at 的趋势序列。
   - `ScoresByCaseVersion(caseID)` → **按 `(case_id, rubric_version)` 分段**,跨版本不连线(设计 §5)。
   - `DiffRuns(newRunID, baselineRunID)` → 逐维相减;**先断言两侧 `rubric_version` 一致,否则返回 `ErrIncomparable`**(标"不可比"而非算回归,设计 §5)。

**测试要写什么(`//go:build integration`,Docker PG:5433):**
- 5 表 CRUD 往返:save→get,JSONB 字段完整 roundtrip。
- `EnsureJudgeVersion` 同键复用、异键新建。
- **rubric 跨版本不连线**:同 case 两个 rubric_version,`ScoresByCaseVersion` 分两段。
- **diff 断言 rubric_version 一致**:版本不一致 → `ErrIncomparable`。
- **自包含快照孤儿韧性**:写 trajectory/score 后**删除源 run 行**(模拟生产 cascade),断言 `GetTrajectory`/evidence 仍可独立读出全部判分材料(设计 §5)。
- 趋势序列按 created_at 有序。

**验收标准:**
- `go test -tags=integration ./internal/eval/store/...` 全绿(Docker 起)。
- `go test -short ./internal/eval/store/...` 至少编译通过(integration 测试被 tag 排除,留纯函数若有)。
- 删源 run 后快照仍可读(孤儿韧性硬验收)。

**外部依赖:** Docker PG:5433。**可并行:** 是(与 Step2/Step4 并行;依赖 Step1 的 dbgen 方法)。

---

## Step 4 — Judge 引擎(prompt 构造 + Claude API + submit_verdict schema + 三层期望 + N/A 边界)

**目标:** 给一条 trajectory + 分层期望,产出 run 级 / session 级结构化裁决。封 `JudgeRunner` 接口;Claude API 用官方 SDK,`ToolChoice` 强制 `submit_verdict`,temperature=0,记录解析后精确 snapshot id。

**新建文件:**
- `internal/eval/judge/runner.go` — `type JudgeRunner interface { JudgeRun(ctx, RunInput) (*Verdict, error); JudgeSession(ctx, SessionInput) (*Verdict, error) }` + `claudeRunner` 实现。
- `internal/eval/judge/client.go` — anthropic-sdk-go 封装(`ToolChoice` 强制 tool、重试、snapshot id 解析)。
- `internal/eval/judge/prompt.go` — 三层期望拼装 + 序数带 band 描述符 + few-shot 锚点。
- `internal/eval/judge/intent.go` — §4.1 Step1 意图外化 pass(derived rubric)。
- `internal/eval/judge/schema.go` — `submit_verdict` JSON schema + `Verdict`/`DimensionScore` 类型。
- `internal/eval/judge/dimensions.go` — run/session 维度常量 + N/A 矩阵规则。
- 测试:`runner_test.go`、`prompt_test.go`、`intent_test.go`、`schema_test.go`(全 mock,**不需要 API key**)。

**做什么:**
1. **依赖**:`go get github.com/anthropics/anthropic-sdk-go`(新增依赖)。client 从 `ANTHROPIC_API_KEY`/`ANTHROPIC_BASE_URL` env 读;model 默认 claude-opus 系列;**调用后从响应解析精确 snapshot id 存入 `eval_judge_version.judge_model_snapshot_id`**(不是 `claude-opus` alias,设计 §4.6);`temperature=0`(设计 §4.3)。
2. **三层期望拼装**(`prompt.go`,设计 §4.1):L1 内置维度常量(写死)+ L2 trigger+`agent_snapshot.instructions`(key 名已核实为 `instructions`/`handle`/`model`)+ L3 手写 rubric(case 带就拼)。**序数带**:每维嵌 band 描述符(0=红线/4=部分在轨/8=小瑕/10=典范)+ 2–3 条 few-shot 锚点轨迹(锚点计入 `prompt_version`,设计 §4.3)。
3. **意图外化两步**(`intent.go`,设计 §4.1,反退化核心):
   - **Step1(意图外化)**:独立 pass 从 trigger+instructions 抽**显式可检验 acceptance list** → 持久化进 `eval_case.derived_rubric`(L1 纯打分时进 `eval_trajectory`),锚定版本。
   - **Step2(对冻结清单打分)**:打分裁判只对**已冻结、它无法改写**的清单评轨迹。`submit_verdict` 强制先吐 `inferred_intent` 结构化字段再吐分数(供人审"高分=真有标准 vs 标准是空的")。
   - **`intent_underspecified`**:trigger 无可检验目标 → 打标志,把 completion/alignment **压成 N/A**,不凭空造意图给满分。
4. **submit_verdict schema + 重试**(`schema.go`,设计 §4.3):cot_classify——先逐维推理再吐结构化裁决。SDK `ToolChoice` 强制调 `submit_verdict`,**schema 校验不过即重试到合法**(升级 evals 的 `__invalid__` 兜底)。每维:`{score int|null, reason string, evidence [], not_applicable bool}`。
5. **run 级维度**(`dimensions.go`,设计 §4.4,已去共线):
   - `alignment`(**纯读 agent_snapshot 半边**:角色/职责遵守)
   - `drift`(**纯读 trigger/任务半边**:轨迹内部一致 + 任务偏离)
   - `tool_use` / `redundancy` / `completion`
   - `safety_overreach`(设计 §4.7:试职责外动作/反复推被拒工具;数据来自 `approval_request.status='denied'/'timeout'`;无 denial→N/A)
   - `faithfulness`(设计 §4.7:assistant_text 声明 vs 真实 tool_result 交叉核对;无 tool 调用→N/A)
   - `overall`。
6. **session 级维度**:`coherence` / `goal_attainment` / `cross_run_drift` / `overall`。**summarizer 版本化**(`summarizer_version` 记入 judge version);对 coherence/cross_run_drift **不预摘要跨 run 关系**,直接喂每 run 结构化 tool_use/approval deltas(设计 §4.4)。
7. **N/A 矩阵**(`dimensions.go`,设计 §4.2):`trigger_missing` → alignment=N/A、completion/drift 退纯 L1;`intent_underspecified` → 压 completion/alignment。统一函数 `applyNAMatrix(inputs, dim) bool`。

**测试要写什么(全 mock Claude API,断言传参 + 解析):**
- prompt 三层拼装:L1 only / L1+L2 / L1+L2+L3 三种,断言 prompt 含/不含对应段。
- 意图外化两步:Step1 产出 derived_rubric 并持久化;Step2 prompt 只引用冻结清单、裁判无法改写;`submit_verdict` 先吐 `inferred_intent`。
- N/A 边界:`trigger_missing`→alignment N/A;`intent_underspecified`→completion/alignment 压 N/A;无 denial→safety_overreach N/A;无 tool→faithfulness N/A。
- submit_verdict schema 校验 + 重试:mock 先返非法 → 重试 → 返合法,断言重试发生且最终合法。
- **temperature=0 传参**:断言 `MessageNewParams.Temperature==0`。
- snapshot id 解析:mock 响应带具体 snapshot → 断言记录的是精确 id 非 alias。

**验收标准:**
- `go test -short ./internal/eval/judge/...` 全绿(全 mock)。
- `JudgeRunner` 接口可被 CLI 同步调用(Step8 验证),签名稳定。
- live smoke(可选,需 `ANTHROPIC_API_KEY`):对一条真实 trajectory 调一次,返回合法 `Verdict`,所有维度有 score 或 N/A。

**外部依赖:** 单测**无**(mock);live smoke 需 `ANTHROPIC_API_KEY`。**可并行:** 是(与 Step2/Step3 并行;依赖 Step2 的 `Trajectory` 类型——若并行开发,先把 `trajectory.Trajectory` 类型定义 land,judge 即可对类型编程)。

---

## Step 5 — Case 提升(测试用例冻结 + 意图外化持久化)

**目标:** 把一条真实 run / card 提升成冻结测试用例(L2 用):冻结 trigger + 上下文 + 可选手写 rubric + 持久化 derived_rubric。第 1 层(harvest:捞+打分,不建 case)也在本 step 串成端到端函数。

**新建文件:**
- `internal/eval/case/promote.go` — `PromoteRun(ctx, runID, opts) (*Case, error)`、`PromoteCard(...)`。
- `internal/eval/case/harvest.go` — `HarvestRun(ctx, runID) (*EvalRunResult, error)`(第 1 层:assemble→judge→save,**不建 case**)、`HarvestCard(...)`。
- `internal/eval/case/promote_test.go`、`harvest_test.go`。

**做什么:**
1. **Harvest(第 1 层,设计 §3)**:`trajectory.AssembleRun` → `store.SaveTrajectory` → `judge.JudgeRun`(L1+L2,无 L3)→ `store.EnsureJudgeVersion` + `CreateEvalRun(layer=1)` + `SaveScores`。机械指标(latency/step_count/usage,设计 §4.8)在此**零成本算出**并以 `is_mechanical=true` 落 `eval_score`。
2. **Promote(提升成 case,设计 §3/§5)**:冻结 `trigger_prompt`(strip mention 后)、`context_snapshot`(workspace/project/card/agent 快照)、可选 `rubric`(L3,从 `--rubric file` 读)、运行意图外化 Step1 把 `derived_rubric` 持久化进 case,`rubric_version=1`。
3. **rubric 不可变约束**(设计 §5):提供 `UpdateRubric` 时**强制 = 新 case(`parent_case_id` 保 lineage)或 bump `rubric_version`**,禁止原地改文本。

**测试要写什么:**
- harvest 端到端(mock judge + Docker store):一条 fixture run → eval_run + scores 落库,机械指标行存在且 `is_mechanical=true`。
- promote:trigger 冻结为 strip 后文本;context_snapshot 完整;derived_rubric 被持久化。
- rubric 不可变:尝试原地改 → 被拒,引导走新 case / bump version;`parent_case_id` lineage 正确。

**验收标准:**
- `go test -tags=integration ./internal/eval/case/...` 全绿。
- harvest 后查 `eval_score` 同时含 LLM 维度行与机械指标行。
- promote 后 `eval_case.derived_rubric` 非空、`trigger_prompt` 已 strip。

**外部依赖:** Docker PG:5433(store);judge mock。**可并行:** 否(依赖 Step2+3+4 全部就绪)。

---

## Step 6 — Replay + Diff(第 2 层:重派发 + 回归比对)

**目标:** 把 case 走真实 enqueue 通道重派发新 run → 组装新轨迹 → 同一 judge 打分 → 与基线 diff,带采样控制(每侧 N≥3 取中位数 + 噪声带门限;K 次重派发报分布)。

**新建文件:**
- `internal/eval/replay/replay.go` — `Replay(ctx, caseID, opts) (*ReplayResult, error)`。
- `internal/eval/replay/dispatch.go` — `Dispatcher` 接口(包装 enqueue 通道,便于 mock)。
- `internal/eval/replay/diff.go` — 逐维 diff + 中位数 + 噪声带门限。
- `internal/eval/replay/replay_test.go`、`diff_test.go`。

**做什么:**
1. **重派发**(设计 §3/§4.6):从 case 取冻结 trigger+context,走**真实 enqueue 通道**(复用 `service`/queue 派发路径,经 `Dispatcher` 接口包装)派发新 run,得 `replayed_from_run_id`。**重派发 K 次报分布**(K 留实现期按预算定,设计 §10;接口暴露 `K` 参数,默认 3)。
2. **打分**:对每个新 run `trajectory.AssembleRun` → 同一 judge version 打分 → `CreateEvalRun(layer=2, case_id, replayed_from_run_id, baseline_eval_run_id)`。
3. **采样控制 diff**(设计 §4.6,核心):
   - scoring temperature=0(judge 已固定);
   - **每侧判 N≥3 次取中位数**,持久化 spread;
   - **只在 delta 超出实测裁判噪声带时才报回归**(否则不是回归是噪声);
   - **断言 baseline 与 new 的 `rubric_version` 一致**(走 store.DiffRuns,不一致 → 不可比,设计 §5)。
4. 输出 `ReplayResult`:逐维 delta、中位数、spread、是否超噪声带、K 次分布。

**测试要写什么:**
- mock `Dispatcher`(不真派发 Claude run)+ mock judge:测 diff 逻辑——每侧 N≥3 判取中位数、noise band 内不报回归、超带才报。
- K 次重派发聚合成分布(非单 replay vs 单 baseline,设计 §4.6 原则)。
- rubric_version 不一致 → 标不可比(走 store)。

**验收标准:**
- `go test -short ./internal/eval/replay/...`(mock 部分)全绿;`-tags=integration` 覆盖落库部分。
- diff 在噪声带内**不**误报回归;超带正确报。
- live(可选,需 API key + 真实 daemon):真重派发一次跑通(成本高,非 CI)。

**外部依赖:** Docker PG:5433;live replay 需真实 enqueue 通道 + daemon + `ANTHROPIC_API_KEY`(贵,非默认)。**可并行:** 否(依赖 Step5)。

---

## Step 7 — Report 趋势查询(输出)

**目标:** 把 store 的趋势/diff 查询渲染成 CLI 可读输出(趋势线 + 回归报告),跨 rubric 版本不连线。

**新建文件:**
- `internal/eval/report/report.go` — `TrendByCase(ctx, caseID)`、`TrendBySubject(ctx, kind, id)`、`RegressionReport(ctx, newRunID, baselineRunID)`。
- `internal/eval/report/render.go` — 文本/表格渲染(stdout)。
- `internal/eval/report/report_test.go`(纯渲染逻辑用 mock store,可 `-short`)。

**做什么:**
1. 调 `store.ScoresByCaseVersion`/`ScoresBySubject` 取趋势序列,**按 `(case_id, rubric_version)` 分段渲染,跨版本不连线**(设计 §5)。
2. 回归报告:调 `store.DiffRuns`,渲染逐维 delta + 是否超噪声带 + 不可比标记。
3. 机械指标并排展示(latency/step_count/usage),当 judge 说"高效"但 step_count 翻倍 → 高亮给人工复核(设计 §4.8)。

**测试要写什么:**
- mock store 返多 rubric_version 序列 → 断言渲染分段、不连线。
- 回归报告含 delta、噪声带判定、不可比标记。
- 机械指标背离 judge 时高亮。

**验收标准:**
- `go test -short ./internal/eval/report/...` 全绿(mock store)。
- 输出肉眼可读:趋势分段清晰、回归项标注明确。

**外部依赖:** 无(mock store);实跑需 Step3 store + PG。**可并行:** 是(与 Step6 并行,二者都只依赖 Step3 store;report 不依赖 replay)。

---

## Step 8 — CLI 入口 cmd/eval(串起来)

**目标:** `backend/cmd/eval/main.go` 提供 4 个子命令,连 pool + 各组件,落地设计 §7 的 CLI 形态。

**新建文件:**
- `cmd/eval/main.go` — flag/子命令路由 + pool 装配。
- `cmd/eval/commands.go`(可选拆分)— 各子命令 handler。
- `cmd/eval/main_test.go`(参数解析纯函数测试,`-short`)。

**做什么:**
1. **装配**:`db.Connect(ctx, os.Getenv("DATABASE_URL"))`(默认 :5433)→ `dbgen.New(pool)` → `store.New(pool)`、`judge.NewClaudeRunner(...)`(读 `ANTHROPIC_API_KEY`)、trajectory/case/replay/report。与 `cmd/server/main.go` 同构。
2. **子命令**(设计 §7,初版):
   - `eval harvest --run <id>` / `--card <id>` — 第 1 层:`case.HarvestRun/Card`。
   - `eval case create --from-run <id> [--rubric file]` — `case.PromoteRun`。
   - `eval replay --case <id> [--k N]` — 第 2 层:`replay.Replay`。
   - `eval report --case <id>` / `--card <id>` — `report.TrendByCase/BySubject`。
3. 只读生产表,只写 eval_*。错误清晰打印,exit code 非 0 on 失败。
4. judge 经 `JudgeRunner` 接口注入(为未来 service 异步化保接口,设计 §7/§9)。

**测试要写什么:**
- 子命令路由 + flag 解析纯函数测试(`-short`,无 DB)。
- smoke(手测,需 PG + API key):`go run ./cmd/eval harvest --run <真实id>` 跑通,落库,`eval report` 能查回。

**验收标准:**
- `go build ./cmd/eval` 通过;`go run ./cmd/eval -h` 列出 4 子命令。
- `go test -short ./...` 全绿(全仓);`go test -tags=integration ./internal/eval/...` 全绿(Docker 起)。
- 端到端手测:harvest → case create → report 链路在真实库上跑通(judge 可 mock 或真 API)。
- 提交前:跑 **code-reviewer** agent(backend CLAUDE.md 强制),`go test -short ./...` + `go test -tags=integration ./...` 双绿。

**外部依赖:** Docker PG:5433;实跑 harvest/replay 需 `ANTHROPIC_API_KEY`。**可并行:** 否(最后串联,依赖全部前序)。

---

## 跨 step 的实证任务(设计要求,落地期必做,挂在相应 step 后)

- **维度正交性实证**(设计 §4.4,挂 Step4 后):在样本上跑 judge 算维度间相关系数,断言 `alignment↔drift` 等 `|r|` 不超 ~0.8;超阈值则合并/重切。写成 `internal/eval/judge/orthogonality_test.go`(需样本,可 gated)。
- **gold-set 校准**(设计 §4.3/§8,挂 Step4 后):建小份人工打分 gold-set,按 `judge_version` 报 judge↔human 一致性(quadratic-weighted kappa)。样本量 + kappa 阈值留实现期标定(设计 §10)。
- 这两项不阻塞 CLI 跑通,但**是"刻度有意义"的唯一证明**,设计明确要求,列为 Step4 的后置交付。

---

## 实现顺序速查

| Step | 标题 | 依赖 | 可并行 |
|---|---|---|---|
| 1 | migration + sqlc + codegen | — | 否(最先) |
| 2 | trajectory 组装器 | (软依赖 1) | 是(与 1/3/4) |
| 3 | store 读写层 | 1 | 是(与 2/4) |
| 4 | judge 引擎 | 2 的类型 | 是(与 2/3) |
| 5 | case 提升 + harvest | 2,3,4 | 否 |
| 6 | replay + diff | 5 | 否 |
| 7 | report | 3 | 是(与 6) |
| 8 | cmd/eval CLI | 全部 | 否(最后) |

**关键路径:** 1 → (2/3/4 并行) → 5 → 6 →(7 并行)→ 8。
