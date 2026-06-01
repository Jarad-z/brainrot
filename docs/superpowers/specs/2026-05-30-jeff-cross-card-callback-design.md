# Jeff 跨卡回调（Cross-Card Callback）设计

**日期**：2026-05-30
**状态**：🟢 方案已定 — 经多 agent 对抗式审查否决 Approach A（「零后端改动」前提不成立），**用户拍板走 Approach B（一等公民回调语义）**。下一步进 writing-plans 出实现计划。
**作者**：与用户 brainstorm + 6 路 workflow 审查（43 agent，28 条确认问题）

---

## 1. 问题

Jeff（`examples/agents/jeff/CLAUDE.md`）是 Brainrot 的「协作总管」agent：澄清 → 出计划 → 派活 → 跟踪汇报，自己不干活。

现有 Jeff 合同（CLAUDE.md §6）默认**所有协作都在 Jeff 自己这张卡里**完成：子 agent 在同卡跑，Jeff 用 `poll_children()`（§5.1）**轮询同卡的子 run** 状态，做完就地聚合。

用户想要的是**跨卡拓扑**：

- Jeff 活在一张 **main 卡**里。
- 真正干活的子任务派到**别的卡**（这些卡有的是 Jeff 派生的，有的是用户手建的）。
- 子卡的活做完后，需要一种机制把结果「回调」回 main 卡里的 Jeff，让他聚合后汇报给用户。

**核心障碍**：跨卡后 Jeff 轮询不到外卡的 run（`poll_children` 只看 `$TASK_ID`=main 卡的 run）。而想用 `--mention-agent` 把 Jeff @ 回来唤醒，又会触发 CLAUDE.md §4.3 的红线（互相 @ → 互相新派 run → 账单循环）。所以「**没办法回调 Jeff**」。

此外用户希望：子卡 run 做完后，UI 弹一个选择——**「继续在这张卡干」** vs **「满意了，回调 Jeff」**——看完结果再人工拍板。

---

## 2. 用户确认的需求决策

| 维度 | 决策 |
|---|---|
| 派活拓扑 | 跨卡。Jeff 在 main 卡，活派到别的卡。 |
| 触发方式 | 手动按钮（默认）+ 每卡可选「自动回调」开关，**两者都要**。 |
| 子卡来源 | 两种都有（Jeff 派生 / 用户手建）→ 寻址「能自动读就读，读不到让人手选 Jeff 卡」。 |
| 回调递什么 | 子卡 agent **最后那段话**（该 run 在子卡的最后一条 agent 消息正文）+ 该 run 的状态（done/failed/canceled）。**Jeff 不读整张外卡。** |
| 按钮时机 | 所有卡 run 做完都弹两个按钮。 |

---

## 3. 现状代码事实（探查确认）

| # | 事实 | 证据 |
|---|---|---|
| F1 | `task_card` 表**无任何父子字段、无 metadata 列**。任务扁平，只有 task→project。卡上唯一可写自由文本 = `title` / `summary`。 | `backend/migrations/000004_project_core.up.sql:13-24` |
| F2 | 唤醒 agent 跑 run 的**唯一原生手段** = `message append --mention-agent` → `Message.AppendUser()` → `EnqueueTask()`。`InsertUserMessage` 把 role 硬编码为 `'user'`。 | `backend/internal/service/message.go:61-184`；`backend/pkg/db/queries/messages.sql:1-3`；`backend/pkg/db/queries/queue.sql:1-6` |
| F3 | partial unique index `idx_task_queue_card_active`：一张卡同时只允许一个 active run。`EnqueueTask` 用 `ON CONFLICT DO NOTHING`，撞上则消息照插但 mention 不入队（`queuedBehindActive`，`metadata.queued=true`）。 | `000004:46-48`；`message.go:151-172` |
| F4 | run 终态 = done/failed/canceled。`Run.Complete()` 幂等，进终态时 publish `events.RunCompleted{run_id,status,error}`，scope=task，ID=该卡。**仅 `status==done` 时**调 `promoteQueued()`。 | `backend/internal/service/run.go:64-111` |
| F5 | `promoteQueued()` 每次只推「下一条排队消息的下一个未派 mention」（`NextQueuedMessage` LIMIT 1）。failed/canceled **不 promote**。 | `run.go:113-198`；`messages.sql:39-45` |
| F6 | `run.completed` WS 事件已存在，前端 `onRunCompleted` 已处理（仅 invalidate task/runs 缓存触发 refetch）。 | `frontend/lib/ws/handlers.ts:42-46,185-197` |
| F7 | 前端已有 @-mention 发消息能力：`useSendMessage` → `sendMessage(taskId,{text,mentions})` → `POST /api/v1/tasks/{id}/messages`。 | `frontend/hooks/useSendMessage.ts`；`lib/api/messages.ts:22-30` |
| F8 | `ResultBanner.tsx` 现为 `return null`（占位），测试断言「渲染 nothing」。挂在 `MessageItem` 的 `case "result"` 分支。 | `frontend/components/chat/parts/ResultBanner.tsx`；`MessageItem.tsx:60-62` |
| F9 | mention 校验要求被 @ 的 agent 必须在 `ListAvailableAgents(workspace)` 里；找不到的 mention **静默 `continue` 丢弃**。删 agent 走 Archive（软删 `archived=true`，handle 改写成 `_archived_||id`）。 | `message.go:81-117,118-120`；`backend/pkg/db/queries/agents.sql:9-24` |
| F10 | agent 表/`AgentRefView` **无 role/is_manager/coordinator 字段**。系统层无法区分「这个 agent 是 Jeff」；无「manager 卡」概念。 | `migrations/000003`；`frontend/lib/api/types.ts:459-461` |
| F11 | 一个 Claude CLI run 的消息流终点几乎永远是 `result` envelope（`{type:'result',payload:{duration_ms,result}}`），不是 `assistant_text`。failed/canceled（进程被 kill）时**往往没有 result 消息**。 | `frontend/lib/parse-message.ts:1-16`；`backend/internal/daemon/backend/claude/stream.go`；`run.go:77-86` |
| F12 | Jeff §1 用 `jq '.author_id'` 判 last_author，但 wire 上**根本没有 `author_id`**（实为 `author_user_id`/`author_agent_id`），CLI `messageView.AuthorID` 永远空串——**该判别已经是坏的**。 | `examples/agents/jeff/CLAUDE.md §1:47-48`；`backend/internal/wire/message_view.go:15-26`；`backend/cmd/brainrot/cmd/message.go:16-26` |
| F13 | 设计隐含相信的「daemon task budget」回环安全网（spec `2026-05-26` §480 白纸黑字）**在代码里根本没实现**——`Capacity` 只是并发认领上限，全 backend 无 budget/loop-depth/rate 业务实现。 | `backend/internal/daemon/poll.go:21-33`；spec `2026-05-26-brainrot-cli-and-plugin-system-design.md:480` |

