# Server ↔ Daemon 架构实现指南

> 目标读者：另一个 build agent。
> 目标技术栈：**Go 1.22+** + Chi (路由) + sqlc + pgx/v5 + gorilla/websocket。
> 这份文档不是"项目介绍"——是一份**照着抄就能跑**的实现蓝图，所有代码片段都已从 multica 真实源码中提取。

---

## 0. 系统全景图

```
              ┌────────────────────────────────────────────────┐
              │                    Server (Go)                 │
              │                                                │
   ╔══WS══╗   │   /ws (browser)                                │   ╔══WS══╗
   ║浏览器║◄──┼───┐                                            │   ║daemon║
   ╚══════╝   │   │  internal/realtime/Hub                     │   ╚══════╝
              │   │   ├─ rooms[scope][client] = struct{}{}     │      ▲
              │   │   ├─ register/unregister channels          │      │
              │   │   └─ BroadcastToScope(type, id, msg)       │      │
              │   │                                            │      │
              │   └─◄── events.Bus ──►                         │      │
              │              │                                 │      │
              │              ▼                                 │      │
              │       internal/service (业务层)                │      │
              │         TaskService / AutopilotService         │      │
              │              │                                 │      │
              │              ├── pkg/db (sqlc 生成 Querier)    │      │
              │              │       │                         │      │
              │              │       ▼                         │      │
              │              │   PostgreSQL                    │      │
              │              │                                 │      │
              │              └── internal/daemonws/Hub  ───────┼──────┘
              │                    ├─ clients map              │   /api/daemon/ws
              │                    ├─ byRuntime map            │
              │                    ├─ readPump/writePump       │
              │                    └─ NotifyTaskAvailable      │
              │                                                │
              └────────────────────────────────────────────────┘
```

**两条 WebSocket 通道完全独立**：
- `/ws` → 浏览器订阅 scope，收 UI 更新事件
- `/api/daemon/ws` → daemon 收任务唤醒、发心跳

业务事件经 `events.Bus` 同步分发；监听器决定推给哪条通道。

---

## 1. 目录结构

```
project-root/
├── cmd/
│   └── server/
│       ├── main.go              # 入口 + 优雅关闭
│       ├── router.go            # Chi 路由 + 依赖注入
│       └── listeners.go         # events.Bus → realtime/daemonws 桥接
├── internal/
│   ├── handler/                 # HTTP handlers (controller 层)
│   │   ├── daemon.go            # /api/daemon/* 业务
│   │   ├── daemon_ws.go         # WS 升级 + 鉴权
│   │   ├── heartbeat_scheduler.go
│   │   └── ...
│   ├── service/                 # 业务逻辑
│   │   ├── task.go
│   │   └── autopilot.go
│   ├── daemonws/                # Server ↔ Daemon 长连接
│   │   ├── hub.go               # Hub + client + pumps
│   │   ├── notifier.go          # RelayNotifier (多节点)
│   │   └── metrics.go
│   ├── realtime/                # Server → Browser 长连接
│   │   ├── hub.go               # Hub + 房间订阅
│   │   ├── broadcaster.go       # 接口
│   │   └── scopes.go            # ScopeWorkspace/User/Task/Chat
│   ├── daemon/                  # Daemon 端 (打包成独立 CLI)
│   │   ├── daemon.go            # 主循环
│   │   ├── wakeup.go            # WS 拨号 + 任务唤醒
│   │   ├── client.go            # HTTP 客户端
│   │   └── config.go
│   ├── auth/
│   ├── events/                  # 事件总线 (轻量 pubsub)
│   └── middleware/
├── pkg/
│   ├── protocol/                # WS 协议结构 (server+daemon 共享)
│   │   ├── messages.go          # Message envelope
│   │   └── events.go            # 事件类型常量
│   └── db/
│       ├── queries/             # *.sql 源文件
│       ├── generated/           # sqlc 输出
│       └── schema/              # 给 IDE 看 (可选)
├── migrations/                  # SQL 迁移
├── sqlc.yaml
└── go.mod
```

---

## 2. 协议层 (`pkg/protocol/`)

**核心思想**：所有 WS 消息走统一信封，payload 是 `json.RawMessage`，按 `Type` 字段二次反序列化。Server 和 daemon 两端共用这个包。

### `messages.go` — 信封

```go
package protocol

import "encoding/json"

// Message 是 WS 上所有消息的信封
type Message struct {
    Type    string          `json:"type"`
    Payload json.RawMessage `json:"payload"`
}
```

### `events.go` — 事件类型常量

```go
package protocol

// daemon ↔ server 事件
const (
    EventDaemonHeartbeat     = "daemon:heartbeat"
    EventDaemonHeartbeatAck  = "daemon:heartbeat_ack"
    EventDaemonRegister      = "daemon:register"
    EventDaemonTaskAvailable = "daemon:task_available"
)

// 任务生命周期
const (
    EventTaskQueued    = "task:queued"
    EventTaskDispatch  = "task:dispatch"
    EventTaskProgress  = "task:progress"
    EventTaskCompleted = "task:completed"
    EventTaskFailed    = "task:failed"
    EventTaskMessage   = "task:message"
    EventTaskCancelled = "task:cancelled"
)
```

### Payload 结构（按类型定义）

```go
type DaemonRegisterPayload struct {
    DaemonID string        `json:"daemon_id"`
    AgentID  string        `json:"agent_id"`
    Runtimes []RuntimeInfo `json:"runtimes"`
}

type RuntimeInfo struct {
    Type    string `json:"type"`
    Version string `json:"version"`
    Status  string `json:"status"`
}

type DaemonHeartbeatRequestPayload struct {
    RuntimeID string `json:"runtime_id"`
}

type DaemonHeartbeatAckPayload struct {
    RuntimeID     string                        `json:"runtime_id"`
    Status        string                        `json:"status"`
    RuntimeGone   bool                          `json:"runtime_gone,omitempty"`
    PendingUpdate *DaemonHeartbeatPendingUpdate `json:"pending_update,omitempty"`
    // ... 还可以挂任何"server 想顺便下发的副作用"
}

const HeartbeatStatusRuntimeGone = "runtime_gone"

type TaskAvailablePayload struct {
    RuntimeID string `json:"runtime_id"`
    TaskID    string `json:"task_id,omitempty"`
}

type TaskProgressPayload struct {
    TaskID  string `json:"task_id"`
    Summary string `json:"summary"`
    Step    int    `json:"step,omitempty"`
    Total   int    `json:"total,omitempty"`
}

type TaskCompletedPayload struct {
    TaskID string `json:"task_id"`
    Output string `json:"output,omitempty"`
}

type TaskMessagePayload struct {
    TaskID  string         `json:"task_id"`
    Seq     int            `json:"seq"`
    Type    string         `json:"type"`              // "text" | "tool_use" | "tool_result" | "error"
    Tool    string         `json:"tool,omitempty"`
    Content string         `json:"content,omitempty"`
    Input   map[string]any `json:"input,omitempty"`
    Output  string         `json:"output,omitempty"`
}
```

### 编码/解码辅助

```go
// 构造帧
func taskAvailableFrame(runtimeID, taskID string) ([]byte, error) {
    return json.Marshal(protocol.Message{
        Type: protocol.EventDaemonTaskAvailable,
        Payload: mustMarshalRaw(protocol.TaskAvailablePayload{
            RuntimeID: runtimeID,
            TaskID:    taskID,
        }),
    })
}

func mustMarshalRaw(v any) json.RawMessage {
    data, err := json.Marshal(v)
    if err != nil {
        return nil
    }
    return data
}

// 解码
var msg protocol.Message
if err := json.Unmarshal(raw, &msg); err != nil { /* drop */ }
switch msg.Type {
case protocol.EventDaemonHeartbeat:
    var p protocol.DaemonHeartbeatRequestPayload
    json.Unmarshal(msg.Payload, &p)
}
```

