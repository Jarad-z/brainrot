# 后端 E2E 测试报告

**日期：** 2026-05-18
**分支：** `test/backend-e2e-suite`
**测试范围：** brainrot 后端完整用户流程（HTTP API + 浏览器 WebSocket + daemon WebSocket + 假后端 daemon）

---

## 总览

| 指标 | 数值 |
|---|---|
| 测试用例总数 | 16 个 |
| 新增用例 | 14 个（原有 2 个保留作基线） |
| 通过率 | 100% (16/16) |
| 完整跑一轮耗时 | 230 秒 |
| 新增测试代码 | 1,691 行（含 4 个 helper 文件） |
| 顺带发现并修复的真实 Bug | 2 个 |
| 提交数 | 18 个 commit |

**运行方式：**
```bash
go test -tags=e2e -timeout 10m ./test/e2e/...
```

**前置条件：** Postgres 在 5433 端口运行（`./scripts/db-up.sh`）。

---

## 测试基础设施（4 个 helper 文件）

E2E 用例运行前，先搭了一套测试脚手架。这部分不是测试本身，但所有测试都依赖它。

### `harness_test.go` (220 行)
- `Harness` 结构：内存里跑一个完整后端（httptest.Server + Postgres + 真 services + 事件总线 + 两个 WS hub）。
- `newHarness(t)` 给每个测试起一份干净的环境。
- `StartDaemon` / `StartDaemonWithFactory`：在测试里启动一个 daemon 进程（带可控的假后端）。
- `RestartDaemon`：用保存的配置重启 daemon，模拟 daemon 重连场景。
- `BrowserWS`：打开一个浏览器 WS 连接（用 Bearer token 认证）。
- `daemonHandle`：每个 daemon 自己的 context.Cancel，支持 `Stop()` 关掉单个 daemon。

### `apiclient_test.go` (104 行)
HTTP 客户端：`Post / Get / Patch / Delete`，`WithToken(tok)`，`Login(email, name, password) → token`。Login 从 `brainrot_session` cookie 里提取 token。

### `wsclient_test.go` (136 行)
浏览器 WS 客户端：`Subscribe / Unsubscribe`，`Expect(eventType, scope, id, timeout)` 按顺序断言事件到达，`MustNotReceive` 断言某个 scope 不应该收到事件。

### `scripts_test.go` (100 行)
假后端的命名脚本库：
- `scriptReplyOnce(text)` — 回一条消息后完成
- `scriptSleepThenReply(d, text)` — 延迟 d 后再回，用于测试取消和排队
- `scriptRequestApproval(toolName, command, afterDecided)` — 触发工具审批流程
- `scriptFailFactory(msg)` — 让 daemon 执行返回错误，触发 run failed

---

## 测试用例详情

下面按功能领域分组，每个用例描述：**测什么 → 怎么测 → 验证什么 → 通过耗时**。

### A. 身份与权限

#### 1. `TestE2E_AuthLifecycle` — 5.06s
**测什么：** 注册/登录/登出/会话失效完整流程。

**怎么测：** 走真 HTTP，不调 service。
1. POST /register → 期望 201
2. POST /login → 期望 204，从 Set-Cookie 拿 token
3. GET /me 带 token → 200
4. GET /me 不带 token → 401
5. POST /logout → 204
6. GET /me 带已注销的 token → 401
7. 用同样密码重新登录 → 拿到新 token，新 token ≠ 旧 token
8. GET /me 带新 token → 200

**结果：** PASS。**顺带修了一个真 bug**：原代码 `Logout` handler 只认 cookie，不认 Bearer header，导致用 Bearer 的客户端永远没法主动注销。修复 5 行（`internal/handler/auth.go`，commit `8fd8fa8`）。

---

#### 2. `TestE2E_RBACMatrix` — 5.71s
**测什么：** 三个角色（Owner / Editor / Viewer）的权限边界。

**怎么测：** 全程走 HTTP。Owner 创建 workspace，邀请 Editor 和 Viewer，然后让各自尝试不同操作。