---

## 4. 原始设计意图（Approach A）

「回调 Jeff」= 子卡往 Jeff 的 main 卡 append 一条带 `mentions:[jeffId]` 的消息，正文 = 子卡 agent 最后那段话 + run 状态 + 跳回子卡深链。这条 @ 走现有派活路径（F2）唤醒 Jeff 跑新 run。

- **手动按钮**：子卡 run 进终态 → `ResultBanner` 弹两个按钮。「回调 Jeff」点了就 `useSendMessage(main卡id, {text:摘要+深链, mentions:[jeffId]})`。
- **自动回调**：每卡一个开关，run done 时自动走上面逻辑。
- **寻址**：子卡 metadata 里存 main 卡 id + Jeff agent-id → 直接用；没有 → 弹 Jeff 卡选择器让人手选。
- **配套 prompt**：Jeff CLAUDE.md 加「跨卡回调入站处理」；子卡 agent CLAUDE.md 加「自动回调往 main 卡写、是最后一步」。

**卖点**：零后端改动，纯 prompt + 前端按钮，今天能上。

---

## 5. ⚠️ 审查结论：「零后端改动」前提不成立

经 6 路 agent 对抗式审查（寻址/并发队列/回环计费/数据保真/Jeff合同契合/前端UX），**28 条确认问题、7 条噪音驳回**。核心结论：

> **Approach A 的「零后端改动」与「能可靠跑通」互斥。** 寻址、开关持久化、可靠触发、回环防护四件核心事**全部撞同一堵墙**——`task_card` 无 metadata 列、无 parent_task_id（F1）。没有任何一件能靠 prompt 约定承载。

### 5.1 Blocker（9 条，不动后端跑不通）

| # | 问题 | 修法 |
|---|---|---|
| **B1** | **子卡 metadata 无处可存**。设计反复说「写进子卡 metadata」——该列在 schema 不存在（F1），只剩 summary（人类展示字段）。 | 二选一：(a) 加 `task_card.metadata jsonb` migration，穿透 sqlc/service/handler/API.md/前端类型；(b) 放弃卡级结构化寻址。**别再写「存进 metadata」**。 |
| **B2** | **选择器列不出「哪张是 Jeff/manager 卡」**。agent 无 `is_manager`（F10），卡无 manager 概念，缺端点缺判定依据。 | 寻址源从「系统发现」改成「人/spawn 时提供」：派生子卡那一刻把 return address 写进结构化字段。**别建「按 agent 列卡 + 跨 project 列卡」去喂 picker**。 |
| **B3** | **failed/canceled 弹不出 banner**。banner 靠「存在 result 消息」渲染，但进程崩溃/cancel 往往无 result 消息（F11）→「所有卡都弹」对 failed/canceled 食言。 | banner 改由 `run.completed` 的 `{runId,status}` 驱动（F6），挂到消息流容器层渲染一次，不靠 result 消息。 |
| **B4** | **自动回调开关无处存、且前端 effect 触发**。PATCH 只收 title/summary/status；run 是 daemon 后台跑的，没人开着浏览器自动回调就静默不发生；两人开同卡则各发一次 → Jeff 被 @ 两次。 | 可靠自动回调必须 **server/daemon 侧触发**（`Run.Complete` 里 append），需 metadata 列存开关。坚持零后端就**删掉自动开关、只发手动按钮**。 |
| **B5** | **回调以 role=user 入站，Jeff §1 必然误判**。按钮走 AppendUser，role 硬编码 `'user'`（F2）；Jeff §1 对 last_role==user 只有「澄清/批计划」两分支，认不出回调 → 把子 agent 的话当新需求反问澄清。 | 正文第一行放 content-based sentinel；改写 §1 让 sentinel 检测排在所有 last_role 分支之前。role/author 这条路堵死。 |
| **B6** | **status 进自然语言正文，Jeff 分不清 failed vs canceled**。跨卡后 run 不在 main 卡，Jeff `run list` 查不到，只能读正文；§5.2 三路分流失效。 | 正文第一行用可解析 header `BRAINROT_CALLBACK v=1 status=... run_id=... card=...`，三处对齐生成；缺失/无法识别 → UNKNOWN → 问用户。 |
| **B7** | **「最后一条 agent 消息」几乎永远是 result envelope**（F11），不是真正那段话，取错拿到摘要行/工具 IO/空串。 | 取 `messages.filter(m=>m.task_run_id===runId && m.parsed.type==="assistant_text").at(-1)?.parsed.payload.text`；无则 `result.payload.result` 作 fallback；failed/canceled 不取「段话」。 |
| **B8** | **回环安全网在代码里不存在**（F13）。设计依赖的「daemon task budget」是虚构的。纪律一破防，第二跳后无任何结构阻止账单循环，只能人肉 cancel。**计费安全单点失效。** | 加 callback-depth 计数器（`metadata.callback_depth` 逐跳 +1，超过小常数如 3 拒绝 `EnqueueTask` 并贴系统消息）。floor 落地前自动回调必须 DISABLED。顺手修 spec §371/473/480 的假设。 |
| **B9** | **自动回调 + Jeff 同卡再派活 = 自激循环**。runA done→自动 @Jeff→Jeff 又派 runB→done→又回调→… 每跳真金白银，无结构上限（B8）。 | 默认 OFF + 先只发手动按钮（人点按钮即 depth limiter）；若上自动，`callback_sent` 按 triggering **run_id**（非 card）幂等；叠加 B8 depth ceiling；Jeff 合同加「回调触发的 run 默认聚合汇报、不未经批准回派子卡」。 |