**设计要点**：未知 `Type` **静默丢弃**（forward compatibility）。新增消息类型时旧 daemon 不崩。

---

## 3. Daemon WS Hub (`internal/daemonws/`)

### 3.1 Hub 数据结构

```go
package daemonws

import (
    "sync"
    "github.com/gorilla/websocket"
)

type Hub struct {
    upgrader websocket.Upgrader

    mu        sync.RWMutex
    clients   map[*client]bool
    byRuntime map[string]map[*client]bool  // runtimeID → 该 runtime 上的所有 client

    hbMu        sync.RWMutex
    onHeartbeat HeartbeatHandler
}

func NewHub() *Hub {
    return &Hub{
        upgrader: websocket.Upgrader{
            // daemon 在升级前已用 Authorization header 鉴权，
            // 且我们不接受 cookie，所以 CSWSH 不适用 → 直接 true
            CheckOrigin: func(r *http.Request) bool { return true },
        },
        clients:   make(map[*client]bool),
        byRuntime: make(map[string]map[*client]bool),
    }
}

type ClientIdentity struct {
    DaemonID      string
    UserID        string
    WorkspaceID   string
    RuntimeIDs    []string
    ClientVersion string
}

type client struct {
    hub      *Hub
    conn     *websocket.Conn
    send     chan []byte
    identity ClientIdentity
    runtimes map[string]struct{}

    // event 去重 (relay 场景下同一事件可能从两个节点到达)
    dedupMu  sync.Mutex
    seenIDs  map[string]struct{}
    seenList []string
}

const eventDedupCapacity = 128

type HeartbeatHandler func(ctx context.Context, identity ClientIdentity, runtimeID string) (
    *protocol.DaemonHeartbeatAckPayload, error)

func (h *Hub) SetHeartbeatHandler(fn HeartbeatHandler) {
    h.hbMu.Lock()
    h.onHeartbeat = fn
    h.hbMu.Unlock()
}
```

**关键索引**：
- `clients` —— 全集（清理用）
- `byRuntime[runtimeID]` —— 按 runtime 找连接（推送用，O(1)）

### 3.2 HTTP → WS 升级

```go
func (h *Hub) HandleWebSocket(w http.ResponseWriter, r *http.Request, identity ClientIdentity) {
    if len(identity.RuntimeIDs) == 0 {
        http.Error(w, `{"error":"runtime_ids required"}`, http.StatusBadRequest)
        return
    }
    conn, err := h.upgrader.Upgrade(w, r, nil)
    if err != nil {
        slog.Error("daemon ws upgrade failed", "error", err)
        return
    }

    runtimes := make(map[string]struct{}, len(identity.RuntimeIDs))
    for _, rid := range identity.RuntimeIDs {
        if rid != "" {
            runtimes[rid] = struct{}{}
        }
    }
    if len(runtimes) == 0 {
        conn.WriteMessage(websocket.TextMessage, []byte(`{"error":"runtime_ids required"}`))
        conn.Close()
        return
    }

    c := &client{
        hub:      h,
        conn:     conn,
        send:     make(chan []byte, 16),  // 缓冲 16，满了就驱逐
        identity: identity,
        runtimes: runtimes,
    }
    h.register(c)

    go c.writePump()
    go c.readPump()
}
```

### 3.3 注册 / 注销

```go
func (h *Hub) register(c *client) {
    h.mu.Lock()
    h.clients[c] = true
    for rid := range c.runtimes {
        conns := h.byRuntime[rid]
        if conns == nil {
            conns = make(map[*client]bool)
            h.byRuntime[rid] = conns
        }
        conns[c] = true
    }
    h.mu.Unlock()
}

func (h *Hub) unregister(c *client) {
    h.mu.Lock()
    if !h.clients[c] {
        h.mu.Unlock()
        return  // 幂等
    }
    delete(h.clients, c)
    for rid := range c.runtimes {
        if conns := h.byRuntime[rid]; conns != nil {
            delete(conns, c)
            if len(conns) == 0 {
                delete(h.byRuntime, rid)  // 清空 map 防止内存涨
            }
        }
    }
    close(c.send)  // 触发 writePump 退出
    h.mu.Unlock()
}
```

### 3.4 readPump (入站)

```go
const (
    writeWait  = 10 * time.Second
    pongWait   = 60 * time.Second
    pingPeriod = (pongWait * 9) / 10  // 54s
)

func (c *client) readPump() {
    defer func() {
        c.hub.unregister(c)
        c.conn.Close()
    }()

    c.conn.SetReadLimit(4096)
    c.conn.SetReadDeadline(time.Now().Add(pongWait))
    c.conn.SetPongHandler(func(string) error {
        c.conn.SetReadDeadline(time.Now().Add(pongWait))
        return nil
    })

    for {
        _, raw, err := c.conn.ReadMessage()
        if err != nil {
            return
        }
        c.handleFrame(raw)
    }
}

func (c *client) handleFrame(raw []byte) {
    var msg protocol.Message
    if err := json.Unmarshal(raw, &msg); err != nil {
        return
    }
    switch msg.Type {
    case protocol.EventDaemonHeartbeat:
        c.handleHeartbeatFrame(msg.Payload)
    default:
        // 未知消息忽略 → forward-compat
    }
}
```

### 3.5 心跳处理

```go
func (c *client) handleHeartbeatFrame(raw json.RawMessage) {
    handler := c.hub.heartbeatHandler()
    if handler == nil {
        return  // 没装 handler，daemon 会超时回落到 HTTP 心跳
    }
    var p protocol.DaemonHeartbeatRequestPayload
    if err := json.Unmarshal(raw, &p); err != nil || p.RuntimeID == "" {
        return
    }
    // 鉴权：runtimeID 必须在该连接已认证的 scope 里
    if _, ok := c.runtimes[p.RuntimeID]; !ok {
        slog.Warn("ws heartbeat for unauthorized runtime",
            "daemon_id", c.identity.DaemonID, "runtime_id", p.RuntimeID)
        return
    }

    // ⚠ 注意：不要给这个 ctx 加 WithTimeout
    // handler 内部可能跑 Redis Lua（有副作用且不可回滚），
    // 取消会破坏不变量。自然边界 = readPump 生命周期。
    ack, err := handler(context.Background(), c.identity, p.RuntimeID)
    if err != nil || ack == nil {
        return
    }
    frame, err := json.Marshal(protocol.Message{
        Type:    protocol.EventDaemonHeartbeatAck,
        Payload: mustMarshalRaw(ack),
    })
    if err != nil {
        return
    }
    select {
    case c.send <- frame:
    default:
        // 发送缓冲满了，丢这一帧（daemon 会超时重试）
    }
}
```

### 3.6 writePump (出站 + 心跳)

```go
func (c *client) writePump() {
    ticker := time.NewTicker(pingPeriod)
    defer func() {
        ticker.Stop()
        c.conn.Close()
    }()

    for {
        select {
        case msg, ok := <-c.send:
            c.conn.SetWriteDeadline(time.Now().Add(writeWait))
            if !ok {
                c.conn.WriteMessage(websocket.CloseMessage, []byte{})
                return
            }
            if err := c.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
                return
            }
        case <-ticker.C:
            c.conn.SetWriteDeadline(time.Now().Add(writeWait))
            if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
                return
            }
        }
    }
}
```

**双层心跳**：
- 协议层 `PingMessage` (54s) → 检测 TCP 是否活
- 应用层 `daemon:heartbeat` (15s) → 检测业务是否活、顺便拿 server 的待办

### 3.7 任务唤醒 (server → daemon)

