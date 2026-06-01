# 修复 brainrot CLI messageView author_id 字段名不一致（BACKEND_GAPS #37）

> 日期：2026-06-01
> 范围：后端 `cmd/brainrot/cmd/message.go`；文档跟进 `internal/assets/agents/jeff/CLAUDE.md`（Jeff agent 资产，当前在 `jeff-cross-card-callback` worktree）
> 关联：`frontend/docs/BACKEND_GAPS.md` #37；同源记录见 `docs/superpowers/specs/2026-05-30-jeff-cross-card-callback-design.md` F12 / H7

## 问题

服务端把消息序列化成 `wire.MessageView`，作者字段是 **`author_user_id` + `author_agent_id`**（两者皆 `*uuid.UUID`，对任意一条消息恰好一个非空：human 发的填 `author_user_id`、agent 发的填 `author_agent_id`），**没有 `author_id`**。但 brainrot CLI 的 `messageView` 结构体把作者字段声明成 `AuthorID json:"author_id"` —— 这个 key 在服务端 JSON 里从来不出现，于是：

1. `brainrot message list ... --output json` 用 CLI 的结构体 tag 重新编码，`jq -r '.author_id'` 对**每一条消息**都返回 `""`（空串）。
2. `brainrot message list`（表格模式）的 AUTHOR 列恒为空。
3. Jeff agent §1 的「按作者分流」（判断最新消息是不是自己发的、倒读自己历史消息）整段静默失效——所有 `select(.author_id == ...)` 命中空集，所有 `last_author` 恒为 `""`。这就是 gap 标题里的「Jeff 分流恒空 bug」。

这是一个**纯消费端字段名错配**，不是服务端 bug。

### 根因（精确定位）

| 位置 | 现状 |
|---|---|
| `internal/wire/message_view.go:19-20` | `AuthorUserID *uuid.UUID json:"author_user_id"`、`AuthorAgentID *uuid.UUID json:"author_agent_id"`；**无 `author_id` 字段** |
| `internal/wire/message_view.go:33-34` | `ToMessageView` 直接把 `m.AuthorUserID` / `m.AuthorAgentID` 拷进 DTO |
| `internal/handler/jsonb.go:208-209` | `toMessageView` / `toMessageViews` 是 `wire.ToMessageView` / `wire.ToMessageViews` 的薄封装 |
| `internal/handler/message.go:33` | List 直接 `writeJSON(... toMessageViews(msgs))`；`message.go:60` Append 在 `"message"` key 下返回 `toMessageView(msg)` —— 两条 REST 路径都是 `author_user_id` / `author_agent_id` 形状 |
| `cmd/brainrot/cmd/message.go:19` | CLI `messageView` 声明 `AuthorID string json:"author_id"`（错配字段，永远解不出值） |
| `cmd/brainrot/cmd/message.go:78` | `printMessageTable` 打印 `r.AuthorID` 进 AUTHOR 列（同因恒空） |

`grep -E 'AuthorID|author_id' internal/wire` → **零匹配**，确认 wire 层从不发 `author_id`。

> 这一点 `2026-05-30-jeff-cross-card-callback-design.md` 的 F12（:54）与 H7（:100）已独立记录，并明确把「CLI 字段名修复」作为越界项 defer 到 BACKEND_GAPS #37——即本问题是**被知情地留下来的**，本 spec 收口它。

## 设计

### 决策点 1：消费端改名 vs 服务端合成 `author_id`

**采用方案 a（消费端改名），不动服务端。** 理由：

- 服务端的 `author_user_id` / `author_agent_id` 二选一形状是**有意设计**——前端 `lib/api`、wire DTO、WS 事件都依赖它区分「人 vs agent 作者」。若服务端再合成一个 `author_id`，等于把这个语义拍平，反而要求所有消费方重新约定「`author_id` 是 user 还是 agent」。
- 唯一受影响的消费者是 CLI 一处结构体（+ Jeff 文档的 jq 用法）。改面最小：5 行 CLI patch + 文档跟进，零迁移、零 wire 变更、零前端变更。