### 5.2 High（9 条，改 prompt/前端就能解）

- **H1** 硬存的 jeff agent-id 不稳定：Jeff 被 Archive 后 mention 校验静默 `continue` 丢弃（F9），handle 被污染，重建拿新 UUID，回调无声坏掉。→ 寻址锚在 `(workspace_id, jeff_handle)`，回调时 re-resolve 活的 jeffId；fallback 触发条件改成「resolution 无活 agent」。
- **H2** `promoteQueued` 一次推一条（F5）→ N 个同时回调串行成 N 个 Jeff run，不是一次聚合。设计承诺的「聚合后汇报」被 one-active-run + one-promote-per-done 从结构上推翻。→ 文档明写跨卡回调 SERIALIZE；聚合靠 Jeff prompt 读卡内累积历史 + 记录派出的子卡集合，全终态才发一次汇报。
- **H3** queued 回调只在 Jeff 卡聊天里以小 badge 出现：Jeff（agent）看不见、子卡无回执、人不在 Jeff 卡上则零通知。queued 与「静默失败」从每个视角不可区分。→ 子卡写「已送达但排队」系统行 + scoped queued WS 事件 + badge/toast。
- **H4** 用户在子卡手动 @ agent + 自动回调 = 「人点火→agent done→自动回调 Jeff→Jeff 再派」连锁，纪律管不到人。→ 结构性收窄：只在 trigger message 的 `author_agent_id==Jeff` 时自动回调；human 手动 @（`author_user_id`）不触发；开了开关的卡给持久可见标签做知情同意。
- **H5** banner 必须用 `task_run_id` 过滤（设计漏了），否则把别的 run 的话当本 run 结论。→ 把 `run_id == task_run_id` 写成显式不变量。
- **H6** 三态各递什么没区分：canceled 进程被 kill、`.error` 常空、产出半截（CLAUDE.md §5.2），把半成品当结论正是 §5.2 警告的反面。→ 按 status 分支正文——done 取 assistant_text；failed 取 `run.completed.payload.error` 当头；canceled 只给 status + 「人工中断，仅供参考」固定注脚。
- **H7** Jeff §1 `jq '.author_id'` 判别**本来就是坏的**（F12）。→ 设计明写「回调识别不用 author 维度」；独立修 CLI `messageView` 字段名为 `author_user_id`/`author_agent_id`，Jeff §1/§5.3 改读 `author_agent_id`，记进 `frontend/docs/BACKEND_GAPS.md`。
- **H8** 子卡「最后一步 @ Jeff」与 Jeff 派活模板写死的「不要 @ 我，我会轮询」（§4.2/§4.3）直接矛盾，且「我会轮询」跨卡后已是假承诺。→ 加「Jeff 派活侧合同同步」：跨卡派活正文删掉「我会轮询」、改成「终态按回调格式 @ 一次」；patch §5.4 让跨卡回调 @ 不再静默退出而进聚合路径。
- **H9** summary 当寻址载体对人手建卡几乎从不生效 → 永远命中「弹选择器」兜底，而兜底又因 B2 不可行。→ Jeff 派生卡走结构化字段，人手建卡把「选 Jeff 卡」当主路径（记住每 project 上次选的卡、默认选中），别再宣传「自动寻址」。

### 5.3 Medium / Low（6 条）

- **M1** summary 当寻址载体：人类可编辑展示字段，PATCH 一改就丢，污染 sidebar。→ 给寻址自己的列，或让人当寻址源；别搞「summary 里藏 fenced marker」半吊子。
- **M2** 失败重试/双击导致「最后一步 @ Jeff」执行多次，违反「只 @ 一次」。手动按钮无幂等。→ emit-site 按 (sub-card, run) 单飞 + 乐观禁用按钮并 WS 广播状态。
- **M3** 回调 @ 撞 main 卡一卡一 active run（F3）→ queued（mention 不入队），Jeff 不被唤醒去聚合。→ 文档加「并发回调语义」段，接受 FIFO 串行 + Jeff 聚合 prompt 幂等增量 + 点名 failed 分支吞回调风险。
- **M4** base64 **不是问题**（服务端已解码），但前端写回调必须用 `parsed.payload.text`，不能 JSON.stringify 整个 `msg.content`（否则 Jeff 收到一坨嵌套 JSON）。→ 实现注记写死；从风险清单删「base64-decode content」。
- **M5** 单段 assistant_text 自带跨卡死链：done 产出常引用「见上一条/见截图/分支名」，Jeff 被禁读外卡、深链只是 URL，聚合无法落地。→ prompt 强制「最后这条必须自包含、写全分支名/结论、不许卡内相对引用」+（可选）附 artifacts pointer 块。
- **L1** `ResultBanner` 现为 `return null` + 测试断言「渲染 nothing」（F8）。→ 提升渲染层级到消息流容器 + 由 `run.completed` 驱动 + 重写测试覆盖三终态与两寻址路径。

### 5.4 被驳回的噪音（7 条，对抗核验判为非真问题）