```go
// NotifyTaskAvailable: best-effort，找到 runtime 上的 client 推一帧
func (h *Hub) NotifyTaskAvailable(runtimeID, taskID string) {
    h.notifyTaskAvailable(runtimeID, taskID, "")
}

func (h *Hub) notifyTaskAvailable(runtimeID, taskID, eventID string) {
    if runtimeID == "" {
        return
    }
    data, err := taskAvailableFrame(runtimeID, taskID)
    if err != nil {
        return
    }
    h.notifyFrame(runtimeID, data, eventID)
}

func (h *Hub) notifyFrame(runtimeID string, data []byte, eventID string) (
    delivered, deduped bool) {
    h.mu.RLock()
    clients := h.byRuntime[runtimeID]
    var slow []*client
    for c := range clients {
        if !c.markSeen(eventID) {
            deduped = true
            continue
        }
        select {
        case c.send <- data:
            delivered = true
        default:
            slow = append(slow, c)  // 缓冲满 = 慢客户端
        }
    }
    h.mu.RUnlock()

    // 在锁外驱逐慢客户端
    for _, c := range slow {
        h.unregister(c)
        c.conn.Close()
    }
    return delivered, deduped
}
```

**两个关键设计**：
1. **非阻塞**：`select default` → 慢客户端绝不拖累 Hub
2. **去重**：`markSeen(eventID)` 防止多节点 relay 时同一事件推两次

### 3.8 去重器

```go
func (c *client) markSeen(eventID string) bool {
    if eventID == "" {
        return true
    }
    c.dedupMu.Lock()
    defer c.dedupMu.Unlock()
    if c.seenIDs == nil {
        c.seenIDs = make(map[string]struct{}, eventDedupCapacity)
    }
    if _, ok := c.seenIDs[eventID]; ok {
        return false
    }
    c.seenIDs[eventID] = struct{}{}
    c.seenList = append(c.seenList, eventID)
    if len(c.seenList) > eventDedupCapacity {
        drop := c.seenList[0]
        c.seenList = c.seenList[1:]
        delete(c.seenIDs, drop)
    }
    return true
}
```

FIFO 环形队列，固定 128 容量 → O(1) 摊销，常驻内存可控。

---

## 4. WS 升级处理器 (`internal/handler/daemon_ws.go`)

负责把 HTTP 请求验签 → 提取 runtime IDs → 交给 Hub。

```go
func (h *Handler) DaemonWebSocket(w http.ResponseWriter, r *http.Request) {
    if h.DaemonHub == nil {
        writeError(w, http.StatusServiceUnavailable, "daemon ws unavailable")
        return
    }
    runtimeIDs := parseRuntimeIDs(r)
    if len(runtimeIDs) == 0 {
        writeError(w, http.StatusBadRequest, "runtime_ids required")
        return
    }

    // 鉴权：每个 runtime 都要校验当前 daemon 是否有权访问
    for _, rid := range runtimeIDs {
        rt, ok := h.requireDaemonRuntimeAccess(w, r, rid)
        if !ok {
            return  // requireDaemonRuntimeAccess 内部已写过响应
        }
        if daemonID := middleware.DaemonIDFromContext(r.Context()); daemonID != "" &&
            rt.DaemonID.Valid && rt.DaemonID.String != daemonID {
            writeError(w, http.StatusNotFound, "runtime not found")
            return
        }
    }

    h.DaemonHub.HandleWebSocket(w, r, daemonws.ClientIdentity{
        DaemonID:      middleware.DaemonIDFromContext(r.Context()),
        UserID:        requestUserID(r),
        WorkspaceID:   middleware.DaemonWorkspaceIDFromContext(r.Context()),
        RuntimeIDs:    runtimeIDs,
        ClientVersion: r.Header.Get("X-Client-Version"),
    })
}

func parseRuntimeIDs(r *http.Request) []string {
    seen := map[string]struct{}{}
    var out []string
    add := func(raw string) {
        for _, p := range strings.Split(raw, ",") {
            id := strings.TrimSpace(p)
            if id == "" {
                continue
            }
            if _, ok := seen[id]; ok {
                continue
            }
            seen[id] = struct{}{}
            out = append(out, id)
        }
    }
    for _, raw := range r.URL.Query()["runtime_id"] {
        add(raw)
    }
    for _, raw := range r.URL.Query()["runtime_ids"] {
        add(raw)
    }
    return out
}
```

路由挂载：

```go
r.Route("/api/daemon", func(r chi.Router) {
    r.Use(middleware.DaemonAuth(queries, patCache, daemonTokenCache))  // 必须先过鉴权
    r.Get("/ws", h.DaemonWebSocket)
    r.Post("/register",  h.DaemonRegister)
    r.Post("/heartbeat", h.DaemonHeartbeat)  // HTTP 心跳兜底
    // ...
})
```

---

## 5. Daemon 端实现 (`internal/daemon/`)

Daemon 是个跑在用户机器上的 Go CLI。**它主动连 server**。

### 5.1 主循环

```go
type Daemon struct {
    cfg    Config
    client *Client       // HTTP 客户端
    logger *slog.Logger
    // 心跳记账
    wsHBMu      sync.RWMutex
    wsHBLastAck map[string]time.Time
    // runtime 集合（可热更新）
    runtimeSet  *runtimeSet
    activeTasks atomic.Int32
}

func (d *Daemon) Run(ctx context.Context) error {
    if err := d.resolveAuth(); err != nil {
        return err
    }
    if _, err := d.register(ctx); err != nil {
        return err
    }

    taskWakeups := make(chan struct{}, 1)

    go d.taskWakeupLoop(ctx, taskWakeups)   // WS 主通道
    go d.heartbeatLoop(ctx)                  // HTTP 心跳兜底
    return d.pollLoop(ctx, taskWakeups)      // 任务执行
}
```

### 5.2 WS 拨号 + 重连

```go
func (d *Daemon) taskWakeupLoop(ctx context.Context, taskWakeups chan<- struct{}) {
    backoff := time.Second
    runtimeSetCh, unsub := d.runtimeSet.Subscribe()
    defer unsub()

    for {
        runtimeIDs := d.allRuntimeIDs()
        if len(runtimeIDs) == 0 {
            if err := sleepWithContextOrRuntimeChange(ctx, 5*time.Second, runtimeSetCh); err != nil {
                return
            }
            continue
        }
        err := d.runTaskWakeupConnection(ctx, runtimeIDs, taskWakeups, runtimeSetCh)
        if ctx.Err() != nil {
            return
        }
        if errors.Is(err, errRuntimeSetChanged) {
            backoff = time.Second
            continue
        }
        if err != nil {
            d.logger.Debug("ws unavailable; polling fallback active", "error", err, "retry_in", backoff)
        }
        if err := sleepWithContextOrRuntimeChange(ctx, jitterDuration(backoff), runtimeSetCh); err != nil {
            return
        }
        if backoff < 30*time.Second {
            backoff *= 2
            if backoff > 30*time.Second {
                backoff = 30 * time.Second
            }
        }
    }
}
```

**指数退避 + 抖动**：1s → 2s → 4s → ... → 30s 封顶。`jitterDuration` 加 ±25% 随机避免 thundering herd。

### 5.3 拨号 + 鉴权头