> 决策点（可由人覆盖）：若未来 CLI 想给脚本提供一个统一作者 key，可以在 **CLI 侧**用 `coalesce` 合成（见决策点 2），而不是在服务端合成。服务端保持二字段不变。

### 数据形状（不变）

服务端 wire 形状保持原样，本 spec 仅作为契约参照：

```json
// human 发的消息
{ "id": "...", "task_card_id": "...", "role": "user",
  "author_user_id": "8f3c...uuid", "author_agent_id": null, "content": {...}, ... }

// agent 发的消息
{ "id": "...", "task_card_id": "...", "role": "agent",
  "author_user_id": null, "author_agent_id": "a1b2...uuid", "content": {...}, ... }
```

**关键不变量：恰好一个非空。** 这决定了 CLI 改名后，脚本端取「作者」必须 coalesce 两个字段（见决策点 2）。

### 接口契约（不变）

| Method | Path | 响应作者字段 |
|---|---|---|
| GET | `/api/v1/tasks/{task_id}/messages` | 数组（或 `{messages, next_cursor}`），每条带 `author_user_id` / `author_agent_id` |
| POST | `/api/v1/tasks/{task_id}/messages` | `{ "message": {...author_user_id/author_agent_id...}, "runs": [...] }` |

无路由、无 status code、无请求体改动。

### 改动点

#### 1. `cmd/brainrot/cmd/message.go` — 结构体字段改名（核心 5 行）

把 `messageView` 的 `AuthorID` 单字段替换成两个对齐 wire 的字段：

```go
type messageView struct {
	ID            string          `json:"id"`
	TaskCardID    string          `json:"task_card_id"`
	AuthorUserID  *string         `json:"author_user_id"`
	AuthorAgentID *string         `json:"author_agent_id"`
	Role          string          `json:"role"`
	Content       json.RawMessage `json:"content"`
	Metadata      json.RawMessage `json:"metadata"`
	ParentID      *string         `json:"parent_id,omitempty"`
	Seq           *int            `json:"seq,omitempty"`
	CreatedAt     string          `json:"created_at"`
}
```

- 用 `*string`（指针）而非 `string`：wire 上两者其一是 JSON `null`，指针能区分「null」与「空串」，避免脚本误判。`--output json` 透传时 `null` 原样保留，jq 的 `// ` coalesce 才正确生效。

#### 2. `cmd/brainrot/cmd/message.go:75-80` — `printMessageTable` 取作者

表格模式需要一个「显示用作者」。新增一个本地 helper，按非空者取值并标注类型：

```go
func authorCell(r messageView) string {
	switch {
	case r.AuthorUserID != nil && *r.AuthorUserID != "":
		return "user:" + *r.AuthorUserID
	case r.AuthorAgentID != nil && *r.AuthorAgentID != "":
		return "agent:" + *r.AuthorAgentID
	default:
		return "-"
	}
}

func printMessageTable(w *tabwriter.Writer, rows []messageView) {
	fmt.Fprintln(w, "ID\tROLE\tAUTHOR\tCREATED")
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.ID, r.Role, authorCell(r), r.CreatedAt)
	}
}
```

- `user:` / `agent:` 前缀让人眼一看就知道作者类型，顺带让 AUTHOR 列从「恒空」变「有值」。
- 不改 `--output json` 路径（透传 RawMessage 不经过此 helper），所以 json 模式仍是服务端原始两字段，脚本可继续 jq。

> 注：`append` 命令的 `out.Message messageView`（message.go:137）会随结构体改名自动受益，无需单独改；它只打印 `out.Message.ID` / `.CreatedAt`，不碰作者字段。

#### 3. `internal/assets/agents/jeff/CLAUDE.md` — jq 用法跟进（文档，非编译产物）