最典型一条：「最后那段话是 base64 编码、塞进回调 Jeff 会读到乱码」——实测服务端在 REST/WS 出口都已把 `Message.content` 解码成对象（`API.md` 消息内容小节），前端拿到干净对象，不存在 base64 乱码风险（真正风险是 M4：别 stringify 原始 content）。其余驳回项不在此展开。

---

## 5.5 关键对比：回调带给 Jeff 的上下文，@ 路径 vs 服务端事件路径

A+ 与 B 的功能等价（都能唤醒 Jeff 聚合），真正的分野在**两件事**：(1) 怎么唤醒 Jeff，(2) **回调把什么上下文递给 Jeff、这上下文从哪来**。§5 的大半 high/medium 问题（B5/B6/B7/H6/M5）本质都源自 A+ 的上下文是「拼出来的文本」。

### 5.5.1 「@ = 启动按钮」——循环的根因

铁律（F2 确认）：**唤醒 agent 跑 run 的唯一手段就是 `@mention` 它**——一条消息 @ 了某 agent，服务端就 `EnqueueTask()` 给它起一个新 run。所以 **@ 不是「提名字」，@ 是「按一次启动按钮，花一次钱」**。

互相 @ 的循环就是这么转起来的：

```
① worker 回调 → 往 Jeff 卡发消息 @jeff      （@ = 启动按钮）
② 服务端给 jeff 起新 run → jeff 醒（💰）
③ jeff 聚合完客套一句 "@worker 辛苦了"      （这个 @ 又是启动按钮！）
④ 服务端给 worker 起新 run → worker 醒（💰）
⑤ worker "jeff @我了得回应" → 又 @jeff
⑥ 回到 ②……♾️ 每圈两个真实 run 在烧 token
```

系统**分不清**这个 @ 是「真要派活」还是「客套一句」——对代码来说 `@worker` 永远等于「给 worker 起 run」。这就是 Jeff CLAUDE.md §4.3 红线的由来。

- **A+ 挡不住**：A+ 的回调**本身就是一次 @**，主动用了这个按钮。系统无法区分「合法回调的 @」和「会引发循环的客套 @」。只能靠两道软防线：prompt 纪律（agent 自觉别 @）+ callback-depth 计数器（破防后的最后一道闸）。治标不治本。
- **B 结构上不会循环**：B 的回调换成「服务端发的 `task.callback` 事件」——由**子卡完成**（单向、一次性）触发，不经过 `@mention → EnqueueTask` 那条会反复起 run 的路径。Jeff 就算想回 @ worker，worker 那边**没有一个「完成事件」在等他**，环根本接不上。这条「回调边」是单向的服务端事件，不是双向可触发的 @，环在结构上就闭合不了。

### 5.5.2 上下文来源：拼出来的文本 vs 查出来的数据

| 上下文项 | **A+（@ 路径）** | **B（服务端事件）** |
|---|---|---|
| 来源本质 | 前端/agent **拼进消息正文的字符串**，Jeff 读正文 | 服务端**从数据库查出的结构化 payload**，Jeff 读字段 |
| run 状态 | 手动写进正文第一行；写成自然语言则 Jeff 分不清 failed/canceled（B6） | 枚举 `status` 字段，按字段分流，永远分得清 |
| 失败原因 | 在 `run.completed.payload.error`，A+ 原设计**没读**这个字段（H6） | 服务端从 `run.error` 列直接取，放进 `error` 字段，不会丢 |
| worker 最后那段话 | 前端从缓存**捞**最后一条 `assistant_text`；极易捞成 result envelope/半截句（B7/H6） | payload 给 `last_message_id`（或服务端直接带解码后文本），服务端取数不会捞错 |
| 父子关系 | 无；靠 `task_card.metadata` 约定带 main 卡 id（撞 F1，列不存在） | `origin_task_id` 外键，**可查询的数据库事实** |
| 产出/artifact | 不在那段话里就永远看不到（M5 死链） | 服务端能按 run 维度一并查出塞进 payload |
| 「这是回调」 | 靠正文 sentinel，Jeff 得 grep 才知道，认错就当新需求（B5） | `type:"task.callback"` 事件类型本身，结构上就知道 |

```
A+：worker/前端 ──拼一段文本──> [消息正文] ──Jeff 读正文──> Jeff
                              ↑ 上下文 = 拼消息者塞了啥（字符串，易捞错/漏/死链）

B：子卡完成 ──服务端查数据库──> [结构化 payload] ──Jeff 读字段──> Jeff
                              ↑ 上下文 = 数据库事实（带类型字段，权威/可再查/带父子关系）
```

**一句话**：A+ 的上下文是「拼出来的话，质量看人品」；B 的上下文是「查出来的数据，质量看 schema」。你的需求（递「worker 最后那段话 + run 状态」、Jeff 不读整张外卡）在 A+ 里这两样都得前端手动捞手动拼，衍生 B5/B6/B7/H6/M5 一串坑逐个打补丁；在 B 里服务端直接给字段，且「不读整张外卡」自然成立（要的全在 payload，真想深挖还有 `origin_task_id` 可查）。**§5 里大半 high/medium 问题在 B 里根本不存在**——它们都是 A+「靠拼正文传上下文」独有的病。

---

## 6. 曾考虑的务实路径 A+（存档，未采纳）

> 此节保留作决策记录。审查后曾提出「在 A 上补一刀后端」的折中方案 A+，但用户最终选了 B（§5.5 的上下文对比是决定性理由）。A+ 仍要动后端（加 `task_card.metadata` + server 侧触发 + depth 计数器），而它换来的回调上下文仍是「拼出来的文本」，B5/B6/B7/H6/M5 一串坑要逐个打补丁——既然都要动后端，不如一次把结构做对。故弃 A+ 取 B。A+ 原文：
>
> 一刀补后端：① `task_card.metadata jsonb` 列承载寻址 + 开关；② `Run.Complete` 里 server 侧 append 回调；③ callback-depth 计数器防环；④ 自动回调默认关、先发手动按钮。剩下 banner 改 run 状态驱动、正文加 sentinel header、取 assistant_text、Jeff prompt 整改。