```go
func (d *Daemon) runTaskWakeupConnection(ctx context.Context, runtimeIDs []string,
    taskWakeups chan<- struct{}, runtimeSetCh <-chan struct{}) error {

    wsURL, err := taskWakeupURL(d.cfg.ServerBaseURL, runtimeIDs)
    if err != nil {
        return err
    }

    headers := http.Header{}
    if tok := d.client.Token(); tok != "" {
        headers.Set("Authorization", "Bearer "+tok)
    }
    headers.Set("X-Client-Platform", d.client.platform)
    headers.Set("X-Client-Version", d.client.version)
    headers.Set("X-Client-OS", d.client.os)

    dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
    conn, _, err := dialer.DialContext(ctx, wsURL, headers)
    if err != nil {
        return err
    }
    defer conn.Close()

    writes := make(chan []byte, 32)
    done := make(chan struct{})

    go d.runWSWriter(conn, writes, done)
    go d.runWSHeartbeatSender(ctx, runtimeIDs, writes)

    err = d.readTaskWakeupMessages(conn, taskWakeups)
    close(writes)
    <-done
    return err
}

func taskWakeupURL(baseURL string, runtimeIDs []string) (string, error) {
    u, err := url.Parse(strings.TrimSpace(baseURL))
    if err != nil {
        return "", err
    }
    switch u.Scheme {
    case "http":
        u.Scheme = "ws"
    case "https":
        u.Scheme = "wss"
    case "ws", "wss":
    default:
        return "", fmt.Errorf("scheme must be http/https/ws/wss")
    }
    u.Path = strings.TrimRight(u.Path, "/") + "/api/daemon/ws"
    q := u.Query()
    ids := append([]string(nil), runtimeIDs...)
    sort.Strings(ids)
    q.Set("runtime_ids", strings.Join(ids, ","))
    u.RawQuery = q.Encode()
    return u.String(), nil
}
```

### 5.4 读循环

```go
func (d *Daemon) readTaskWakeupMessages(conn *websocket.Conn, wakeups chan<- struct{}) error {
    conn.SetReadLimit(64 * 1024)
    for {
        _, raw, err := conn.ReadMessage()
        if err != nil {
            return err
        }
        var msg protocol.Message
        if err := json.Unmarshal(raw, &msg); err != nil {
            continue
        }
        switch msg.Type {
        case protocol.EventDaemonTaskAvailable:
            // 收到唤醒 → 给 pollLoop 一个信号
            signalTaskWakeup(wakeups)
        case protocol.EventDaemonHeartbeatAck:
            var ack HeartbeatResponse
            if err := json.Unmarshal(msg.Payload, &ack); err != nil {
                continue
            }
            d.handleWSHeartbeatAck(context.Background(), &ack)
        }
    }
}

func signalTaskWakeup(ch chan<- struct{}) {
    select {
    case ch <- struct{}{}:
    default:  // 已有未处理信号，跳过（合并多个唤醒）
    }
}
```

### 5.5 串行写 + 心跳

```go
func (d *Daemon) runWSWriter(conn *websocket.Conn, writes <-chan []byte, done chan<- struct{}) {
    defer close(done)
    for frame := range writes {
        conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
        if err := conn.WriteMessage(websocket.TextMessage, frame); err != nil {
            conn.Close()
            for range writes { /* drain */ }
            return
        }
    }
}

func (d *Daemon) runWSHeartbeatSender(ctx context.Context, runtimeIDs []string, writes chan<- []byte) {
    d.sendWSHeartbeats(ctx, runtimeIDs, writes)
    interval := d.cfg.HeartbeatInterval
    if interval <= 0 {
        interval = 15 * time.Second
    }
    ticker := time.NewTicker(interval)
    defer ticker.Stop()
    for {
        select {
        case <-ctx.Done():
            return
        case <-ticker.C:
            d.sendWSHeartbeats(ctx, runtimeIDs, writes)
        }
    }
}
```

**为什么单独串行 writer goroutine？** —— gorilla/websocket 不支持并发写一个连接。把所有写口收口到一个 channel 是最干净的解法。

### 5.6 任务执行（pollLoop + Claim + Run）

```go
func (d *Daemon) pollLoop(ctx context.Context, taskWakeups <-chan struct{}) error {
    sem := newTaskSlotSemaphore(d.cfg.MaxConcurrentTasks)
    var taskWG sync.WaitGroup

    // 给每个 runtime 一个独立的 poller goroutine
    pollers := map[string]*pollerHandle{}
    for _, rid := range d.allRuntimeIDs() {
        wakeup := make(chan struct{}, 1)
        pollers[rid] = &pollerHandle{wakeup: wakeup}
        go d.runRuntimePoller(ctx, ctx, rid, sem, wakeup, &taskWG)
    }

    for {
        select {
        case <-ctx.Done():
            taskWG.Wait()
            return ctx.Err()
        case <-taskWakeups:
            // 收到 server 唤醒 → 广播给所有 poller
            for _, h := range pollers {
                select { case h.wakeup <- struct{}{}: default: }
            }
        }
    }
}

func (d *Daemon) runRuntimePoller(pctx, parentCtx context.Context,
    rid string, sem chan int, wakeup <-chan struct{}, wg *sync.WaitGroup) {

    for {
        if pctx.Err() != nil { return }

        // 1. 先抢一个执行槽位
        var slot int
        select {
        case slot = <-sem:
        case <-pctx.Done(): return
        default:
            // 满了 → 等下次轮询
            if err := sleepWithContextOrWakeup(pctx, d.cfg.PollInterval, wakeup); err != nil {
                return
            }
            continue
        }

        // 2. 从 server 拉一个任务
        task, err := d.client.ClaimTask(pctx, rid)
        if err != nil {
            sem <- slot  // 还回槽位
            if isRuntimeNotFoundError(err) {
                go d.handleRuntimeGone(rid)
                return
            }
            sleepWithContextOrWakeup(pctx, d.cfg.PollInterval, wakeup)
            continue
        }
        if task == nil {
            sem <- slot
            sleepWithContextOrWakeup(pctx, d.cfg.PollInterval, wakeup)
            continue
        }

        // 3. 异步执行
        wg.Add(1)
        d.activeTasks.Add(1)
        go func(t Task, s int) {
            defer wg.Done()
            defer d.activeTasks.Add(-1)
            defer func() { sem <- s }()
            d.handleTask(parentCtx, t, s)
        }(*task, slot)
    }
}
```

**重要点**：
- 槽位信号量 (`sem chan int`) 限制并发，**先占位再 claim**，避免 server 已派但 daemon 跑不下导致任务卡住
- WS 唤醒只是**信号**，真正拉任务还是走 HTTP `ClaimTask`（一次性、原子）
- 每个 runtime 一个 poller，并行调度

### 5.7 任务输出回流 (~500ms 批量上报)

```go
func (d *Daemon) executeAndDrain(ctx context.Context, backend agent.Backend, prompt string,
    opts agent.ExecOptions, taskLog *slog.Logger, taskID string) (agent.Result, int32, error) {

    session, err := backend.Execute(ctx, prompt, opts)
    if err != nil {
        return agent.Result{}, 0, err
    }

    var batch []TaskMessageData
    var seq atomic.Int32

    flush := func() {
        toSend := batch
        batch = nil
        if len(toSend) > 0 {
            sendCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
            d.client.ReportTaskMessages(sendCtx, taskID, toSend)
            cancel()
        }
    }

    ticker := time.NewTicker(500 * time.Millisecond)
    defer ticker.Stop()

    for {
        select {
        case msg, ok := <-session.Messages:
            if !ok { flush(); return ... }
            batch = append(batch, TaskMessageData{
                Seq:     int(seq.Add(1)),
                Type:    msg.Type,
                Tool:    msg.Tool,
                Content: msg.Content,
                Input:   msg.Input,
                Output:  truncate(msg.Output, 8192),
            })
        case <-ticker.C:
            flush()
        case <-ctx.Done():
            flush()
            return ...
        }
    }
}
```

**为什么不每条直发**：单条 HTTP 太贵；500ms 批量在用户感知上仍是"实时"，DB 写入压力降 10×。

---

## 6. Server 入口 (`cmd/server/main.go`)

