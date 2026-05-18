# 修复 promoteQueued 错误派工（BACKEND_GAPS #18）

> 日期：2026-05-18
> 范围：后端 `internal/service/run.go`、`internal/service/message.go`、`pkg/db/queries/messages.sql`
> 关联：`D:\brainrot_frontend\docs\BACKEND_GAPS.md` #18

## 问题

`internal/service/run.go:101 promoteQueued` 在上一个 run 完成后晋升 queued 消息时，直接使用 `run.AgentID` 派工，没有读取 queued 消息真实的 mention 目标。结果：用户发 `@editor xxx` 在排队期间被前一个 agent（如 writer）接管执行。`SessionID` 也直接复用了 `run.SessionID`，跨 agent 串号。

根因：`message.content` 当前只持久化 `{"text": ...}`，mention 列表在 `AppendUser` HTTP 请求处理完后即丢失，promote 阶段无信息可用，旧代码用 `run.AgentID` 兜底。

## 设计

### 数据形状

`message.content`（JSONB）扩展为：

```json
{
  "text": "加结尾",
  "mentions": ["<editor-uuid>", "<reviewer-uuid>"]
}
```

- `mentions` 是 `AppendUser` 校验通过的 agent uuid 列表（合法 uuid + 同工作区 agent），保持用户输入顺序
- 空列表时省略 `mentions` 字段，保持向后兼容
- 没有 `mentions` 字段的老消息走 fallback 路径（用 `run.AgentID`）

`message.metadata` 增加新字段 `promoted_agents`：

```json
{ "queued": true, "promoted_agents": ["<editor-uuid>"] }
```

- 记录这条消息**已经触发过 run** 的 agent uuid 列表
- 用于多 mention 单消息场景下，`promoteQueued` 跳过已派工的 agent

### 改动点

#### `internal/service/message.go` — `AppendUser`

把成功校验（uuid 合法 + agent 存在 + 同工作区）的 `agID` 收集到 `validatedMentions`，写入 content：

```go
contentJSON, _ := json.Marshal(map[string]any{
    "text":     text,
    "mentions": validatedMentions, // 空时省略
})
```

每次 `EnqueueTask` 成功后（无论这条消息最终是不是 queued），把对应 agent uuid append 进 `metadata.promoted_agents`，让"promote 状态机"语义统一：`promoted_agents` 表示这条消息已经成功触发的 run 集合。

> 注：`promoted_agents` 只对后续 `queued=true` 的消息有意义；active 那条不会再进 promote 流程，写不写都行。但统一写让代码路径单一。

#### `internal/service/run.go` — `promoteQueued`

```go
func (s *Run) promoteQueued(ctx context.Context, run dbgen.AgentTaskQueue) {
    msg, err := s.q.NextQueuedMessage(ctx, run.TaskCardID)
    if err != nil { return }

    var c struct{ Mentions []string `json:"mentions"` }
    _ = json.Unmarshal(msg.Content, &c)
    var m struct{ PromotedAgents []string `json:"promoted_agents"` }
    _ = json.Unmarshal(msg.Metadata, &m)

    promotedSet := map[string]bool{}
    for _, a := range m.PromotedAgents { promotedSet[a] = true }

    targets := c.Mentions
    if len(targets) == 0 {
        // fallback：老消息或解析失败 → 沿用上一个 run 的 agent
        // 此时也不查 promotedSet（老消息可能没写过 promoted_agents，
        // 即便写过，上一个 run 的 agent 是我们当前唯一能选的目标）
        targets = []string{run.AgentID.String()}
        promotedSet = map[string]bool{}
    }

    var pickedID uuid.UUID
    var pickedAgent dbgen.Agent
    found := false
    for _, raw := range targets {
        if promotedSet[raw] { continue }
        agID, err := uuid.Parse(raw); if err != nil { continue }
        ag, err := s.q.GetAgent(ctx, agID); if err != nil { continue }
        if ag.WorkspaceID != run.WorkspaceID { continue }
        pickedID, pickedAgent, found = agID, ag, true
        break
    }

    if !found {
        // 所有 mention 已派过或失效 → clear queued，避免永久滞留
        _ = s.q.ClearMessageQueued(ctx, msg.ID)
        return
    }

    snap, _ := json.Marshal(pickedAgent)
    triggerID := msg.ID
    _, err = s.q.EnqueueTask(ctx, dbgen.EnqueueTaskParams{
        WorkspaceID:      run.WorkspaceID,
        TaskCardID:       run.TaskCardID,
        AgentID:          pickedID,
        RuntimeID:        pickedAgent.RuntimeID,
        TriggerMessageID: &triggerID,
        AgentSnapshot:    snap,
        SessionID:        resumeSession(ctx, s.q, run.TaskCardID, pickedID),
    })
    if err != nil { return }

    _ = s.q.AppendPromotedAgent(ctx, dbgen.AppendPromotedAgentParams{
        ID:      msg.ID,
        AgentID: pickedID.String(),
    })

    // 判断是否全派完
    promotedSet[pickedID.String()] = true
    remaining := false
    for _, raw := range c.Mentions {
        if !promotedSet[raw] { remaining = true; break }
    }
    if !remaining {
        _ = s.q.ClearMessageQueued(ctx, msg.ID)
    }
}
```