---

## 7. 定稿方案：Approach B（一等公民回调语义）

**核心思想**：不复用 `@mention` 唤醒 Jeff，而是给系统加一条**真正的「子卡 → 父卡」回调语义**。子卡完成时，**服务端自己**发一个专用回调事件唤醒 Jeff，并把结构化上下文一并递过去。父子关系是数据库事实、防环由服务端结构保证、上下文是查出来的数据而非拼出来的文本。

> ⚠️ 本节是**方案骨架**，精确的列名/事件名/DTO 字段/迁移号留给 writing-plans 阶段定稿。下面给出形状与边界，不是最终签名。

### 7.1 数据模型：main 卡是 project 级一等实体（用户 2026-05-31 拍板）

**关键产品决策**：**每个 project 自动创建、恒有且仅有一张 main 卡，里面自动装一个内置 Jeff。** 这把寻址从「子卡怎么找到 main 卡」坍缩成「查这个 project 的 main 卡」——一个确定的事实，不需要在每张子卡上存任何 origin 字段。

落地形态：

**(a) 标记 main 卡（project 级唯一）。** 给 `task_card` 加：

- `kind text NOT NULL DEFAULT 'normal'` — `'main'` = 这是 project 的 main 卡（住 Jeff），`'normal'` = 普通子卡。
- partial unique index 保证**每 project 至多一张 main 卡**：`CREATE UNIQUE INDEX ... ON task_card(project_id) WHERE kind='main'`。
- main 卡**不可删**（删 project 才连带删）。

> 决策点（留给 plans）：`kind` 文本枚举 vs 一个 `is_main bool`。用 `kind` 更可扩展（以后可能有别的特殊卡），但 `is_main` + partial unique 更直白。倾向 `kind`。

**(b) main 卡关联的 Jeff。** main 卡需要知道「我这张卡的 manager agent 是谁」。两种存法：

- 复用「卡↔agent」既有关联（`agent_task_queue` 跑过的 agent）——但那是「跑过」不是「归属」，不可靠。
- 加 `task_card.manager_agent_id uuid NULL`（仅 main 卡非空）——明确记这张 main 卡的 Jeff 是谁。**倾向这个**。

**(c) 自动回调开关。** `auto_callback bool NOT NULL DEFAULT false`（B4 开关持久化在此，不在 localStorage）。

**(d) 子卡不存 origin（用户拍板）。** 子卡与 main 卡**始终同 project**，回调时查「本 project 的 main 卡」即可，子卡上**不存** `origin_task_id`/`origin_agent_id`。这比原设计更简——代价是隐含约束「回调只在 project 内、不跨 project」（当前需求够用；真要跨 project 再加 origin 字段，不影响现在）。

一个 migration（`task_card` 加 `kind` + `manager_agent_id` + `auto_callback` + partial unique index）+ sqlc 重生成。同时彻底解决：

- **B1**（无处存寻址）→ 寻址是 project→main 卡的查询，不用存。
- **B2 / H9 / M1**（manager 卡无标记、summary 当载体易腐烂、选择器列不出）→ `kind='main'` 就是标记，`manager_agent_id` 就是 Jeff，**整个「选择器/兜底」需求消失**：子卡回调目标是 project 级确定事实。

### 7.1.1 自动创建：建 project 时连 main 卡 + 内置 Jeff 一起建

`Project.Create()`（service 层）在创建 project 的**同一事务**里：

1. 建一张 `kind='main'` 的 task_card（标题如「{project名} · 总管」）。
2. 自动装一个**内置 Jeff agent**（从内置 Jeff 模板：`examples/agents/jeff/CLAUDE.md` 那套人设 + 指令），写 `task_card.manager_agent_id` 指向它。
3. 整个过程对用户透明——开箱 project 就有一张能用的 Jeff main 卡。

**已定（用户 2026-05-31）**：

- **内置 Jeff 每 project 独立**（方案 ①）：每个 project 新建时建一个独立的 Jeff agent 行，互不串扰、可各自定制。agent 量随 project 数增长是可接受代价。
- **存量 project 不回填**：migration 前已建的 project **不**补 main 卡——只有 migration 之后新建的 project 才自动有 main 卡 + Jeff。即此特性对新 project 生效，老 project 维持现状（没有 main 卡 → 子卡完成时查不到 main 卡 → 不回调，行为同今天）。

> 仍留给 plans：内置 Jeff 模板怎么打包进后端（嵌入式资源 `embed.FS` / migration seed / 内部 plugin）。倾向 `embed.FS` 把 `examples/agents/jeff/CLAUDE.md` 那套嵌进二进制，`Project.Create` 时读出来落成 agent 行。

### 7.2 唤醒机制：服务端回调事件，不是 @

- run 进终态时，`Run.Complete()`（`run.go:64-111`，已 publish `RunCompleted`）**额外**检查：这张卡 `kind='normal'`（是子卡）吗？
  - 是 + 满足触发条件（见 7.4） → 服务端**查这张卡所在 project 的 main 卡**（`kind='main'`，project 级唯一），在那张 main 卡 append 一条系统消息（带结构化 callback payload），并唤醒 main 卡的 `manager_agent_id`（Jeff）跑 run。
  - main 卡自己的 run 完成**不触发**回调（`kind='main'` 跳过），杜绝 Jeff 回调自己的自循环（解 §5 里「main 卡也弹回调 Jeff」那条 UX blocker）。
- **关键**：唤醒走一条**服务端内部路径**，不是「往父卡发一条 `@jeff` 的用户消息」。因此：
  - 回调消息 role **不是** `user`（避开 B5 误判）——用一个新的消息 kind / 系统作者，Jeff 结构上认得出。
  - 不经过 `AppendUser` 的 `@mention → EnqueueTask` 那条会反复起 run 的路径，**结构上防环**（§5.5.1）。