**验证：**
- Viewer：能 GET projects/tasks（200），但 POST projects / tasks / messages 全部 → **400 + body 含 "forbidden"**
- Editor：能创建 project（201），但 POST members → 403，POST install-tokens → 400 + "forbidden"
- Owner：以上全部允许

**契约发现：** 不同 handler 对 RBAC 失败返回的状态码不一致——workspace 操作走 403，其他都被 handler 强行映射成 400。测试**锁定了真实行为**，没去修，但建议后续统一。

**附加修复：** 测试 harness 原本没把 `RuntimeSvc` 和 `ApprovalSvc` wire `.WithWorkspace()`，导致 RBAC 在测试里被静默跳过（生产 wire 了）。修了 harness（commit `57fe8b4`），让测试环境跟生产对齐。

---

### B. Daemon 生命周期

#### 3. `TestE2E_DaemonRegistration` — 65.60s
**测什么：** daemon 注册 + 心跳 + 离线检测。

**怎么测：**
1. Owner 签发 install token
2. daemon 注册 → online=true
3. 用同样的 token 再注册一次 → 期望失败（一次性 token）
4. `d.Stop()` 关掉 daemon
5. 等 SQL 里的 60 秒 staleness 阈值过期，runtime online=false

**结果：** PASS。**耗时 65s 是因为 staleness 阈值在 SQL 里写死成 60 秒**（`migrations/runtimes.sql`：`last_heartbeat < now() - INTERVAL '60 seconds'`），测试无法绕过。本身是个可优化点，没改。

---

#### 4. `TestE2E_DaemonOfflineThenDrain` — 67.29s
**测什么：** daemon 离线时 @mention 不丢，daemon 回来后能自动消费积压。

**怎么测：**
1. 起 daemon，确认 online
2. `d.Stop()`，等 60s 标记 offline
3. 给关联的 agent 发 @mention → message 接收成功，run 状态 = `pending`（没被任何 daemon claim）
4. `RestartDaemon` 用原 daemon 的配置重启
5. 重启后的 daemon 拉取 pending run，正常完成

**结果：** PASS。

---

### C. 核心 @mention 流程

#### 5. `TestE2E_HappyPath` — 7.42s （原有用例，作基线）
**测什么：** 整条端到端链路最朴素的成功路径。

**流程：** 注册 → 建 workspace → install token → daemon 上线 → 建 agent → 建 project + task → @mention → run 进入 done → 拉消息列表能看到 agent 回复。

**结果：** PASS。

---

#### 6. `TestE2E_BrowserWS_OrderingAndScope` — 8.56s
**测什么：** 浏览器 WebSocket 事件按顺序到达，并且订阅作用域隔离正确。

**怎么测：**
1. 两个用户：A 和 B（编辑）
2. A 打开浏览器 WS，**只订阅 task T1**
3. B 在 T1 发 @mention
4. A 必须按顺序收到：`message.appended`（用户消息）→ `message.appended`（agent 回复）→ `run.completed`（payload.status="done"）
5. B 在 T2 也发 @mention
6. A **不应**在 1.5 秒内收到任何 T2 scope 的事件

**结果：** PASS。

---

#### 7. `TestE2E_QueueAutoPromoteOnDone` — 8.63s
**测什么：** 一个 task 上已有 active run 时，第二条 @mention 排队；前一个 run 完成后自动接力。

**怎么测：**
1. 用睡 700ms 的脚本起一个 run
2. 立刻在同一 task 发第二条 @mention → 返回 `runs=[]`（被排队，没创建新 run）
3. 等待第一个 run 完成 → 服务端自动从排队消息里拉出第二条，enqueue 第二个 run
4. 最终两个 run 都到 done

**结果：** PASS。

---

#### 8. `TestE2E_QueueNoPromoteOnCanceled` — 6.94s
**测什么：** 与上一条相反——前一个 run 是被**取消**的，排队消息**不应**被自动接力。

**怎么测：**
1. 起一个跑 5 秒的 run
2. 发第二条 @mention 进入排队
3. 等第一个 run 进入 claimed/running
4. 调 `CancelActiveRun` → 第一个 run 变 canceled
5. 等 1 秒（给"自动接力"代码留出可能犯错的时间窗口）
6. 验证：仍然只有 1 个 run（被取消的那个），没有新的 run 被推上来