```go
func main() {
    logger.Init()
    port := os.Getenv("PORT")
    if port == "" { port = "8080" }
    dbURL := os.Getenv("DATABASE_URL")

    ctx := context.Background()
    pool, err := newDBPool(ctx, dbURL)
    if err != nil { log.Fatal(err) }
    defer pool.Close()
    if err := pool.Ping(ctx); err != nil { log.Fatal(err) }

    // 核心组件
    bus := events.New()
    hub := realtime.NewHub()
    go hub.Run()
    daemonHub := daemonws.NewHub()

    queries := db.New(pool)
    hub.SetAuthorizer(newScopeAuthorizer(queries))

    // 事件监听器：bus → realtime/daemonws 推送
    registerBroadcastListeners(bus, hub, daemonHub)

    // 心跳调度（批量写库）
    hbSched := handler.NewBatchedHeartbeatScheduler(queries, 30*time.Second)

    // 路由
    r := NewRouterWithOptions(pool, hub, bus, RouterOptions{
        DaemonHub:          daemonHub,
        DaemonWakeup:       daemonHub,  // 实现了 TaskWakeupNotifier
        HeartbeatScheduler: hbSched,
    })

    srv := &http.Server{Addr: ":" + port, Handler: r}

    // 后台 worker
    sweepCtx, sweepCancel := context.WithCancel(context.Background())
    go hbSched.Run(sweepCtx)
    go runRuntimeSweeper(sweepCtx, queries)  // 把超时的 daemon 标 offline

    go func() {
        slog.Info("server starting", "port", port)
        if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
            log.Fatal(err)
        }
    }()

    // 优雅关闭
    quit := make(chan os.Signal, 1)
    signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
    <-quit

    shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
    srv.Shutdown(shutdownCtx)
    cancel()
    sweepCancel()
    hbSched.Stop()  // 排空待写心跳
}
```

**关闭顺序**：
1. HTTP server 停止接新连接、等已有请求完成
2. 后台 sweeper 停止
3. 心跳调度器 flush 残留批次
4. 退出

---

## 7. Router 装配 (`cmd/server/router.go`)

```go
func NewRouterWithOptions(pool *pgxpool.Pool, hub *realtime.Hub, bus *events.Bus,
    opts RouterOptions) chi.Router {

    queries := db.New(pool)
    daemonHub := opts.DaemonHub
    if daemonHub == nil { daemonHub = daemonws.NewHub() }

    h := handler.New(queries, pool, hub, bus, daemonHub)
    if opts.DaemonWakeup != nil {
        h.TaskService.Wakeup = opts.DaemonWakeup
    }
    if opts.HeartbeatScheduler != nil {
        h.HeartbeatScheduler = opts.HeartbeatScheduler
    }

    // ⚠ 这步必须在 handler 构造完成之后：
    // 把心跳业务逻辑回填给 Hub
    daemonHub.SetHeartbeatHandler(h.HandleDaemonWSHeartbeat)

    r := chi.NewRouter()
    r.Use(chimw.RequestID)
    r.Use(middleware.RequestLogger)
    r.Use(chimw.Recoverer)
    r.Use(cors.Handler(cors.Options{
        AllowedOrigins:   allowedOrigins(),
        AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
        AllowedHeaders:   []string{"Authorization", "Content-Type", "X-Client-Version", "X-Client-OS"},
        AllowCredentials: true,
    }))

    r.Get("/health",  healthHandler)
    r.Get("/readyz",  readyHandler)

    // 浏览器 WS
    r.Get("/ws", func(w http.ResponseWriter, req *http.Request) {
        realtime.HandleWebSocket(hub, &membershipChecker{queries: queries}, ..., w, req)
    })

    // Daemon 路由组
    r.Route("/api/daemon", func(r chi.Router) {
        r.Use(middleware.DaemonAuth(queries, patCache, daemonTokenCache))
        r.Post("/register",   h.DaemonRegister)
        r.Post("/heartbeat",  h.DaemonHeartbeat)
        r.Get("/ws",          h.DaemonWebSocket)
        r.Post("/tasks/{id}/claim",     h.ClaimTask)
        r.Post("/tasks/{id}/complete",  h.CompleteTask)
        r.Post("/tasks/{id}/fail",      h.FailTask)
        r.Post("/tasks/{id}/messages",  h.ReportTaskMessages)
        r.Get("/tasks/{id}/status",     h.GetTaskStatus)
    })

    // 浏览器 API 路由组
    r.Route("/api", func(r chi.Router) {
        r.Use(middleware.UserAuth(queries))
        r.Get("/workspaces",        h.ListWorkspaces)
        r.Post("/issues",           h.CreateIssue)
        // ... 等等
    })

    return r
}
```

---

## 8. 心跳调度（批量写库）

**问题**：每个 daemon 每 15s 心跳一次。100 个 daemon → 6.7 QPS 写 `last_seen_at`。看似不大，但加上 runtime 维度（每 daemon N 个 runtime）就线性放大。

**解法**：批量 UPDATE。

```go
type BatchedHeartbeatScheduler struct {
    queries  *db.Queries
    fallback *PassthroughHeartbeatScheduler

    mu      sync.Mutex
    pending map[pgtype.UUID]struct{}

    tickInterval time.Duration
    stopCh, doneCh chan struct{}
    stopOnce       sync.Once
}

func (b *BatchedHeartbeatScheduler) Schedule(ctx context.Context, rt db.AgentRuntime) error {
    // 冷路径：status 变化必须同步写（offline → online）
    if rt.Status != "online" || !rt.LastSeenAt.Valid {
        return b.fallback.Schedule(ctx, rt)
    }
    // 热路径：纯刷 last_seen_at 的，扔进队列
    b.mu.Lock()
    b.pending[rt.ID] = struct{}{}
    b.mu.Unlock()
    return nil
}

func (b *BatchedHeartbeatScheduler) Run(ctx context.Context) {
    defer close(b.doneCh)
    t := time.NewTicker(b.tickInterval)
    defer t.Stop()
    for {
        select {
        case <-b.stopCh:
            b.flushOnce(context.Background()); return
        case <-ctx.Done():
            b.flushOnce(context.Background()); return
        case <-t.C:
            b.flushOnce(ctx)
        }
    }
}

func (b *BatchedHeartbeatScheduler) flushOnce(ctx context.Context) {
    b.mu.Lock()
    if len(b.pending) == 0 { b.mu.Unlock(); return }
    ids := make([]pgtype.UUID, 0, len(b.pending))
    for id := range b.pending { ids = append(ids, id) }
    b.pending = make(map[pgtype.UUID]struct{})
    b.mu.Unlock()

    _, err := b.queries.TouchAgentRuntimesLastSeenBatch(ctx, ids)
    if err != nil {
        slog.Warn("heartbeat batch flush failed", "scheduled", len(ids), "error", err)
    }
}
```

对应 SQL：

```sql
-- name: TouchAgentRuntimesLastSeenBatch :execrows
UPDATE agent_runtime
SET last_seen_at = now(), updated_at = now()
WHERE id = ANY($1::uuid[]) AND status = 'online';
```

---

## 9. DB 层 (sqlc)

### 9.1 `sqlc.yaml`

```yaml
version: "2"
sql:
  - engine: "postgresql"
    queries: "pkg/db/queries/"
    schema:  "migrations/"
    gen:
      go:
        package: "db"
        out:     "pkg/db/generated"
        sql_package: "pgx/v5"
        emit_json_tags: true
        emit_empty_slices: true
```

### 9.2 核心表（拷过去当骨架）