关键决定：
- `RuntimeID` 取 `pickedAgent.RuntimeID`（目标 agent 的 runtime），不再用 `run.RuntimeID`
- `AgentSnapshot` 重新 marshal 目标 agent（不复用 `run.AgentSnapshot`）
- `SessionID` 用 `resumeSession(taskCardID, pickedID)` —— session 是 (card, agent) 维度
- 全失效路径会清 queued，避免 #18 提到的"永久滞留"

#### `pkg/db/queries/messages.sql` — 新查询

```sql
-- name: AppendPromotedAgent :exec
UPDATE message
   SET metadata = jsonb_set(
         metadata,
         '{promoted_agents}',
         COALESCE(metadata->'promoted_agents', '[]'::jsonb) || to_jsonb(sqlc.arg(agent_id)::text)
       )
 WHERE id = $1;
```

跑 `sqlc generate` 产出 `AppendPromotedAgent`、`AppendPromotedAgentParams`。

### 行为示例

**场景 1 — 跨消息**

```
t=0   @writer 写开头           → run-1 writer 跑，msg-1.metadata.promoted_agents=[writer]
t=10  @editor 加结尾           → 槽满，msg-2.queued=true，promoted_agents=[]
                                content.mentions=[editor]
t=30  run-1 done → promoteQueued
        mentions=[editor]，未派 → 派 editor
        promoted_agents=[editor]，无剩余 → clear queued
```

**场景 2 — 单消息多 mention**

```
t=0   @writer 写开头           → run-1 writer 跑
t=10  @editor @reviewer 来看   → 槽满，msg-2.queued=true
                                content.mentions=[editor, reviewer]
                                promoted_agents=[]
t=30  run-1 done → promoteQueued
        派 editor，promoted_agents=[editor]
        reviewer 仍未派 → 不 clear queued
t=60  run-2 (editor) done → promoteQueued
        NextQueuedMessage 拿到同一条 msg-2
        跳过 editor，派 reviewer，promoted_agents=[editor, reviewer]
        全派完 → clear queued
```

**场景 3 — agent 已被删**

```
@deleted_agent xxx  → msg.queued=true, mentions=[deleted-id]
上一个 run done → promoteQueued
  GetAgent(deleted-id) → err
  found=false → clear queued，无新 run
```

### 错误处理

- **幂等**：`AppendPromotedAgent` 后崩溃 → 下次 promote 进入同一条 msg，`promotedSet` 已包含上次 picked agent，跳过、找下一个或 clear queued
- **EnqueueTask ErrNoRows**：partial unique index 冲突（理论上不该发生，因为 `promoteQueued` 是在前 run 已 FinishRun 之后调）→ return，等下一轮 FinishRun
- **`GetAgent` 失败**：跳过该 mention，试下一个；全部失败则 clear queued
- **不写 system message**：dev 阶段简化，agent 失效极小概率

### 测试覆盖（`internal/service/run_promote_test.go`）

| Case | 场景 | 期望 |
|---|---|---|
| A | 同 agent 排队（msg-1 @writer，msg-2 @writer）| msg-2 派 writer |
| B | 异 agent 排队（msg-1 @writer，msg-2 @editor）| msg-2 派 **editor**（修复点）|
| C | 单消息多 mention（@editor @reviewer）| 先派 editor，promoted_agents=[editor]，queued 仍 true；下一轮派 reviewer，clear queued |
| D | mention 的 agent 已删 | clear queued，无新 run |
| E | content 无 mentions 字段（老数据 fallback）| 派给 `run.AgentID` |
| F | session resumption | 派 editor 时 SessionID 取 (card, editor) 的最近 done run，不是 writer 的 |

测试用真 postgres（沿用项目现有 `test/e2e` 风格 + sqlc generated），不 mock。

### 范围边界

不在本次：
- `failed` / `canceled` / approval timeout 时也触发 promote（另立子问题；cancel 路径当前分支已通过 `ClearQueuedMessagesForCard` 处理）
- 修改 `EnqueueTask` SQL 或 schema
- 改动前端契约（前端发的 mentions 数组语义不变）
- 写 system message 提示 agent 失效

## 验收

- BACKEND_GAPS #18 列出的 4 个测试 case（A/B/C/D）全部通过
- session F case 通过
- 全量回归 `go test ./...` 不退化