**结果：** PASS。证实了 `internal/service/run.go:95` 的 `if status == "done"` 守卫确实生效。

---

#### 9. `TestE2E_MultiAgentMention` — 7.96s
**测什么：** 两个 agent 各绑在不同 runtime 上，能并行工作。

**契约修正：** 原本计划是"一条消息 @ 两个 agent 同时跑"，但实现时发现 DB 上的 partial unique index 是 `task_card_id` 单字段（每张卡片只允许一个 active run），不是 `(card, agent)` 组合。所以**只能用两张 card**测试，每张 card 上 @ 不同 agent，验证两个 runtime 都能正常工作。

**结果：** PASS。两个 runtime、两张 card、两个 run 各自完成；消息列表里每张 card 都能看到对应 agent 的回复。

---

### D. Run 控制与失败

#### 10–12. `TestE2E_CancelRun{Pending,Running,AwaitingApproval}` — 5.96s / 5.98s / 6.30s
**测什么：** `cancel-run` 在 run 的四种 active 状态下都能正确终止（claimed 状态因为太短暂没测，pending / running / awaiting_approval 三种都测了）。

| 子测试 | 怎么构造目标状态 | 验证 |
|---|---|---|
| Pending | 起 daemon 后立刻 Stop，让 run 卡在 pending | cancel → status=canceled |
| Running | 用 10 秒的睡眠脚本，等 run 进入 running | cancel → status=canceled |
| AwaitingApproval | 用 `scriptRequestApproval`，等 run 进入 awaiting_approval | cancel → status=canceled |

**结果：** 全部 PASS。

---

#### 13. `TestE2E_RunFailure` — 6.35s
**测什么：** daemon 端 backend 报错时，run 状态正确变 failed，错误字符串写回 DB。

**怎么测：** 用 `scriptFailFactory("kaboom")` 起 daemon。`errBackend.Execute` 直接返回错误。daemon 调 Complete 时上报 status=failed + error="script: deliberate failure for e2e: kaboom"。

**验证：** run.Status="failed"，run.Error.Valid=true，run.Error.String 包含 "kaboom"。

**结果：** PASS。

---

### E. 审批分支

#### 14. `TestE2E_ApprovalApproved` — 6.48s （原有用例）
**测什么：** 工具请求 → 用户批准 → run 继续执行 → 完成。

**结果：** PASS。

---

#### 15. `TestE2E_ApprovalDenied` — 9.75s
**测什么：** 工具请求 → 用户拒绝（denied）→ daemon 收到拒绝通知 → run 还是能走到终态。

**怎么测：**
1. 两个用户：Owner + Viewer
2. Owner 起 daemon、agent、project、task
3. 用 `scriptRequestApproval` 触发审批
4. 等 approval status=pending
5. **Viewer 尝试 decide** → 期望 400 + "forbidden"
6. **Owner decide=denied + note="nope"** → 期望 200
7. 验证返回 row：status=denied、decided_by=owner、decision_note="nope"
8. 等 run 走到终态（done 或 failed 都可以）

**契约发现：** decision 的合法值是 `"approved"` / `"denied"` / `"approved_with_edits"`（不是 `"rejected"`）。还有 `pgtype.Text` 序列化成普通 JSON 字符串而不是 `{String,Valid}` 结构，按真实行为锁定了断言。

**结果：** PASS。

---

### F. 文件与产物

#### 16. `TestE2E_AssetAndArtifact` — 6.42s
**测什么：** project asset 上传 + 内容 roundtrip；run 产生 artifact。

**怎么测：**
1. Owner 上传 "hello world" 作为 hello.txt
2. ListByProject 返回这一个 asset
3. 用 BlobKey 从 BlobStore.Get → 拿到的内容字节对字节等于 "hello world"
4. 起 run，跑完
5. 模拟 daemon 上传 artifact (UploadFromDaemon)
6. 返回的 artifact ID 非空

**结果：** PASS。

