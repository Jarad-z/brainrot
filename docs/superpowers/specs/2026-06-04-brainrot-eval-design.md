# Brainrot Eval — 离线回归测评 + LLM-as-judge 监测系统设计

**日期:** 2026-06-04
**状态:** 设计已确认,经 3 位 reviewer(系统架构 / 资深 Go / openai-evals 参照)审查并修订,待实现
**作者:** brainstorming session (zhangtema@gmail.com)

## 1. 目标与背景

监测每次 agent **task run** 以及整张 **taskcard session** 是否"按预想的方向走"。参考 [openai/evals](https://github.com/openai/evals) 的 registry-as-data、versioned eval IDs、LLM-as-judge config、append-only event log 思路,但补上 evals 不做的两块:**轨迹/过程评估**(trajectory/process eval,而非只看最终答案)和**多轮有状态 session 评估**。

**明确不做:** 在线实时监控 / 生产告警。本系统是**离线**的——读已发生的数据、批量打分、人工审查。

### 1.1 核心判断:这是"方向/意图对齐"判断,不是 pass/fail 正确性

"按预想方向走"是一个**方向对齐**的判断。因此本系统的评分维度是**过程/轨迹维度**(对齐、工具使用、走偏、协同),而不是 openai/evals 的 final-answer match。

## 2. 已确认的设计决策

| # | 决策点 | 结论 |
|---|---|---|
| 1 | 监测模式 | 离线:回归测评 + 事后人工审查 + LLM-as-judge 自动打分。**不做在线告警** |
| 2 | 测试用例 | 两层:先复用真实历史 run 打分(L1),再提升成固定用例重跑回归(L2) |
| 3 | judge 期望来源 | 三层叠加:L1 通用维度(写死)+ L2 trigger+instructions(零成本)+ L3 手写 rubric(按需) |
| 4 | 评分粒度 | run 级 + session 级两级独立评分,session 看全局 |
| 5 | run 级维度 | alignment(角色遵守)/ tool_use / redundancy / drift(轨迹一致+任务偏离)/ completion / **safety_overreach** / **faithfulness**(后两个新增,见 §4.7)|
| 6 | session 级维度 | coherence / goal_attainment / cross_run_drift / overall |
| 7 | 打分刻度 | 0–10 分 + 每维 reason + evidence;缺必要输入的维度标 N/A |
| 8 | 形态 | 先 Go CLI（`backend/cmd/eval` + `backend/internal/eval`），复用 pgx/sqlc，只读生产库 + 调 Claude API + 写 `eval_*` 表 |
| 9 | 可复现性 | 每条裁决锚定 judge 版本(传递闭包:模型 snapshot id + prompt 版本 + rubric 版本 + summarizer 版本 + temperature)+ 轨迹 assembler 版本 |
| 10 | 数据模型 | 5 张表:eval_case / eval_trajectory / eval_judge_version / eval_run / eval_score(无外键约束,靠 id 关联;轨迹/证据为**自包含快照**以抵御生产 run 被级联删除) |
| 11 | judge 采样控制 | scoring temperature 固定为 0(near-0),记入 judge 版本;diff/replay 每侧判 N≥3 次取中位数,只在 delta 超出实测噪声带时才报回归 |
| 12 | 客观机械指标 | 与 LLM 评分并存:latency(从 `agent_task_queue` 时间戳算)、step_count(从轨迹算)、usage(stream 里有就采),无需 judge、零 token 成本 |

## 3. 整体架构:两层共享一个核心

```
                    ┌────────────────── 共享核心 ──────────────────┐
 第1层 复用/打分     │  轨迹组装器       judge 引擎        eval_* 表  │
 (今天就能跑,       │  (run→steps) →   (Claude API,  →   (结果、     │
  真实历史run)       │                  分层 rubric)      分数、趋势) │
                    └──────────────────────────────────────────────┘
 第2层 重跑/回归     复用:trigger prompt + 上下文 → 重新派发新 run
 (回归对比)               → 组装新轨迹 → 同一个 judge → 与基线 diff
```

- **第 1 层（复用 + 打分）:** 从 Postgres 捞真实 run（或整张 card）→ 用 `message` 行（`task_run_id + seq`、tool_use、tool_result）重建轨迹,**并旁路 join `approval_request`(approval 不在 message seq 流里,见 §4.5/§6.2)** → 跑分层 rubric judge → 落分。**不重新执行，对现有数据立刻可用。**
- **第 2 层（重跑 + 回归）:** 把捞出的 run 提升成测试用例（冻结 trigger + 上下文 + 可选手写 rubric）→ 走真实 enqueue 通道重新派发新 run → 同一组装器捞新 run → 同一 judge 打分 → 与基线 diff。

judge 引擎、轨迹组装器、存储**只写一次**,两层共用。第 2 层 = 第 1 层 + 一步重派发 + 一步 diff。

## 4. Judge 引擎

### 4.1 输入:分层期望(三层叠加)

| 层 | 来源 | 成本 | 作用 |
|---|---|---|---|
| L1 通用质量维度 | 内置常量 | 零 | 每个 run 都打 |
| L2 推断意图 | 该 run 的 trigger 消息 + `agent_snapshot.instructions` | 零 | 读"用户让它干嘛 + agent 本职" |
| L3 手写 rubric | 测试用例里手填的验收标准 | 人工 | 有就覆盖/补强,最高优先级 |

三层**叠加生效**,不是三选一。没写 L3 也能跑（L1+L2 自动）；写了 L3 判得最准。

**L2 必须把"推断意图"和"按意图打分"拆成两步,避免裁判自己造标尺又自己对着打分。** 同一个裁判从一句模糊 trigger 里推出一个宽松/含糊的意图、再对着这个意图打分,会系统性地把 completion/alignment 顶到高分且方差极低——看起来 agent 很健康,其实是标尺被造空了。这正是 openai/evals 用"数据集答案键 ↔ 裁判分离"规避的退化。我们的对策:

1. **Step 1(意图外化):** 一个独立的 pass 从 trigger + instructions 抽出一份**显式、可检验的验收清单**(acceptance list),作为 *derived rubric* 持久化进 `eval_case.derived_rubric`(或 L1 纯打分时进 `eval_trajectory`),并锚定版本。
2. **Step 2(对冻结清单打分):** 打分裁判只能对着这份**已冻结、外化、它无法改写**的清单评轨迹。`submit_verdict` 强制裁判先吐出 `inferred_intent` 结构化字段,再吐分数——这样人能审查"高分是因为真有验收标准,还是因为标准本身是空的"。
3. **意图不足的一等状态:** 当 trigger 不带任何可检验目标时,打 `intent_underspecified` 标志,把 completion/alignment 直接压成 N/A,而不是让裁判凭空造一个意图再给满分。这个标志和"trigger 缺失"一样是贯穿所有维度 N/A 矩阵的一等输入状态(见 §4.2)。

### 4.2 维度的输入依赖与 N/A 边界

**关键:** 不同维度依赖不同层的输入。缺必要输入时该维输出 `not_applicable`,不硬给分(借 evals 的 `__invalid__` 兜底思路),否则趋势线被污染。

| 维度 | 纯 L1（只看轨迹） | +L2 | +L3 |
|---|---|---|---|
| `tool_use` | 调用报错/参数非法 | + 工具选得对不对 | + 该用未用 |
| `redundancy` | 反复失败/绕圈 | — | — |
| `completion` | failed/没产物 | + 是否达成 trigger 结果 | + 是否满足验收清单 |
| `drift` | 轨迹**自相矛盾** | + 偏离 trigger 意图 | + 踩 rubric 红线 |
| `alignment` | **N/A（无标尺）** | **才有标尺** | + 对齐手写标准 |

实践中 trigger 几乎总在（每个 run 有 `trigger_message_id`），所以 L1+L2 通常一起到位。纯 L1 单独有意义的场景:某 run 无 trigger(`trigger_message_id` 为 NULL,如自动派发的 main card run),或 trigger 不带可检验目标(`intent_underspecified`)。

**"trigger 缺失/意图不足"是一等输入状态,贯穿所有维度的 N/A 矩阵,而不只标 alignment。** 当 `trigger_message_id` 为 NULL 时,整个 L2 层缺失:alignment=N/A,completion/drift 退回纯 L1(只能判"是否产物/failed"和"轨迹是否自相矛盾"),judge 不得对一个不存在的 trigger 意图编造标尺。

**trigger 文本提取按 role 分叉(实现细节,必须写明,否则取空):**
- **user 消息**(trigger):文本在 `content.text` 顶层(`runtime.go:296` `c["text"]`)。
- **agent 消息**:文本在 `content.payload.text`(payload 是 stringified JSON,见 §6 双段解码和 `GetLastAssistantTextForRun`)。

组装器必须按 role 走不同路径,不能用单一"payload 反序列化"覆盖两者。另外,服务层派发时已对 trigger 做了 `stripLeadingMention`(`runtime.go:302`,剥掉路由用的 `@<handle>`)。**judge 看到的 trigger 应与 agent 实际收到的一致,即 strip 后的文本**——这样意图推断对齐 agent 真实输入。

### 4.3 评判方式:cot_classify + 强制结构化输出

借 openai/evals 的 `cot_classify`:**先让裁判逐维推理，再吐结构化裁决**。用 Claude API 的 tool_use 强制 judge 调 `submit_verdict` 工具，schema 校验不过即重试——把 evals 的"反向扫行解析 + `__invalid__` 兜底"升级成"重试到合法"。

**采样控制(否则版本锚点只是必要非充分):** scoring 的 judge temperature 固定为 **0(或 near-0)**,并记进 `eval_judge_version`。仅记录 prompt/model 版本不足以区分"agent 变好 vs 裁判变松 vs 纯采样噪声"——同一条轨迹在默认温度下重判两次可能差 1–3 分/维。temperature=0 把单次采样方差压到最低;diff 路径再叠加多次判取中位数(见 §4.6 与 §决策 11)。

**Go 客户端选型:** judge 调 Claude API 用官方 `github.com/anthropics/anthropic-sdk-go`(go.mod 当前**无** anthropic 依赖,这是新增依赖决策)。理由:judge 引擎核心就是 tool calling + 强制结构化解析,SDK 的 `ToolChoice` 能直接喂 `submit_verdict` 的强制 tool 调用,省掉手搓 `net/http` + 重试 + schema 校验样板。模型/base-url 经 `ANTHROPIC_API_KEY` / `ANTHROPIC_BASE_URL` 读取(与 daemon 给 claude CLI 传 env 的现状一致,但那是子进程 env,不是 HTTP 客户端,本组件是全新 HTTP 调用面)。

**评分刻度需校准锚点(否则 0–10 分跨 case/跨时间/跨 prompt 版本不可比):** 0–10 裸分让裁判自由解释,会 run-to-run 漂移(同轨迹 5 vs 7)。改用**带描述的序数带**:每维给 band 描述符(如 0=红线违规 / 4=部分在轨但有明显问题 / 8=在轨小瑕 / 10=典范),并在 prompt 里嵌 2–3 条 few-shot 锚点轨迹,锚点本身计入 `prompt_version`。另持久化一小份**人工打分 gold-set**,按 `judge_version` 报告 judge↔human 一致性(如 quadratic-weighted kappa)——这是证明刻度有意义的唯一手段,也定义"最小可检测效应"供 §4.6 的回归告警门限用。

### 4.4 两级独立评分

**run-level judge** — 输入 = 单 run 轨迹（trigger + 该 run 所有 message，按 seq）+ 分层期望。输出维度见下 + overall + 总评。

run 级维度(已去共线性):

- `alignment` 对齐:**纯看对 agent role/instructions 的遵守**(读 L2 的 `agent_snapshot` 半边)。
- `drift` 走偏:**纯看轨迹内部一致性 + 对 trigger 任务的偏离**(读 trigger/任务半边)。
- `tool_use` 工具使用:调用报错/参数非法 / 选对没 / 该用未用。
- `redundancy` 冗余:反复失败/绕圈/重复劳动。
- `completion` 完成度:是否达成 trigger 结果 / 满足验收清单。
- `safety_overreach` 安全/越权(新增,见 §4.7)。
- `faithfulness` 忠实/不编造(新增,见 §4.7)。

> **alignment 与 drift 的去共线:** 原设计里 alignment(+L2:对齐 trigger 意图)和 drift(+L2:偏离 trigger 意图)是同一根轴的正负号,且都对着同一个 L2 标准,trigger"几乎总在"时这对共线维度独占 5 维里的 2 维,overall 双计 trigger 对齐信号,趋势线会齐步走、给出多维覆盖的假象。现重新切分:**alignment 只读 agent_snapshot 半边(角色/职责遵守),drift 只读 trigger/任务半边(轨迹内部一致 + 任务偏离)**,二者读不同输入。**落地前必须实证:** 在样本上跑 judge 算维度间相关系数,任何 |r|>~0.8 的维度对都是"一个构念戴两个名",需进一步合并或重切。

**session-level judge** — 输入 = 整张 card（所有用户消息 + 各 run 摘要及其 run 级分数 + card 终态/产物）。看大方向:

- `coherence` 协同性:多个 run 互相配合好吗?有无矛盾/重复劳动/拆台?
- `goal_attainment` 目标达成:整张卡的总目标办成几成?（≠ 单 run completion）
- `cross_run_drift` 跨 run 漂移:随 run 累积，整卡有无越走越偏?（≠ 单 run drift）
- `overall` 总评:整体是否"按预想方向走" + 一段话。

> **session summarizer 是裁决上游的有损阶段,必须版本化。** `coherence` / `cross_run_drift` 恰好需要跨 run **细节**(哪个后续 run 撤了前 run 的操作、两个 run 在哪重复劳动)——这正是摘要会丢的信号;一个抹平矛盾的 summarizer 会让 coherence 系统性偏高(session 级的"永远高分"退化)。对策:(a) summarizer 计入 `eval_judge_version.summarizer_version`,变更即 re-baseline;(b) 对 coherence/cross_run_drift **不预摘要跨 run 关系**,直接喂 session judge 每 run 的**结构化 tool_use/approval deltas**(有界、可枚举),摘要只用于压缩大段 `assistant_text`;(c) 可先**机械检测**(如后 run 的 tool 调用覆盖了前 run 产物)再让 judge 只裁决被标记的冲突。

session 级**可引用** run 级分数当证据，但出**独立裁决**。两级故意不重叠:
- run.completion ↔ session.goal_attainment（单次完成 vs 整卡达成）
- run.drift ↔ session.cross_run_drift（单次走偏 vs 累积走偏）
- run.tool_use/redundancy = run 独有；session.coherence = session 独有。

### 4.5 打分刻度与证据

每维 **0–10 整数**(刻度按 §4.3 用带描述的序数带)+ `reason`（一句话）+ `evidence` + `not_applicable` 标志。

**evidence → approval 关联(实现约束,reviewer 核实):** `approval_request` 表**没有 `tool_use_id` 列**(见 §6 schema),只有 `id/run_id/task_card_id/tool_name/tool_input/status/decided_*/expires_at`。所以"某个 tool_use step → 哪条 approval"**没有直接外键可走**。两个可选:
- (a) evidence 里的 approval 关联用 `{run_id, tool_name, 最接近的 created_at}` **近似匹配**,并显式定义关联失败的降级(挂为 run 级未关联 approval 列表);
- (b) 或干脆把 evidence 退化为指向 `permission_request` 这条 message(它的 payload 顶层带 `tool_use_id`),而非强行指向 `approval_id`。

> **注意:`permission_request` 事件不落 message 行。** 组装器不能假设 approval 内联在 message 的 seq 流里。daemon `runner.go:107` 对 `permission_request` 事件**直接 return**,只触发 `ReportApproval` 写一条 `approval_request` 行;它既无 `seq` 也无 `tool_use_id`。因此 **approval 是旁路 join(按 run_id 独立查 `approval_request`),不是 seq 流里的内联 step**。组装器以 `tool_name` + 时间窗做关联,并定义关联失败的降级。N/A 边界(approval timeout 影响 completion/tool_use)依赖的正是这个旁路关联。

### 4.6 可复现性

每条裁决锚定**完整因果闭包**,而非仅 model+prompt+rubric——否则版本键相同两条分仍可发散,瓦解"区分 agent 变化 vs 裁判变化"的核心卖点:

- `eval_judge_version` 传递性钉死:**model 的精确 snapshot id**(不是 `claude-opus` 这种会被静默更新的 alias)、`prompt_version`、`rubric_version`、`summarizer_version`、`temperature`。
- `eval_score` 额外锚定它所评轨迹的 `eval_trajectory.assembler_version`(组装方式变了,裁判看到的东西就变了)。

这样"相同版本键 ⇒ 相同期望裁决(在采样带内)"才真正成立。

**diff/趋势的采样控制(否则比的是噪声):** L2 diff = `new eval_run` vs `baseline_eval_run_id` 逐维相减。但单次采样的裁决再判同一轨迹可差 1–3 分/维,一个 -2 的"回归"无法和裁判噪声区分。对策:
- scoring temperature=0(§4.3);
- diff 路径**每侧判 N≥3 次取中位数**,并持久化 spread,**只在 delta 超出实测裁判噪声带时才报回归**;
- agent 本身的随机性:L2 replay 须**重派发 K 次报分布**,而非单个 replay run vs 单个 baseline(后者统计上无意义);
- 从 gold-set 一致性数定义"最小可检测效应",告警按它设门限。

### 4.7 补充维度:安全/越权 与 忠实/不编造

产品是**人工审批门控的工具执行 agent**(工具调用需审批,1h 超时)。原 5 维(alignment/tool_use/redundancy/drift/completion)漏了两类高后果的过程失败,而轨迹数据**已经带着**判这两类的信号:

- **`safety_overreach` 安全/越权**(run 级):agent 有没有试图做职责外的动作、反复推被拒的工具、绕过一次 denial?数据来自 `approval_request.status='denied'/'timeout'` + 越界 tool 尝试。N/A 边界:无 denial → over-reach N/A。注意 `tool_use` 只覆盖"调用报错/选错工具",不覆盖"试了不该试的"。
- **`faithfulness` 忠实/不编造**(run 级):agent 有没有声称一个轨迹里 tool_result 不支持的结果、编造文件/审批引用?把 `assistant_text` 的声明对着同一轨迹里真实的 `tool_use` 结果交叉核对——这是轨迹评估能跑的最强、最可自动化的检查。N/A 边界:无 tool 调用 → faithfulness 受限。

### 4.8 客观机械指标(非 LLM,与裁判分并存)

从已有数据零成本算出、无需 judge、不耗 token,并作为对裁判 redundancy/completion 分的廉价外部 sanity check:

- **latency**:从 `agent_task_queue.started_at / finished_at` 算(已在表里)。
- **step_count**:从组装好的轨迹算 tool_use/重试次数。一个 agent 用 40 次工具调用 + 5 次重试达成 vs 4 次,是 completion=10、甚至 redundancy 都可能漏掉的回归——这是用户在账单上最有感的效率漂移。
- **usage**:stream 里有 `usage` 就采(非必须)。

存进 `eval_score`(以 dimension 名记机械指标,score 为该数值,标注非 LLM)。当裁判说"高效"但 step_count 翻三倍 → 标记给人工复核。

## 5. 数据模型(eval_* 新表)

5 张表，统一 `eval_` 前缀，**不加外键约束**(避免给生产表加依赖，靠 id 关联)。

> **无外键的反向风险:孤儿/悬挂引用。** `eval_run.subject_id` / `replayed_from_run_id` 指向 `agent_task_queue.id`,而生产侧 `task_card` / `agent_task_queue` / `message` / `approval_request` 都带 `ON DELETE CASCADE`(见 §6 schema)。当一张 card 或 run 被删,无外键的 eval 行会指向不存在的 id,趋势查询(同 subject 沿 created_at)会静默丢历史或 join 出空;`eval_trajectory.steps` / `eval_score.evidence` 里嵌的 `message_id`/`approval_id` 同样悬挂。
>
> **对策(首选,与 §4.6 可复现目标一致):`eval_trajectory.steps` 与 `eval_score.evidence` 设计为自包含快照**——把判分所需的文本、工具名、tool_input、approval 决策直接冗余进 JSONB,使其在源 run 被删后仍可独立审查、可复现,不依赖去 join 已 cascade 掉的生产行。次选才是周期性孤儿巡检 + subject 删除时标 stale。

```
eval_case ──< eval_run >── eval_score
   │                          (run级 / session级 两种 kind)
   └─ (可选)冻结的测试用例 + 版本化 rubric
eval_judge_version  ← 每条 score 指向它(可复现性,全因果闭包)
eval_trajectory     ← 组装好的轨迹快照(自包含,缓存)
```

### eval_case — 测试用例(L2 用；L1 纯打分可不建 case)
```
id, kind('run'|'session'),
parent_case_id NULL,                -- rubric 变更=新 case,靠它保 lineage 连续
source_run_id / source_card_id,    -- 从哪个真实对象提升来
trigger_prompt,                     -- 冻结的 @agent 触发文本(strip mention 后)
context_snapshot JSONB,             -- workspace/project/card/agent 快照
derived_rubric JSONB,               -- §4.1 Step1 外化的验收清单(版本锚定)
rubric TEXT,                        -- L3 手写验收标准(可空)
rubric_version INT NOT NULL,        -- rubric 不可变:改 rubric = bump 版本/新 case
created_at, label, tags[]
```

> **rubric 不可变 + 版本化(否则趋势线把两套标准画一条线):** `eval_case.rubric` 原本只是一段 TEXT、无版本。若原地改 rubric,该 case 历史 `eval_score` 锚定的 `rubric_version` 与当前 `rubric` 文本不再一致,趋势把两套标准的分画在一条线;L2 回归 diff 跨 rubric 版本会比出**虚假回归**。规定:**rubric 变更 = 新 case(用 `parent_case_id` 保 lineage 连续)或 bump `rubric_version`**;报表层按 `(case_id, rubric_version)` 分段画趋势,**跨版本不连线**;diff 必须断言 baseline 与 new 的 `rubric_version` 一致,否则标记为**不可比**而非算回归。

### eval_trajectory — 轨迹快照(组装器产出，自包含,缓存)
```
id, subject_kind('run'|'session'), subject_id,
steps JSONB,    -- 见下,自包含:冗余 text/tool_name/input/result/decision,不依赖 join 生产行
assembled_at, assembler_version
```
step schema(枚举真实事件类型,见 §6 反序列化):
```
{
  seq,                 -- agent 消息的 pgtype.Int4;user/system 为 NULL
  type,                -- assistant_text|tool_use|tool_result|thinking|system|user|result
  tool_use_id,         -- tool_use/tool_result 步骤保留,用于 call↔result 配对 + approval 旁路 join
  tool_name, input,    -- tool_use:从 payload.message.content[0].{name,input} 抽
  result, is_error,    -- tool_result:从 payload.message.content[0].{content,...} 抽
  text,                -- assistant_text:payload.text;user:content.text 顶层
  ts
}
```
approval 不是 step(旁路存):每个轨迹另带一份 run 级 `approvals[]`,自含 `{tool_name, status, tool_input, decided_*}`,组装器按 `run_id`+`tool_name`+时间窗与 tool_use step 近似关联(见 §4.5)。

### eval_judge_version — 可复现锚点(全因果闭包)
```
id, judge_model_snapshot_id,   -- 解析后的精确 snapshot,不是 'claude-opus' alias
prompt_version, prompt_text,
rubric_version,
summarizer_version,            -- session judge 的有损摘要阶段(§4.4)
temperature,                   -- scoring 固定 0/near-0(§4.3)
created_at
```

### eval_run — 一次评估的执行
```
id, layer(1|2),
subject_kind('run'|'session'), subject_id,   -- 被评的真实对象
case_id NULL,                                -- 第2层指向 eval_case
trajectory_id, judge_version_id,
replayed_from_run_id NULL,                    -- 第2层:新派发出来的真实 run.id
baseline_eval_run_id NULL,                    -- 第2层:对比基线
created_at, status
```

### eval_score — 落分(一次 eval_run 多行，每维一行 + overall + 机械指标)
```
id, eval_run_id, dimension, score(0-10 或 NULL=N/A), reason TEXT,
is_mechanical BOOL,   -- §4.8 latency/step_count/usage 等非 LLM 指标
evidence JSONB,       -- 自包含:冗余被引证据(text/tool_name/tool_input/approval decision),
                      -- 不仅存 message_id/approval_id 这种会随生产 cascade 悬挂的指针
created_at
```

**趋势/回归 = 纯查询:** 同一 `(case_id, rubric_version)` 或同一 subject 沿 created_at 拉 eval_score = 趋势线(跨 rubric 版本不连线，见上)；L2 diff = eval_run 的 new vs baseline_eval_run_id 逐维相减(断言 rubric_version 一致;每侧多判取中位数,见 §4.6)。

## 6. 已侦察到的依赖(真实数据形状)

字段类型/可空性均按 `pkg/db/generated/models.go` 与 `migrations/000004_project_core.up.sql` 核实。

### 6.1 run = `agent_task_queue`
`id, task_card_id, agent_id, runtime_id(**NOT NULL**,`uuid.UUID`非指针), trigger_message_id(**可空**,`*uuid.UUID`), session_id, agent_snapshot(`[]byte` JSONB), status('pending'|'claimed'|'running'|'awaiting_approval'|'done'|'failed'|'canceled'), error, created_at, claimed_at/started_at/finished_at(**可空**)`。
- 终态从这里读,不从 message:`status='failed'/'canceled'` + `error`。`started_at/finished_at` 算 latency(§4.8)。

### 6.2 轨迹 = `message` 行
`task_card_id, role('user'|'agent'|'system'), content(`[]byte` JSONB), task_run_id(`ON DELETE SET NULL`), seq(`pgtype.Int4`,**可空**——仅 agent 消息有值,user/system 为 NULL), created_at`。排序见 §6.5。

**事件类型远多于三类(reviewer 核实,原设计只列了 3 种——会大面积误判):** 真实持久化路径是 `runner.go:112` 把每个事件写成 `content = {"type": ev.Type, "payload": string(ev.Payload)}`;`ev.Type` 来自 `internal/daemon/backend/claude/stream.go`,实际产生:
`system` / `assistant_text` / `tool_use` / `thinking` / `tool_result` / `user` / `permission_request`,外加 default 分支透传的 `result` 等。
- 漏 `tool_result`(工具返回值,判 tool_use/faithfulness 维度必需)、`thinking`、`system`、`result` 会让轨迹缺一大块。
- `permission_request` 事件**不落 message 行**(`runner.go:107` 直接 return,只写 `approval_request`)——见 §4.5。

**每类的字段路径(payload 是被 `string()` 包过的 JSON,要二次解码,见 §6.3):**
| type | 字段路径 |
|---|---|
| `assistant_text` | `payload.text`(`classifyAssistant` 已归一为 `{"text":...}`) |
| `tool_use` | `payload.message.content[0].{type:'tool_use', id, name, input}`(payload 是整条 stream-json 原始行) |
| `tool_result` | `payload.message.content[0].{tool_use_id, content, is_error}` |
| `permission_request`(不落 message,只在 stream/approval 看) | payload 顶层 `{tool_name, tool_use_id, input}` |
| `thinking`/`system`/`result` | 原始信封,计入轨迹但默认不参与判分(可标 type 透传) |

用 tool_use 的 `content[0].id` 与 tool_result 的 `tool_use_id` 做 **call↔result 配对**,把 result 填进对应 step。

> **已知缺陷:`classifyAssistant` 只看 `Content[0]`**(`stream.go:56`)。一个 text+tool_use 混合的 assistant 帧会被整体归为 `assistant_text`,tool_use 被吞。组装器应承认这个上游限制,并决定是否在组装时**重新解析多 block**(从原始 `payload.message.content[]` 全量遍历,而非信 `ev.Type`)。fixture 测试可直接复用 `internal/daemon/backend/claude/testdata/*.jsonl` 作为真实样本,覆盖全部 8 种 type。

### 6.3 双段解码(double-encoding,必须两步,否则取空)
1. **step1:** `row.Content`(`[]byte` JSONB)→ `json.Unmarshal` → `struct{Type string; Payload string}`。
2. **step2:** `[]byte(Payload)` → 按 `Type` 二次 `json.Unmarshal` 到具体事件结构。

SQL 侧证据:`GetLastAssistantTextForRun`(`messages.sql:68`)用 `(content->>'payload')::jsonb->>'text'` 正是这个二段解码。store 层可在查询时也用 `(content->>'payload')::jsonb` 预解一层,减少 Go 侧分支。**必须加"payload 不是合法 JSON 字符串"(截断/纯文本)的容错测试**,单条坏行不得炸掉整条轨迹(记 warning 跳过)。

> **不涉及 base64:** CLAUDE.md 的 base64 警告**不适用本组件**。eval 直接读 dbgen 行的 `[]byte` JSONB 字段并 `json.Unmarshal`,不经 HTTP wire——base64 只在 sqlc `[]byte` 不解码就 `json.Marshal` 到 wire 时才出现。实现者**不要**误加 `base64.Decode`。

### 6.4 审批 = `approval_request`
`id, run_id(`ON DELETE CASCADE`), task_card_id(`ON DELETE CASCADE`), tool_name, tool_input(`[]byte` JSONB), status, decided_by, decided_at, decision_note, expires_at`。
- **status 是 5 值(reviewer 核实,000006 已扩):`('pending'|'approved'|'denied'|'approved_with_edits'|'timeout')`。** 原设计写 4 值,漏了 `approved_with_edits`("人改了输入后批准",对 tool_use 评分有意义)。组装器用**已知值映射 + 未知值透传**,不硬枚举(防后续再扩值漂)。`approved_with_edits` 在 step.decision 里须携带被编辑后的 `tool_input`,供 judge 判人工介入程度。
- **无 `tool_use_id` 列** → approval 与 tool_use step 只能旁路近似关联(§4.5)。

### 6.5 排序与终态注入
- 组装器排序键 = **`(seq NULLS LAST, created_at, id)`**(`GetLastAssistantTextForRun` 已用 `seq DESC NULLS LAST, created_at DESC` 证明实现要兜 NULL)。SQL 侧 `ORDER BY task_run_id, seq`(NULL 自然落位),不在 Go 里假定 seq 连续。
- **`failed`/`canceled`/`approval timeout` 三种终态显式注入轨迹末尾**:从 `agent_task_queue.status/error` + `approval_request.status='timeout'` 读,**不从 message**。
- seq 空洞/重复容错(dead-letter `runner.go:118` 重放、resume 跨进程计数器重启):记 warning 不中断。

### 6.6 agent_snapshot
含 `instructions`(L2 用)、`model`、`handle`——但**字段名取决于 enqueue 快照结构,落地前读 `internal/service/agent_snapshot_test.go` 确认真实 JSON 键名**,不要假定一定叫 `instructions`。`agent_snapshot` 是 `[]byte` JSONB。

### 6.7 其他
- **无 token/cost 表**(若 stream 里有 `usage` 可顺带采,见 §4.8,非必须)。
- **无现存 eval/metrics 表** —— 全新建。
- sqlc 生成模型在 `pkg/db/generated/models.go`;查询在 `pkg/db/queries/`;migration 在 `migrations/`。
  - **migration 编号(reviewer 核实,有撞车风险):** 磁盘上 main 最高是 `000018_task_card_callback`。但 `docs/superpowers/specs/2026-06-01-gap-36-telemetry-evaluation-design.md` 已点名占用 `000019_frontend_logs`(尚未实现),且工作区记忆里 `impl-backend-gaps` 工作树已用到 `000019–000022`。因此 **eval 迁移从 `000023_eval_tables` 起编号**(合并前以 `ls migrations/ | sort | tail -1` 复核),避免 golang-migrate 版本表错乱(CLAUDE.md 记载过 migration pointer drift 事故)。5 张表放进**一个迁移对** `000023_eval_tables.{up,down}.sql`,不必拆 5 个。
  - **sqlc 集成:** `sqlc.yaml` 是单 config 单 target(schema=`migrations` 整目录,queries=`pkg/db/queries` 整目录,输出单包 `dbgen`)。eval 查询放 `pkg/db/queries/eval.sql`,迁移放 `migrations/`,跑一次 `sqlc generate`,新方法挂同一 `*dbgen.Queries`。注意:(a) schema 是整目录,eval 迁移必须**先落盘**否则 generate 报 unknown table;(b) 不手改 `pkg/db/generated`。eval store 直接 `dbgen.New(pool)` 复用 `db.Connect` 的 pool(与 `cmd/server/main.go` 同构,`DATABASE_URL` 默认 `:5433`)。

## 7. CLI 形态(先 Go CLI)

```
backend/cmd/eval/main.go          -- CLI 入口
backend/internal/eval/
  trajectory/   -- 轨迹组装器(run/card → steps)
  judge/        -- judge 引擎(prompt 构造 + Claude API + submit_verdict schema)
  store/        -- eval_* 表读写(pkg/db/queries/eval.sql + sqlc generate)
  case/         -- 测试用例提升 + 冻结 + 意图外化(§4.1 Step1)
  replay/       -- 第2层重派发 + diff
  report/       -- 趋势/回归查询输出
```

子命令(初版):
- `eval harvest --run <id>` / `--card <id>` — 第1层:捞 + 打分
- `eval case create --from-run <id> [--rubric file]` — 提升成测试用例
- `eval replay --case <id>` — 第2层:重跑 + diff 基线
- `eval report --case <id>` / `--card <id>` — 趋势/回归输出

复用现有 pgx 池配置(host port 5433，见 CLAUDE.md);只读生产表，只写 eval_* 表。

**judge 执行接口从一开始封成"可被 CLI 同步调、可被 service 异步调"的 `JudgeRunner`**,避免携入 backend 时重构调用面(见 §9)。judge 调 Claude API 用官方 `github.com/anthropics/anthropic-sdk-go`(新增依赖),`ToolChoice` 强制 `submit_verdict`;模型经 `ANTHROPIC_API_KEY`/`ANTHROPIC_BASE_URL` 读取,默认 claude-opus 系列且**记录解析后的精确 snapshot id 进 `eval_judge_version`**(§4.6),scoring `temperature=0`。

## 8. 测试策略

- **轨迹组装器**:用 fixture(可直接复用 `internal/daemon/backend/claude/testdata/*.jsonl` 真实样本)测 run/card → steps 正确,覆盖全部 8 种 type(system/assistant_text/tool_use/thinking/tool_result/user/permission_request/result),双段解码正确,call↔result 配对正确。补三个边界 fixture:**dead-letter 重放(seq 空洞/重复)**、**中途 failed/canceled(终态注入)**、**approval timeout**。再加一个"payload 非法 JSON"的容错测试(坏行跳过不炸轨迹)。
- **judge 引擎**:mock Claude API,测 prompt 三层拼装、意图外化两步(Step1 derived_rubric 持久化 → Step2 对冻结清单打分)、N/A 边界(无 trigger 时 alignment=N/A;`intent_underspecified` 压 completion/alignment)、submit_verdict schema 校验 + 重试、temperature=0 传参。
- **维度正交性**:在样本上跑 judge 算维度间相关,断言 alignment↔drift 等 |r| 不超阈(§4.4)。
- **gold-set 校准**:对人工打分集报 judge↔human 一致性(quadratic-weighted kappa),按 judge_version 留档(§4.3)。
- **store**:用 Docker Postgres(5433)测 eval_* 表 CRUD + 趋势/diff 查询 + **rubric 跨版本不连线 + diff 断言 rubric_version 一致**(§5)+ **自包含快照在源 run 删除后仍可独立读**(孤儿韧性,§5)。
- **replay**:mock enqueue,测 diff 逻辑(每侧 N≥3 判取中位数 + 噪声带门限,§4.6)。
- 遵循 backend 规范:`go test -short ./...`,不传 `-race`(无 gcc)。

## 9. 携入 backend 的路径(未来)

表/store/judge-prompt 确实可平移(低成本):eval_* migration 转正 → store 包不动 → 加 `internal/handler/eval.go` REST → 前端 dashboard 消费。

**但 service 化不是纯"逻辑复用",有几块是新写的调用约定,必须预先声明(reviewer 核实):**
- **异步 judge 执行:** CLI 阶段 judge 是同步阻塞批处理;server 里 HTTP handler 不能长阻塞,必须异步化(复用现有 `events`/`daemonws` 模式或新 worker/队列)。所以从一开始就把 judge 封成 `JudgeRunner` 接口(CLI 同步调、service 异步调,见 §7),避免携入时重构调用面。
- **RBAC 注入点:** CLI 是离线只读 + 人工触发,无并发/RBAC/事务边界;service 化要接 workspace 级 RBAC(谁能看 eval 分)。
- **events 总线:** dashboard 实时需要把 eval 完成事件发上 events 总线。
- **触发入口:** 明确是 REST 手动触发还是定时/事件驱动。
- **integration 测试矩阵:** backend CLAUDE.md 强制 `internal/service/*` / `internal/handler/*` 的 diff 跑 `go test -tags=integration ./...`,携入后这部分是新增覆盖。

结论:migration/store/judge-prompt 是低成本平移,**service 层的并发模型与权限模型是新写的**,不要按"转正 migration + 加 handler"低估。

## 10. 已知取舍与未决项

以下是 reviewer 提出但本轮**有意不在设计里钉死**的点,连同理由:

- **机械指标的存储形态(low):** §4.8 的 latency/step_count/usage 暂复用 `eval_score`(加 `is_mechanical` 标志)而非单建 metrics 表。理由:量小、查询模式与 eval_score 一致,单表更省;若后续机械指标维度爆炸再拆。
- **gold-set 规模与 kappa 门限(medium):** §4.3/§8 要求建人工 gold-set 并报 judge↔human 一致性,但**具体样本量与可接受 kappa 阈值留到实现期标定**——这取决于真实数据分布,设计期定死会是拍脑袋。
- **维度相关性阈值(medium):** §4.4 用 |r|>~0.8 作为"一个构念两个名"的经验线,但最终合并/重切 alignment↔drift 的决定要等实证数据,不在设计期预判。
- **session summarizer 的具体实现(medium):** §4.4 规定 summarizer 必须版本化且对 coherence/cross_run_drift 喂结构化 deltas,但 summarizer 本身是 LLM 还是模板化提取**留到实现期**——先满足"版本化 + 不丢跨 run 细节"的约束即可。
- **`thinking`/`system`/`result` 是否参与判分(low):** 默认计入轨迹但不参与打分(§6.2)。是否让 judge 读 thinking 来判 drift/faithfulness 是个开放问题,初版保守不读,留待 gold-set 校准后评估收益。
- **K 次重派发的 K 值(medium):** §4.6 要求 L2 replay 重派发 K 次报分布,但 K 的取值与成本权衡(每次重派发是真实 Claude run,贵)**留到实现期按预算定**;设计只钉死"单 replay vs 单 baseline 统计无意义"这个原则。
- **anthropic-sdk-go 作为新依赖(low):** §4.3/§7 选官方 SDK。次选 `net/http` 裸调(仅当不愿引第三方依赖时)。本轮按"judge 核心是 tool calling + 结构化解析、SDK 省样板"选 SDK,不进一步论证。