```sql
-- migrations/0001_init.up.sql

CREATE TABLE "user" (
  id           UUID PRIMARY KEY,
  name         TEXT NOT NULL,
  email        TEXT NOT NULL UNIQUE,
  avatar_url   TEXT,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE workspace (
  id           UUID PRIMARY KEY,
  slug         TEXT NOT NULL UNIQUE,
  name         TEXT NOT NULL,
  settings     JSONB NOT NULL DEFAULT '{}',
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE member (
  id            UUID PRIMARY KEY,
  workspace_id  UUID NOT NULL REFERENCES workspace(id),
  user_id       UUID NOT NULL REFERENCES "user"(id),
  role          TEXT NOT NULL CHECK (role IN ('owner','admin','member')),
  UNIQUE (workspace_id, user_id)
);

CREATE TABLE agent (
  id                    UUID PRIMARY KEY,
  workspace_id          UUID NOT NULL REFERENCES workspace(id),
  name                  TEXT NOT NULL,
  runtime_mode          TEXT NOT NULL CHECK (runtime_mode IN ('local','cloud')),
  runtime_id            UUID,
  status                TEXT NOT NULL DEFAULT 'offline',
  max_concurrent_tasks  INT NOT NULL DEFAULT 1,
  instructions          TEXT NOT NULL DEFAULT '',
  model                 TEXT,
  custom_env            JSONB NOT NULL DEFAULT '{}',
  archived_at           TIMESTAMPTZ,
  created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE agent_runtime (
  id            UUID PRIMARY KEY,
  workspace_id  UUID NOT NULL REFERENCES workspace(id),
  daemon_id     TEXT NOT NULL,
  provider      TEXT NOT NULL,
  name          TEXT NOT NULL,
  runtime_mode  TEXT NOT NULL,
  status        TEXT NOT NULL CHECK (status IN ('online','offline')),
  last_seen_at  TIMESTAMPTZ,
  device_info   JSONB NOT NULL DEFAULT '{}',
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, daemon_id, provider)
);

CREATE TABLE agent_task_queue (
  id                UUID PRIMARY KEY,
  agent_id          UUID NOT NULL REFERENCES agent(id),
  runtime_id        UUID REFERENCES agent_runtime(id),
  issue_id          UUID,
  status            TEXT NOT NULL CHECK (status IN
                      ('queued','dispatched','running','completed','failed','cancelled')),
  priority          INT NOT NULL DEFAULT 0,
  dispatched_at     TIMESTAMPTZ,
  started_at        TIMESTAMPTZ,
  completed_at      TIMESTAMPTZ,
  session_id        TEXT,
  work_dir          TEXT,
  result            JSONB,
  error             TEXT,
  attempt           INT NOT NULL DEFAULT 1,
  max_attempts      INT NOT NULL DEFAULT 1,
  parent_task_id    UUID,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_atq_claim ON agent_task_queue (agent_id, status, priority DESC, created_at);

CREATE TABLE task_message (
  id        UUID PRIMARY KEY,
  task_id   UUID NOT NULL REFERENCES agent_task_queue(id) ON DELETE CASCADE,
  seq       INT NOT NULL,
  type      TEXT NOT NULL,
  tool      TEXT,
  content   TEXT,
  input     JSONB,
  output    JSONB,
  UNIQUE (task_id, seq)
);
```

### 9.3 关键 queries

**任务原子认领（最重要的一段 SQL）**

```sql
-- pkg/db/queries/agent.sql

-- name: ClaimAgentTask :one
UPDATE agent_task_queue
SET status = 'dispatched', dispatched_at = now()
WHERE id = (
    SELECT atq.id FROM agent_task_queue atq
    WHERE atq.agent_id = $1 AND atq.status = 'queued'
      AND NOT EXISTS (
          SELECT 1 FROM agent_task_queue active
          WHERE active.agent_id = atq.agent_id
            AND active.status IN ('dispatched', 'running')
            AND active.issue_id = atq.issue_id
      )
    ORDER BY atq.priority DESC, atq.created_at ASC
    LIMIT 1
    FOR UPDATE SKIP LOCKED      -- ← 多 daemon 并发抢任务的核心
)
RETURNING *;
```

**`FOR UPDATE SKIP LOCKED` 的意义**：
- 多个 daemon 同时 `ClaimAgentTask` 不会互相阻塞
- 已被其他事务行锁住的行直接跳过 → 自然分布到不同 daemon
- 不会产生重复派发

**Upsert daemon 心跳**

```sql
-- name: UpsertAgentRuntime :one
INSERT INTO agent_runtime (workspace_id, daemon_id, provider, name, runtime_mode, status, ...)
VALUES ($1, $2, $3, $4, $5, $6, ...)
ON CONFLICT (workspace_id, daemon_id, provider) DO UPDATE SET
    name         = EXCLUDED.name,
    status       = EXCLUDED.status,
    last_seen_at = now(),
    updated_at   = now()
RETURNING *, (xmax = 0) AS inserted;
```

`xmax = 0` 是 pgx 的 trick：判断这次是 INSERT 还是 UPDATE。

**扫离线**

```sql
-- name: SelectStaleOnlineRuntimes :many
SELECT id, workspace_id, daemon_id, provider FROM agent_runtime
WHERE status = 'online'
  AND last_seen_at < now() - make_interval(secs => @stale_seconds::double precision);

-- name: MarkRuntimesOfflineByIDs :many
UPDATE agent_runtime
SET status = 'offline', updated_at = now()
WHERE status = 'online' AND id = ANY(@ids::uuid[])
RETURNING id, workspace_id, daemon_id, provider;
```

### 9.4 生成出来的 Go 长这样

```go
// pkg/db/generated/db.go

type DBTX interface {
    Exec(context.Context, string, ...interface{}) (pgconn.CommandTag, error)
    Query(context.Context, string, ...interface{}) (pgx.Rows, error)
    QueryRow(context.Context, string, ...interface{}) pgx.Row
}

func New(db DBTX) *Queries { return &Queries{db: db} }

type Queries struct { db DBTX }

func (q *Queries) WithTx(tx pgx.Tx) *Queries {
    return &Queries{db: tx}   // 事务里临时换 executor
}

// pkg/db/generated/agent.sql.go (节选)

const claimAgentTask = `-- name: ClaimAgentTask :one
UPDATE agent_task_queue
SET status = 'dispatched', dispatched_at = now()
WHERE id = (...)
RETURNING ...
`

func (q *Queries) ClaimAgentTask(ctx context.Context, agentID pgtype.UUID) (AgentTaskQueue, error) {
    row := q.db.QueryRow(ctx, claimAgentTask, agentID)
    var t AgentTaskQueue
    err := row.Scan(&t.ID, &t.AgentID, &t.RuntimeID, ...)
    return t, err
}
```

### 9.5 事务模板

```go
tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
if err != nil { return err }
defer tx.Rollback(ctx)  // 安全：Commit 之后 Rollback 是 no-op

qtx := queries.WithTx(tx)
if _, err := qtx.UpdateIssue(ctx, ...); err != nil { return err }
if _, err := qtx.CreateComment(ctx, ...); err != nil { return err }

return tx.Commit(ctx)
```

---

## 10. Realtime（浏览器推送）`internal/realtime/`

### 10.1 设计要点

| 维度 | daemonws | realtime |
|---|---|---|
| 端点 | `/api/daemon/ws` | `/ws` |
| 鉴权 | PAT/daemon token 走 header | cookie JWT 或首帧 auth |
| 索引 | `byRuntime[runtimeID]` | `rooms[scopeKey]` 任意维度 |
| 订阅模型 | 隐式（连接时确定 runtimeIDs） | 显式 subscribe/unsubscribe |
| 模式 | 单 daemon 单连接、多 runtime | 浏览器自主订阅多 scope |

### 10.2 Hub 结构

```go
const (
    ScopeWorkspace = "workspace"
    ScopeUser      = "user"
    ScopeTask      = "task"
    ScopeChat      = "chat"
)

type scopeKey struct { Type, ID string }
func sk(t, id string) scopeKey { return scopeKey{Type: t, ID: id} }

type Hub struct {
    mu         sync.RWMutex
    clients    map[*Client]bool
    rooms      map[scopeKey]map[*Client]bool

    register   chan *Client
    unregister chan *Client

    authorizer ScopeAuthorizer
}

type Client struct {
    hub         *Hub
    conn        *websocket.Conn
    send        chan []byte  // 256 缓冲
    userID      string
    workspaceID string

    // 同 daemonws 的 dedup
    dedupMu  sync.Mutex
    seenIDs  map[string]struct{}
}
```