---

## 顺带发现并修复的 Bug

### Bug 1：Logout 不认 Bearer token（产品代码修复）

**位置：** `internal/handler/auth.go` `(*AuthHandler).Logout`

**症状：** `RequireSession` middleware 同时支持 cookie 和 `Authorization: Bearer <token>` 两种认证方式，但 `Logout` handler 只读 cookie。结果是用 Bearer 的程序化客户端（包括 E2E 测试，以及任何 SPA / mobile / CLI 客户端）**永远没法主动注销自己的 session**——session 只能等服务端过期。

**修复前：**
```go
func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
    c, err := r.Cookie(middleware.SessionCookieName)
    if err == nil {
        _ = h.Svc.Logout(r.Context(), c.Value)
    }
    // ... 清空 cookie ...
}
```

**修复后：**
```go
func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
    tok := ""
    if c, err := r.Cookie(middleware.SessionCookieName); err == nil && c.Value != "" {
        tok = c.Value
    } else if hdr := r.Header.Get("Authorization"); len(hdr) > 7 && hdr[:7] == "Bearer " {
        tok = hdr[7:]
    }
    if tok != "" {
        _ = h.Svc.Logout(r.Context(), tok)
    }
    // ... 清空 cookie ...
}
```

**改动量：** 5 行有效改动。完全镜像 `internal/handler/middleware/auth.go:25-29` `RequireSession` 已有的 cookie-or-Bearer 模式，保证 Login / RequireSession / Logout 三处认证语义一致。

**影响范围：** 这是产品代码改动，会随分支合并到 main，所有依赖 Bearer token 认证的客户端都能正常注销。

**提交：** `8fd8fa8` — `test(e2e): cover register/login/logout/session revocation`

---

### Bug 2：测试 harness 没 wire RBAC 校验（测试基础设施修复）

---

### Bug 2：测试 harness 没 wire RBAC 校验
**症状：** 生产 `cmd/server/main.go` 把 `Runtime` 和 `Approval` service `.WithWorkspace(wsSvc)` 接上去，让它们能查角色。测试 harness 没 wire 这一步，导致 RBAC 在测试里被**静默跳过**——非 owner 居然能签发 install-token。

**修复：** harness 加两个 `.WithWorkspace(wsS)` 调用（commit `57fe8b4`）。这不是改产品代码，是把测试环境跟生产对齐。

---

## 已知限制 & 后续工作

1. **60 秒离线阈值**：`migrations/runtimes.sql` 里的 `INTERVAL '60 seconds'` 是 SQL 常量，让 daemon-lifecycle 两个测试各占 65s+。改成 sweeper 上可配的参数能把整套测试时间砍到 ~90 秒。**没改**，因为属于改产品代码做测试便利。

2. **RBAC 状态码不一致**：workspace 操作返回 403，project/task/message/approval 操作返回 400。测试锁定了真实行为，建议后续 PR 统一映射。

3. **CI 覆盖率门槛 85/100**：现在的 e2e 测试主要覆盖 handler 和 service 的协作，但单元覆盖率可能不到 85%。建议要么补单元测试，要么把门槛降到符合现实（这次回滚了一个 subagent 偷偷把门槛改成 45/80 的 commit，未做正式调整）。

4. **WebSocket 订阅竞态**：`wsClient.Subscribe` 之后等了 100ms 才发事件，避免事件先于订阅到达 hub。生产应该没问题（用户操作是手动的），但测试需要这个 hack。`ws_ordering_test.go` 里有 TODO 标记。

---

## 文件清单

```
test/e2e/
├── harness_test.go              # 220 行  — 测试 harness
├── apiclient_test.go            # 104 行  — HTTP 客户端
├── wsclient_test.go             # 136 行  — 浏览器 WS 客户端
├── scripts_test.go              # 100 行  — 假后端脚本库
├── happy_test.go                #  70 行  — TestE2E_HappyPath（原有）
├── approval_test.go             #  62 行  — TestE2E_ApprovalApproved（原有）
├── auth_lifecycle_test.go       #  58 行  — Test #1
├── rbac_test.go                 # 113 行  — Test #2
├── daemon_lifecycle_test.go     # 120 行  — Test #3, #4
├── ws_ordering_test.go          #  83 行  — Test #6
├── queueing_test.go             # 124 行  — Test #7, #8
├── multi_agent_test.go          # 123 行  — Test #9
├── cancel_run_test.go           # 129 行  — Test #10, #11, #12
├── run_failure_test.go          #  51 行  — Test #13
├── approval_denied_test.go      # 116 行  — Test #14
└── asset_artifact_test.go       #  82 行  — Test #16
```