> 决策点（留给 plans）：① 唤醒 Jeff 跑 run 复用现有 `EnqueueTask`（但 trigger 不是 user mention 而是 callback 系统消息）还是新增一条 enqueue 路径；② 新增独立 WS 事件 `task.callback` 给前端，还是复用 `RunCompleted` + 父卡消息流。倾向：服务端 append 一条结构化系统消息到父卡 + 复用现有 enqueue 起 Jeff run；前端加 `task.callback` 事件用于 UI 提示。

### 7.3 回调 payload：结构化字段（§5.5.2 的 B 列落地）

服务端构造回调时，从数据库**查**出这些字段塞进 payload（不靠前端拼）：

- `child_task_id` / `run_id` / `status`（枚举 done/failed/canceled）
- `error`（failed 时从 `run.error` 取；canceled/done 为空）
- `last_message_ref`（子卡该 run 的最后一条 `assistant_text` 的 id；done 取它，failed/canceled 不强求——见 H6 三态分支）
- `child_task_title` + 深链
- （可选）该 run 的 artifacts 指针列表（按 `task_run_id` 查，解 M5 死链）

Jeff 按字段读，不会捞成 result envelope（B7 不存在）、分得清三态（B6 不存在）、拿得到失败原因（H6 不存在）。

### 7.4 触发：手动 + 自动，都走同一条服务端回调

- **手动按钮**（默认）：前端「满意了回调 Jeff」按钮 → 调一个**回调 API**（如 `POST /tasks/{childId}/callback`），服务端走 7.2 的回调逻辑。按钮 banner 由 `run.completed` 的 `{runId,status}` 驱动渲染（解 B3：不依赖 result 消息），三终态都能弹。
- **自动回调**：卡的 `auto_callback=true` 时，`Run.Complete()` 在 server 侧直接触发回调——**不靠浏览器 effect**（解 B4：没开浏览器也回调、不会两个 tab 各发一次）。
- **exactly-once**：回调 emit 按 `run_id` 幂等（记 `callback_sent`），手动按钮和自动开关是同一效果的两个触发口，不会重复（解 M2）。
- **防环兜底**（即便 B 结构上已防环，仍加一层）：回调 payload 带 `callback_depth`，逐跳 +1，超过小常数（如 3）服务端拒绝再触发并贴系统提示（B8/B9 的纵深防御）。

### 7.5 Jeff 合同改动（prompt）

- §1 分流：最前面加一条——若最新消息是 callback 系统消息（结构上可辨，不靠正文 grep）→ 进新的「跨卡回调聚合」分支，**不落到 §2 澄清**（解 B5）。
- 新增「跨卡回调入站处理」：从 payload 读 status/最后那段话/深链聚合；按 status 三态分别处理（done 汇报、failed 贴 error 问用户、canceled 确认意图——对齐 §5.2）；**绝不 @ 回子卡**（结构上回调也不是 @，纵深守 §4.3）。
- §5 轮询：跨卡场景不再 `poll_children`（Jeff 卡里没有外卡 run）；改由回调事件驱动。多子卡 fan-in 靠 Jeff 派生时记录子卡集合 + 每次回调增量聚合（解 H2/M3 串行语义）。
- 派活侧：跨卡派活正文删掉「不要 @ 我，我会轮询」（跨卡后是假承诺，H8）；§5.4「子 agent @ 我默认沉默退出」加例外：callback 不沉默退出而进聚合。

### 7.6 前端改动

- `ResultBanner` 从 `MessageItem` 的 `case "result"` 提升到消息流容器层，由 `run.completed` 的 `{runId,status}` 驱动，三终态都渲染两个按钮（解 B3/L1）。
- 「回调 Jeff」按钮调回调 API（7.4），不再自己拼 `@jeff` 消息。
- 寻址不再有 picker、不靠解析 summary：回调目标 = 本 project 的 main 卡，project 级确定（§7.1）。前端发起回调时只需带 `child_task_id`，服务端自己查 main 卡。**B2/H9 那套「选择器/兜底」整块删掉。**
- banner 只在 `kind='normal'` 的子卡上弹「回调 Jeff」；main 卡（`kind='main'`）上不弹（前端按 `task.kind` 判，结构化字段，不再像 §5 那样无数据源可判）——解「main 卡弹回调自己」。
- `auto_callback` 开关 UI：写 `PATCH /tasks/{id}`（需后端 PATCH 支持新字段），持久化在 DB（解 B4）。

### 7.7 B 相对 A+ 直接消除的审查项

结构化路径让以下 A+ 独有的坑**根本不存在**：B5（role=user 误判）、B6（状态分不清）、B7（捞成 result envelope）、H6（三态混递）、M5（死链，payload 带 artifact 指针）、M4（不再拼正文）、H7 的回调依赖（回调不靠 author 维度，author bug 独立修见 #37）。

「main 卡是 project 级一等实体」（§7.1）又额外消除了一整类寻址/UX 问题：**B1**（无处存寻址 → 不用存，按 project 查）、**B2**（manager 卡无标记 → `kind='main'` + `manager_agent_id` 就是标记）、**H9 / M1**（summary 当载体易腐烂 → 不用 summary）、以及「main 卡弹回调自己」（按 `kind` 抑制）。**整个「选择器 + 兜底」需求被删掉。**

仍需主动处理的：main 卡 schema + 自动建卡（7.1 / 7.1.1）、服务端回调路径（7.2）、Jeff prompt（7.5）、前端接线（7.6）、fan-in 聚合（H2/M3）、exactly-once + depth（7.4）、内置 Jeff 模板打包 + 存量 project 回填（7.1.1 决策点）。

---

## 8. 已决 & 下一步