> 当前主 checkout **没有** `examples/agents/` 也没有 `internal/assets/agents/jeff/CLAUDE.md`；唯一存在的 Jeff 文档在 `jeff-cross-card-callback` worktree 的 `internal/assets/agents/jeff/CLAUDE.md`。本 spec 给出**该文件**的精确改动；落地时应在 Jeff 资产真正合入主线的那个 PR 里一并改（见范围边界）。

> 决策点 2（line 号校准）：gap 文档写的是「§1 lines 48,55-56,62；§5.3 lines 300,305」，但实测 worktree 文件已漂移，真正用到 `jq ... author_id` 的是 **48、62、348、353** 四处。55-56 是分流判定表，读的是 shell 变量 `last_author` / `$AGENT_ID`（不是 jq tag），不需要改 tag——只要给它喂值的 line 48 改对，55-56 自然恢复。下表以实测 line 为准。

因为「作者」在 wire 上拆成了 user/agent 两字段，jq 取值要用 `//` coalesce，**对 agent 自指判断尤其要只比 `author_agent_id`**（一条 user 消息的 `author_agent_id` 是 null，不会误命中某 agent）：

| 实测 line | 当前 | 改为 | 说明 |
|---|---|---|---|
| 48 | `last_author=$(echo "$last" \| jq -r '.author_id')` | `last_author=$(echo "$last" \| jq -r '.author_agent_id // .author_user_id // empty')` | 给 §1.55-56 分流表喂的「最新消息作者」；coalesce 后 user 消息得 user-id、agent 消息得 agent-id |
| 55-56 | `last_author == $AGENT_ID` / `!=` | **不改** | 读 shell 变量；line 48 修好后即恢复。`$AGENT_ID` 是 agent uuid，只会等于 agent 消息的 `author_agent_id` |
| 62 | `select(.author_id == $me)` | `select(.author_agent_id == $me)` | 「我之前发过计划吗」——只读自己（agent）历史，必须比 `author_agent_id`，不能 coalesce（否则会把同 uuid 巧合的 user 也算进来，且语义本就是 agent 自指） |
| 348 | `select(.author_id == $ENV.AGENT_ID)` | `select(.author_agent_id == $ENV.AGENT_ID)` | §5.3 找「自己派活那条」的时间游标，同上，agent 自指 |
| 353 | `{author: .author_id, ...}` | `{author: (.author_agent_id // .author_user_id), ...}` | §5.3 汇总子 agent 回报，展示用作者，coalesce |

要点：**「比对自己（`$AGENT_ID` / `$me`）」一律只用 `author_agent_id`；「展示/记录作者」用 `author_agent_id // author_user_id`。**

## 鉴权

不涉及。本 spec 不新增/修改任何 HTTP 路由，沿用既有 `GET/POST /api/v1/tasks/{task_id}/messages` 的鉴权（task card 所在 workspace 成员可读写，由现有 `MessageHandler` + service RBAC 把关；401 未登录、403 非成员、404 卡不存在均不变）。CLI 改名不触达任何鉴权路径。

## 行为示例

**场景 1 — `--output json` + jq 取作者（修复前后）**

```
$ brainrot message list "$TASK_ID" --output json | jq -r '.[-1].author_id'
""                       # 修复前：字段不存在，恒空

# 修复后（脚本改用 coalesce）：
$ brainrot message list "$TASK_ID" --output json \
    | jq -r '.[-1] | (.author_agent_id // .author_user_id // "none")'
a1b2c3d4-...             # agent 发的 → agent uuid
8f3c...                  # human 发的 → user uuid
```

**场景 2 — Jeff §1 自指判断恢复**

```
最新一条是 Jeff 自己发的（role=agent, author_agent_id == $AGENT_ID）
  line 48 coalesce → last_author = $AGENT_ID
  §1.55 表命中「last_author == $AGENT_ID」→ 沉默退出  ✅（修复前 last_author=""，永不命中，错误地走进 §5 子 agent 回报分支）
```

**场景 3 — 表格模式 AUTHOR 列**

```
$ brainrot message list "$TASK_ID"
ID        ROLE   AUTHOR                       CREATED
m-1       user   user:8f3c-...                2026-06-01T...
m-2       agent  agent:a1b2-...               2026-06-01T...
                  ^ 修复前这一列恒空
```