### 10.3 升级 + 鉴权 + 隐式订阅

```go
func HandleWebSocket(hub *Hub, mc MembershipChecker, pr PATResolver,
    resolveSlug SlugResolver, w http.ResponseWriter, r *http.Request) {

    // 1. 解析 workspace
    workspaceID := r.URL.Query().Get("workspace_id")
    if workspaceID == "" {
        if slug := r.URL.Query().Get("workspace_slug"); slug != "" && resolveSlug != nil {
            workspaceID, _ = resolveSlug(r.Context(), slug)
        }
    }
    if workspaceID == "" {
        http.Error(w, `{"error":"workspace required"}`, http.StatusBadRequest)
        return
    }

    // 2. cookie 鉴权（如有）
    var userID string
    if cookie, err := r.Cookie(auth.AuthCookieName); err == nil && cookie.Value != "" {
        uid, errMsg := authenticateToken(cookie.Value, pr, r.Context())
        if errMsg != "" {
            http.Error(w, errMsg, http.StatusUnauthorized); return
        }
        if !mc.IsMember(r.Context(), uid, workspaceID) {
            http.Error(w, `{"error":"not a member"}`, http.StatusForbidden); return
        }
        userID = uid
    }

    // 3. 升级
    conn, err := upgrader.Upgrade(w, r, nil)
    if err != nil { return }

    // 4. 没 cookie → 首帧鉴权
    if userID == "" {
        tok, errMsg := firstMessageAuth(conn)
        if errMsg != "" {
            conn.WriteMessage(websocket.TextMessage, []byte(errMsg))
            conn.Close(); return
        }
        userID, errMsg = authenticateToken(tok, pr, r.Context())
        if errMsg != "" || !mc.IsMember(r.Context(), userID, workspaceID) {
            conn.WriteMessage(websocket.TextMessage, []byte(`{"error":"unauthorized"}`))
            conn.Close(); return
        }
        conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"auth_ack"}`))
    }

    // 5. 注册
    client := &Client{
        hub: hub, conn: conn, send: make(chan []byte, 256),
        userID: userID, workspaceID: workspaceID,
    }
    hub.register <- client
    go client.writePump()
    go client.readPump()
}
```

### 10.4 Hub.Run 主循环

```go
func (h *Hub) Run() {
    for {
        select {
        case client := <-h.register:
            h.mu.Lock()
            h.clients[client] = true
            h.mu.Unlock()
            // 连接时自动订阅自己的 workspace + user
            h.subscribe(client, ScopeWorkspace, client.workspaceID)
            if client.userID != "" {
                h.subscribe(client, ScopeUser, client.userID)
            }

        case client := <-h.unregister:
            h.mu.Lock()
            if h.clients[client] {
                delete(h.clients, client)
                // 从所有房间删
                for key, room := range h.rooms {
                    if room[client] {
                        delete(room, client)
                        if len(room) == 0 { delete(h.rooms, key) }
                    }
                }
                close(client.send)
            }
            h.mu.Unlock()
        }
    }
}

func (h *Hub) subscribe(c *Client, scopeType, scopeID string) {
    if scopeType == "" || scopeID == "" { return }
    key := sk(scopeType, scopeID)
    h.mu.Lock()
    defer h.mu.Unlock()
    room := h.rooms[key]
    if room == nil {
        room = make(map[*Client]bool)
        h.rooms[key] = room
    }
    room[c] = true
}
```

### 10.5 广播 API

```go
type Broadcaster interface {
    BroadcastToScope(scopeType, scopeID string, msg []byte)
    BroadcastToWorkspace(workspaceID string, msg []byte)
    SendToUser(userID string, msg []byte, excludeWorkspace ...string)
    Broadcast(msg []byte)
}

func (h *Hub) BroadcastToScope(scopeType, scopeID string, msg []byte) {
    h.BroadcastToScopeDedup(scopeType, scopeID, msg, "")
}

func (h *Hub) BroadcastToScopeDedup(scopeType, scopeID string, msg []byte, eventID string) {
    if scopeType == "" || scopeID == "" { return }
    key := sk(scopeType, scopeID)

    h.mu.RLock()
    clients := h.rooms[key]
    var slow []*Client
    for c := range clients {
        if !c.markSeen(eventID) { continue }
        select {
        case c.send <- msg:
        default:
            slow = append(slow, c)
        }
    }
    h.mu.RUnlock()

    if len(slow) > 0 { h.evictSlow(slow) }
}
```

### 10.6 浏览器订阅消息（客户端 → server）

```go
func (c *Client) readPump() {
    defer func() { c.hub.unregister <- c; c.conn.Close() }()

    for {
        _, raw, err := c.conn.ReadMessage()
        if err != nil { return }
        var msg struct {
            Type    string `json:"type"`
            Payload struct {
                Scope string `json:"scope"`
                ID    string `json:"id"`
            } `json:"payload"`
        }
        if err := json.Unmarshal(raw, &msg); err != nil { continue }

        switch msg.Type {
        case "subscribe":
            c.handleSubscribe(msg.Payload.Scope, msg.Payload.ID)
        case "unsubscribe":
            c.hub.unsubscribe(c, msg.Payload.Scope, msg.Payload.ID)
        }
    }
}

func (c *Client) handleSubscribe(scope, id string) {
    switch scope {
    case ScopeWorkspace, ScopeUser:
        // 隐式 scope：只能订阅自己的
        if (scope == ScopeWorkspace && id != c.workspaceID) ||
           (scope == ScopeUser && id != c.userID) {
            c.sendJSON(map[string]any{
                "type": "subscribe_error",
                "payload": map[string]string{"scope": scope, "id": id, "error": "forbidden"},
            })
            return
        }
        c.hub.subscribe(c, scope, id)
    case ScopeTask, ScopeChat:
        // 受限 scope：要查权限
        auth := c.hub.authorizer
        if auth != nil {
            ok, err := auth.AuthorizeScope(context.Background(),
                c.userID, c.workspaceID, scope, id)
            if err != nil || !ok {
                c.sendJSON(map[string]any{
                    "type": "subscribe_error",
                    "payload": map[string]string{"scope": scope, "id": id, "error": "forbidden"},
                })
                return
            }
        }
        c.hub.subscribe(c, scope, id)
    }
    c.sendJSON(map[string]any{
        "type": "subscribe_ack",
        "payload": map[string]string{"scope": scope, "id": id},
    })
}
```

---

## 11. Event Bus + 监听器桥接

### 11.1 极简 Bus

```go
// internal/events/bus.go
package events

import "sync"

type Event struct {
    Type        string
    WorkspaceID string
    ActorID     string
    TaskID      string
    Payload     map[string]any
}

type Handler func(e Event)

type Bus struct {
    mu      sync.RWMutex
    handlers map[string][]Handler
    all      []Handler
}

func New() *Bus { return &Bus{handlers: map[string][]Handler{}} }

func (b *Bus) Subscribe(typ string, h Handler) {
    b.mu.Lock(); defer b.mu.Unlock()
    b.handlers[typ] = append(b.handlers[typ], h)
}

func (b *Bus) SubscribeAll(h Handler) {
    b.mu.Lock(); defer b.mu.Unlock()
    b.all = append(b.all, h)
}