- ✅ **方案：Approach B**（用户 2026-05-31 拍板，§5.5 上下文对比为决定性理由）。
- ✅ **main 卡 = project 级一等实体**（用户 2026-05-31 拍板）：每 project 恒一张 main 卡，建 project 时自动建 + 自动装内置 Jeff；子卡不存 origin，回调按 project 查 main 卡。
- ✅ **内置 Jeff 每 project 独立**（用户 2026-05-31）：每 project 一个独立 Jeff agent 行。
- ✅ **存量 project 不回填**（用户 2026-05-31）：仅 migration 后新建的 project 有 main 卡；老 project 维持现状、不回调。
- ⏭️ **下一步**：进 `writing-plans` skill，把 §7 骨架展开成带依赖顺序的实现计划——按 CLAUDE.md 跨切顺序：`API.md` → 后端（migration → sqlc → `Project.Create` 自动建 main 卡 + 装 Jeff → 回调 service → handler → 协议/事件 → 测试）→ 前端（类型加 `kind`/`manager_agent_id`/`auto_callback` → query key → WS handler → UI）→ Jeff/子卡 CLAUDE.md。
- 📌 **遗留待 plans 定稿的决策点**：
  1. §7.1 `kind` 文本枚举 vs `is_main bool`；main 卡的 Jeff 存 `manager_agent_id` 列（倾向）。
  2. §7.1.1 内置 Jeff 模板怎么打包进后端（倾向 `embed.FS` 嵌 `examples/agents/jeff/CLAUDE.md`）。【每 project 独立 Jeff、存量不回填 已定】
  3. §7.2 唤醒 Jeff 复用现有 `EnqueueTask` vs 新路径；是否加独立 `task.callback` WS 事件。
  4. 首版自动回调是否纳入（B 结构防环 + main 卡跳过自触发后，自动回调不再像 A+ 那样危险，可纳入，仍建议 depth 兜底）。
- 🔧 **独立既有 bug（不属本特性）**：Jeff §1 `author_id` 字段名 wire 不一致，已记入 `frontend/docs/BACKEND_GAPS.md` #37，单独修。

---

## 9. 实现状态（2026-06-01 完成）

实现分支 `feat/jeff-cross-card-callback`（backend git worktree），按计划 `docs/superpowers/plans/2026-05-31-jeff-cross-card-callback.md` 的 15 个任务 TDD 落地。前端在 `frontend2/`（非 git，落盘）。

**已完成**：migration 000018（kind/manager_agent_id/auto_callback + partial unique index）→ sqlc → `Project.Create` 事务化自动建 main 卡 + 内置 Jeff（`internal/assets` embed）→ `Run.Complete` 回调钩子（role='system' BRAINROT_CALLBACK 消息，非 @mention，结构防环）→ 手动 `POST /tasks/{id}/callback` + `auto_callback` PATCH → API.md → frontend2 类型/store/WS/CallbackBanner（system-line 渲染）+ Jeff CLAUDE.md §1.5/§5.4/§4.2。

**测试**：backend `go test -short ./...` 全绿、`-tags=integration` 仅两条**既有无关**失败（`TestPromoteQueued_CaseF` session-resume；`TestProjectMarketplaceHandler_FullLifecycle` testify body-drain bug，已在 base cf24419 验证同样失败）。frontend2 vitest 10/10、tsc 干净。

**终审一处 must-fix 已修**：回调 content 缺 `type` 字段会被前端当 user pill 渲染 → 已在 `frontend2/lib/parse-message.ts` 加 `callback:true` 检测，渲染成 system line（剥掉机读 header），含回归测试 `lib/parse-message.callback.test.ts`。

**已知 follow-up（终审确认为可接受的延后项，非 bug）**：
1. **唤醒 Jeff 的 run 未接线**：回调只 append 系统消息 + 发 `task.callback` 事件；真正 enqueue 一个 Jeff run 需要内置 Jeff 先绑定 runtime（现 `RuntimeID=nil`）。`callback_depth` 防环计数器因此暂时 unreachable（只有 InsertSystemMessage、无第二跳）——接线 Jeff-wake 时必须把入站 `depth=N` header 解析回来续传。
2. **exactly-once 未做**：auto + manual 或重复 POST 会产生两条回调消息。前端按钮 `isPending`+dismiss 挡住常见双击，但后端无 `callback_sent` 幂等标记。
3. **每 project 的内置 Jeff 进 @-mention 候选**：unbound（RuntimeID=nil），@ 了不会跑（promoteQueued 跳过 unbound）。建议把 `kind='main'` 的 manager agent 从 @-补全过滤掉。
4. **fork 出来的 project 无 main 卡/无 Jeff**：`ForkTemplate` 走 `qtx.CreateProject`（非 `Project.Create`），且 manifest 不带 `kind`/`manager_agent_id`——源 main 卡 fork 回来变普通 `kind='normal'` 空卡（无悬挂 FK）。marketplace 测试用「· 总管」标题后缀过滤，是合法 follow-up 标记，未掩盖真 bug。
5. **canceled 不触发自动回调**：用户取消走 `CancelActiveRunForCard`（不经 `Run.Complete`），daemon 只报 done/failed——`canceled` 分支是防御性的。行为合理。
6. **Jeff handle 用 UUID 前 8 hex**：同 workspace 内极低概率碰撞会让 `Project.Create` 事务失败回滚。考虑用更多 UUID 位或重试。

---

## 10. 第二阶段：接线唤醒 Jeff 的 run（解 §9 follow-up #1，用户 2026-06-01 批准）

§9 留的最大缺口：回调只 append 系统消息、不真正 enqueue Jeff run，所以 Jeff 不会醒。本阶段接线之。探查（Explore 报告 2026-06-01）确认的硬约束：**unbound（`RuntimeID=nil`）的 agent 永远不能跑**——`message.go:157` 用 `ErrAgentUnbound` 拒绝、`promoteQueued` 跳过、`EnqueueTask` 需要非空 `RuntimeID`；且系统里**压根没有**绑定机制（无 `UpdateAgentRuntime`/`BindAgent`）。所以「唤醒 Jeff」=先给 Jeff 一个 runtime（10.1）+ 回调时 enqueue（10.2）。