## 错误处理

- **作者两字段都为 null/空**（理论上不该出现，wire 不变量保证恰好一个非空）：`authorCell` 返回 `"-"`；jq coalesce 链尾用 `// empty` 或 `// "none"` 兜底，不报错。
- **老脚本未更新仍 jq `.author_id`**：返回 `null`/`""`——**与修复前行为一致**（没有更坏），但 Jeff 文档同 PR 改完后即不存在此路径。这是「向后兼容退化为 no-op」而非崩溃。
- **`--output json` 反序列化**：`Content`/`Metadata` 仍是 `json.RawMessage` 透传，作者字段改 `*string` 后遇 `null` 解为 `nil` 指针，遇 uuid 字符串解为非空——不 panic。

## 测试覆盖（`cmd/brainrot/cmd/message_test.go`）

| Case | 场景 | 期望 |
|---|---|---|
| A | 反序列化 human 消息 JSON（`author_user_id` 非空、`author_agent_id: null`）| `AuthorUserID` 非 nil 且等于 uuid，`AuthorAgentID == nil` |
| B | 反序列化 agent 消息 JSON | `AuthorAgentID` 非 nil，`AuthorUserID == nil` |
| C | `authorCell` 对 user 消息 | 返回 `"user:<uuid>"` |
| D | `authorCell` 对 agent 消息 | 返回 `"agent:<uuid>"` |
| E | `authorCell` 两字段皆 nil | 返回 `"-"` |
| F | 表格输出（B 数据）AUTHOR 列 | 非空且含 `agent:` 前缀（回归「恒空」bug）|
| G | `--output json` 透传 | 输出保留 `author_user_id` / `author_agent_id` 两 key 且 `null` 不被吞（指针语义）|

测试是纯结构体/格式化单测，不需 postgres，不需 `claude_cli` tag——`go test ./cmd/brainrot/...` 即可。

文档侧（Jeff CLAUDE.md）无自动化测试，靠 PR review 核对上表 5 处 line 改对。

## 范围边界

不在本次：

- **不改服务端 wire / handler / DB**（决策点 1 已定：不合成 `author_id`）。
- **不实现 cross-card 回调功能**——那是 `2026-05-30-jeff-cross-card-callback-design.md` 的事；本 spec 只收口它 defer 给 #37 的字段名错配。
- **不在本 spec 内直接编辑 worktree 文件**：Jeff 文档当前只在 `jeff-cross-card-callback` worktree 存在，主线没有它。Jeff 文档的 5 处 jq 改动应**搭车那个 worktree 合入主线的 PR**完成（或合入后立刻补一个 docs PR）。本 spec 给出的是精确改动清单，落地时机绑定 Jeff 资产入主线。
- **不动 `apMention*` 写路径**、不动 `messageListResp` 分页结构。
- 不为 CLI 加新的 `--author` 过滤 flag（脚本用 jq 即可）。

## 验收

- `cmd/brainrot/cmd/message.go` 的 `messageView` 不再含 `author_id`，改为 `author_user_id` + `author_agent_id`（`*string`）。
- `brainrot message list "$TASK_ID"` 表格 AUTHOR 列对真实数据**非空**，且带 `user:` / `agent:` 前缀。
- `brainrot message list "$TASK_ID" --output json | jq '.[-1] | (.author_agent_id // .author_user_id)'` 返回真实 uuid 而非 `""`。
- 上表 A–G 单测通过；`go test ./cmd/brainrot/...` 与 `go test -short ./...` 全绿。
- Jeff `internal/assets/agents/jeff/CLAUDE.md` 的 48/62/348/353 四处 jq 已按上表改为 `author_agent_id`（自指）/ coalesce（展示），分流不再恒空（绑定 Jeff 资产入主线 PR）。
- 提交信息记录本次为 #37 收口，并在 `frontend/docs/BACKEND_GAPS.md` #37 标记 resolved。