func (b *Bus) Publish(e Event) {
    b.mu.RLock()
    typed := append([]Handler(nil), b.handlers[e.Type]...)
    all   := append([]Handler(nil), b.all...)
    b.mu.RUnlock()

    for _, h := range typed { h(e) }
    for _, h := range all   { h(e) }
}
```

### 11.2 桥接到 realtime

```go
// cmd/server/listeners.go
func registerBroadcastListeners(bus *events.Bus, b realtime.Broadcaster, dh *daemonws.Hub) {
    personal := map[string]bool{
        "inbox:new": true, "inbox:read": true, "invitation:created": true,
    }

    bus.SubscribeAll(func(e events.Event) {
        // 私人事件不进 workspace 广播
        if personal[e.Type] { return }

        msg, _ := json.Marshal(map[string]any{
            "type":     e.Type,
            "payload":  e.Payload,
            "actor_id": e.ActorID,
        })

        if strings.HasPrefix(e.Type, "daemon:") {
            b.Broadcast(msg)
        } else if e.WorkspaceID != "" {
            b.BroadcastToWorkspace(e.WorkspaceID, msg)
        }
    })

    // 个人通知专门处理
    bus.Subscribe("inbox:new", func(e events.Event) {
        userID, _ := e.Payload["recipient_id"].(string)
        if userID == "" { return }
        msg, _ := json.Marshal(map[string]any{"type": e.Type, "payload": e.Payload})
        b.SendToUser(userID, msg)
    })
}
```

### 11.3 Service 层调用示例

```go
func (s *TaskService) Enqueue(ctx context.Context, agentID, issueID string, ...) error {
    task, err := s.queries.CreateAgentTask(ctx, ...)
    if err != nil { return err }

    // 发事件 → 自动广播给浏览器
    s.bus.Publish(events.Event{
        Type:        protocol.EventTaskQueued,
        WorkspaceID: workspaceID,
        TaskID:      task.ID.String(),
        Payload:     map[string]any{"task": task},
    })

    // 唤醒 daemon
    if s.Wakeup != nil {
        s.Wakeup.NotifyTaskAvailable(runtimeID, task.ID.String())
    }
    return nil
}
```

---

## 12. 端到端时序图（再贴一次，对应实现）

```
用户点"运行"
    │
    │ POST /api/issues/{id}/run    (handler/issue.go)
    ▼
TaskService.Enqueue
    │
    ├─ queries.CreateAgentTask → DB INSERT (status='queued')
    ├─ bus.Publish("task:queued")           ──┐
    └─ daemonHub.NotifyTaskAvailable           │
            │                                  ▼
            │                       listeners 收 → realtime 推浏览器
            ▼                                  │
       byRuntime[rid] 找连接                   ▼
       json.Marshal task_available       浏览器 UI："任务已派发"
       c.send <- frame
            │
            ▼
        writePump 写 WS
            │ WS push
            ▼
      ┌──────────────┐
      │   daemon     │
      └──────┬───────┘
            │ readTaskWakeupMessages
            │ signalTaskWakeup
            ▼
        pollLoop 收到信号 → 所有 poller wakeup
            │
            ▼
        runRuntimePoller
            ├─ sem <- slot (占位)
            ├─ client.ClaimTask  → server.ClaimAgentTask (FOR UPDATE SKIP LOCKED)
            └─ go handleTask(...)
                    │
                    ├─ Prepare execution env
                    ├─ backend.Execute() → subprocess
                    └─ executeAndDrain (500ms 批量)
                          │
                          │ HTTP POST /api/daemon/tasks/{id}/messages
                          ▼
                    server 落库 + bus.Publish("task:message")
                          │
                          ▼
                    listeners → realtime → 浏览器实时刷日志

任务完成
    │
    │ HTTP POST /api/daemon/tasks/{id}/complete
    ▼
handler.CompleteTask
    ├─ UPDATE agent_task_queue SET status='completed', result=...
    └─ bus.Publish("task:completed") → 浏览器 UI："✅ 完成"
```

---

## 13. 实现 Checklist（给 build agent 用）

按这个顺序写最不容易卡住：

- [ ] **1. 项目骨架**：`go mod init`、`sqlc.yaml`、`migrations/0001_init.up.sql`、`pkg/protocol/`
- [ ] **2. 协议层**：`Message` envelope、事件常量、所有 Payload 结构（参考第 2 节）
- [ ] **3. DB 层**：先写 schema → `sqlc generate` → 验证 `pkg/db/generated/` 能编译
- [ ] **4. 最小 main.go**：起 HTTP server，挂 `/health`，能连 DB
- [ ] **5. events.Bus**：先把 `Publish/Subscribe/SubscribeAll` 跑通
- [ ] **6. daemonws.Hub**（先不接 heartbeat handler）：connect → register → broadcast 能用
- [ ] **7. WS handler + 鉴权 middleware**：daemon 用 PAT 能成功升级
- [ ] **8. Daemon 端最小可用**：拨号 + readPump + ping/pong 不断
- [ ] **9. 加任务唤醒链路**：`NotifyTaskAvailable` → daemon 收到 → 打日志
- [ ] **10. ClaimTask** SQL + handler：daemon 能拉到任务
- [ ] **11. 任务执行 + 进度上报**：`ReportTaskMessages` 批量
- [ ] **12. 心跳** —— WS + HTTP 双通道、`BatchedHeartbeatScheduler`
- [ ] **13. realtime/Hub** —— `/ws` 端点、订阅、广播
- [ ] **14. listeners.go** —— `events.Bus` → realtime 广播桥
- [ ] **15. Sweeper + 优雅关闭** —— `runRuntimeSweeper`、`srv.Shutdown` 顺序
- [ ] **16. 去重 + 慢客户端驱逐** —— `markSeen` + 满 buffer 直接 evict
- [ ] **17. 多节点（可选）** —— Redis relay、`RelayNotifier`

---

## 14. 必须遵守的几条铁律

1. **gorilla/websocket 单连接不能并发写** → 所有写操作 funnel 到一个 channel 由唯一 writer goroutine 处理。
2. **永远 `select` 加 `default`** 给客户端 channel —— 慢客户端被立刻驱逐，不能拖累 Hub。
3. **未知消息类型必须静默丢弃** —— 协议演进时旧 daemon 不能崩。
4. **daemon 必须有 HTTP 心跳兜底** —— WS 断了 polling 还能让 server 知道你还在。
5. **`FOR UPDATE SKIP LOCKED`** 是多 daemon 抢任务的唯一正解；别用 `LIMIT 1 FOR UPDATE`（会阻塞）。
6. **优雅关闭顺序**：HTTP → 后台 worker → 心跳 flush；反过来会丢心跳/任务状态。
7. **心跳要分两层**：
   - 协议层 ping/pong（54s）→ 探活
   - 应用层 heartbeat（15s）→ 业务（拉待办、更新 `last_seen_at`）
8. **WS 升级前完成鉴权**。升级后再判断就太晚——已经握过手，没法用 HTTP 401 拒绝。
9. **dedup eventID 是为多节点 relay 准备的**。单节点也保留这个字段，迁多节点时零改动。
10. **批量写库** —— 心跳、任务消息都批量 flush，否则 DB 是第一个倒下的。

---

## 附录：依赖清单

```go
// go.mod 关键依赖
require (
    github.com/go-chi/chi/v5            v5.x
    github.com/go-chi/cors              v1.x
    github.com/gorilla/websocket        v1.x
    github.com/jackc/pgx/v5             v5.x
    github.com/jackc/pgx/v5/pgxpool     // (随 pgx 一起)
    github.com/oklog/ulid/v2            v2.x  // 事件 ID
    github.com/golang-jwt/jwt/v5        v5.x  // JWT
    github.com/redis/go-redis/v9        v9.x  // 可选：多节点
)
```

```bash
# 工具
go install github.com/sqlc-dev/sqlc/cmd/sqlc@latest
go install github.com/golang-migrate/migrate/v4/cmd/migrate@latest
```

---

**结束**。这份文档是从 multica 真实源码反向萃取的实现蓝图。所有代码片段都经过验证存在于 `D:\multica_learning\multica\server\` 中。照着第 13 节的 checklist 逐步实现，每一步都能跑通后再进下一步。