### 10.1 建 project 时绑创建者的 runtime（用户拍板）
`Project.Create`（`internal/service/project.go`）事务里，建 Jeff agent **之前**查 `GetActiveRuntimeForUser(wsID, caller)`：
- 查到 → `CreateAgent` 时 `RuntimeID: &rt.ID`（Jeff 绑创建者的 daemon）。
- 查不到（`pgx.ErrNoRows`）→ `RuntimeID: nil`（unbound 兜底，现状，**不报错**）。

**边界（写死在代码注释 + 此处）**：创建者建 project 那一刻若该 workspace 无活跃 runtime，Jeff 保持 unbound，回调退化为「只 append 系统消息、不唤醒」。这不是「100% 唤醒」，是「创建者有 runtime 时唤醒」。用户接受此边界，且明确**不要**后续补绑机制（不改 `Runtime.Register`、不加绑定 API）。

### 10.2 回调时 enqueue Jeff（`callback.go`）
在 `triggerCrossCardCallback` 与 `FireManualCallback` 的 `InsertSystemMessage` 成功**之后**新增：
1. `jeff, err := s.q.GetAgent(ctx, *main.ManagerAgentID)`（取 Jeff 完整行）。
2. `if err == nil && jeff.RuntimeID != nil`：`EnqueueTask`，参数镜像 `Message.AppendUser` 的 @mention 路径：
   - `WorkspaceID`=run/card 的 ws、`TaskCardID`=`main.ID`、`AgentID`=Jeff.ID、`RuntimeID`=`*jeff.RuntimeID`、`TriggerMessageID`=刚插入回调系统消息的 id、`AgentSnapshot`=`marshalAgentSnapshot(jeff)`、`SessionID`=`resumeSession(ctx, q, main.ID, jeff.ID)`。
3. `jeff.RuntimeID == nil` → 跳过 enqueue（系统消息已落，退化为现状）。

**并发（一卡一 active run）**：`EnqueueTask` 的 `ON CONFLICT DO NOTHING` —— Jeff 在 main 卡已有 active run 时，第二个回调的系统消息照落，但 enqueue 静默返回 ErrNoRows（吞掉，非错误）。Jeff 当前 run 跑完会在卡里看到累积的回调消息。**零额外逻辑**——不改 `promoteQueued` 去认 system 消息（用户拍板：改动大、易出 bug）。

### 10.3 错误处理
沿用现有回调「吞错」策略：`GetAgent`/`EnqueueTask` 失败一律 swallow，**绝不让唤醒失败拖垮 run 完成**。回调系统消息已落是底线。

### 10.4 防环（depth）
本阶段**不新增** depth 逻辑。接线后仍不产生 Jeff→子卡的第二跳：Jeff 按 §1.5 铁律绝不 @ 回子卡，main 卡 run 完成被 `card.Kind=="main"` 跳过。`callback_depth` 依旧不爬升，但保持现有防环不被破坏（trigger 消息正文 header 已带 depth，为将来 Jeff 真派活留种子）。

### 10.5 测试（TDD，集成）
1. `TestProjectCreate_BindsJeffToCreatorRuntime`：创建者有在线 runtime → 建 project 后 `jeff.RuntimeID == rt.ID`。
2. `TestProjectCreate_JeffUnboundWhenNoRuntime`：创建者无 runtime → `jeff.RuntimeID == nil`（兜底不报错）。
3. `TestCallback_EnqueuesJeffRunWhenBound`：绑定 Jeff + 子卡 done → main 卡出现一个 pending 的 Jeff run。
4. `TestCallback_NoEnqueueWhenJeffUnbound`：unbound Jeff + 子卡 done → 只有系统消息，无 Jeff run。
5. `TestCallback_SecondCallbackSkipsEnqueueButKeepsMessage`：Jeff 已有 active run → 第二回调系统消息照落、无第二个 run。

### 10.6 不做的事（YAGNI）
- 不加显式「绑定 Jeff」API、不加 `UpdateAgentRuntime`、不改 `Runtime.Register` 补绑。
- 不改 `promoteQueued` 认 system 回调消息。
- 不做 exactly-once 幂等（仍是 follow-up #2）。
- 不改前端（回调消息已渲染成 system line；Jeff 汇报走正常消息流）。

### 10.7 落地后状态更新

✅ **已实现并验证（2026-06-01，commit `d1db777`）**：Change A（`project.go` 绑创建者 runtime）+ Change B（`callback.go` / `task.go` 两处 enqueue Jeff）+ 5 个集成测试全绿（§10.5）。clean build 通过，`go test -short ./...` 绿，integration 仅既有无关 `TestPromoteQueued_CaseF` 失败。

- §9 follow-up #1 现状：**已接线**，受 §10.1 边界约束 —— 创建者建 project 那一刻在该 ws 有活跃 runtime 时，Jeff 绑上、回调真正唤醒它跑 run；否则 Jeff unbound、回调退化为「只 append 系统消息、不唤醒」（不报错）。
- §9 follow-up #3（unbound Jeff 进 @-mention 候选）**部分缓解**：绑定后的 Jeff @ 了能跑；但创建者无 runtime 时建的 project，其 Jeff 仍 unbound、仍会出现在 @-补全里且 @ 了不跑。仍建议把 `kind='main'` manager agent 从 @-补全过滤——**保留为 follow-up**。
- 仍未做（保留为 follow-up）：#2 exactly-once 幂等；唤醒后 Jeff 真去派活时的 `callback_depth` 续传（本阶段不产生第二跳，故未触及）。