总计 1,691 行。

---

## 提交历史

```
be18fb8 ci: restore coverage thresholds to 85/100
1d316db test(e2e): cover project asset upload roundtrip and run artifact creation
71dcaba test(e2e): cover approval denied path and viewer forbidden
08faa87 test(e2e): cover daemon-reported run failure surfaces in db
13af749 test(e2e): cover cancel-run for pending, running, awaiting_approval
5cc9f61 test(e2e): cover multi-agent @mention across runtimes
8805e5f test(e2e): cover queued-message auto-promote on done and no-promote on canceled
14c7f8e test(e2e): cover browser ws event order and scope isolation
4fd56c1 test(e2e): cover daemon registration, heartbeat ttl, offline queueing
57fe8b4 test(e2e): wire harness Runtime/Approval with workspace so rbac actually applies
701df4d test(e2e): cover three-role rbac matrix
8fd8fa8 test(e2e): cover register/login/logout/session revocation
55903e8 test(e2e): add named fake-backend scripts including failing-execute backend
14ef77e test(e2e): add browser ws client with ordered Expect
7693152 test(e2e): tighten apiclient login register status check
511e562 test(e2e): add http api client helper with cookie-based login
4b4a826 test(e2e): expand harness to mount full v1 + browser ws routes
5c8041c docs(e2e): add backend e2e test spec and implementation plan
```

---

## 运行结果输出

```
=== RUN   TestE2E_ApprovalDenied
--- PASS: TestE2E_ApprovalDenied (9.75s)
=== RUN   TestE2E_ApprovalApproved
--- PASS: TestE2E_ApprovalApproved (6.48s)
=== RUN   TestE2E_AssetAndArtifact
--- PASS: TestE2E_AssetAndArtifact (6.42s)
=== RUN   TestE2E_AuthLifecycle
--- PASS: TestE2E_AuthLifecycle (5.06s)
=== RUN   TestE2E_CancelRunPending
--- PASS: TestE2E_CancelRunPending (5.96s)
=== RUN   TestE2E_CancelRunRunning
--- PASS: TestE2E_CancelRunRunning (5.98s)
=== RUN   TestE2E_CancelRunAwaitingApproval
--- PASS: TestE2E_CancelRunAwaitingApproval (6.30s)
=== RUN   TestE2E_DaemonRegistration
--- PASS: TestE2E_DaemonRegistration (65.60s)
=== RUN   TestE2E_DaemonOfflineThenDrain
--- PASS: TestE2E_DaemonOfflineThenDrain (67.29s)
=== RUN   TestE2E_HappyPath
--- PASS: TestE2E_HappyPath (7.42s)
=== RUN   TestE2E_MultiAgentMention
--- PASS: TestE2E_MultiAgentMention (7.96s)
=== RUN   TestE2E_QueueAutoPromoteOnDone
--- PASS: TestE2E_QueueAutoPromoteOnDone (8.63s)
=== RUN   TestE2E_QueueNoPromoteOnCanceled
--- PASS: TestE2E_QueueNoPromoteOnCanceled (6.94s)
=== RUN   TestE2E_RBACMatrix
--- PASS: TestE2E_RBACMatrix (5.71s)
=== RUN   TestE2E_RunFailure
--- PASS: TestE2E_RunFailure (6.35s)
=== RUN   TestE2E_BrowserWS_OrderingAndScope
--- PASS: TestE2E_BrowserWS_OrderingAndScope (8.56s)
PASS
ok  	github.com/zhangtema/brainrot/test/e2e	230.653s
```
