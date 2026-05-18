# per-(card, agent) workdir 实施测试报告

**日期：** 2026-05-18
**实施分支：** `worktree-per-card-workdir`
**对应 plan：** [`docs/superpowers/plans/2026-05-18-per-card-workdir.md`](docs/superpowers/plans/2026-05-18-per-card-workdir.md)
**对应 spec：** [`docs/per-card-workdir-proposal.md`](docs/per-card-workdir-proposal.md)
**Worktree 路径：** `D:\brainrot\.claude\worktrees\per-card-workdir`

---

## 0. 摘要

| 项目 | 数量 |
|---|---|
| 提交数（base→HEAD） | 9 |
| 单元测试包数 | 8 |
| 单元测试新增用例 | 7 |
| E2E 用例总数 | 19 |
| **通过率（单元）** | **100%（全部 8 个包 ok）** |
| **通过率（E2E，顺序运行）** | **100%（19/19 PASS）** |
| **回归问题** | 1 个，发现并已修复（详见 §6） |

---

## 1. 测试范围

### 1.1 单元测试
```bash
go test -count=1 ./...
```

### 1.2 E2E 测试（带 `-tags=e2e` 编译，testcontainers 起 Postgres 17）
```bash
go test -tags=e2e -timeout 15m -count=1 -p 1 ./test/e2e/...
```

注：必须用 `-p 1` 顺序运行。并行执行时 Docker 会因为同时拉起多个 Postgres 容器导致部分测试 60s 超时（已确认是 Docker 资源竞争，非代码问题，所有失败的用例单独跑都通过）。

### 1.3 新增测试用例

| 用例 | 文件 | 验证点 |
|---|---|---|
| `TestTaskHasAgentID` | `internal/daemon/backend/backend_test.go` | `backend.Task.AgentID` 字段存在 |
| `TestPrepareWorkdir_PathIsCardSlashAgent` | `internal/daemon/workdir_test.go` | 路径形态是 `<root>/<cardShort>/<agentShort>/workdir` |
| `TestPrepareWorkdir_ReusesSameDirAcrossRuns` | 同上 | 同 (card, agent) 跨 run 复用目录，跨 run 文件持久 |
| `TestPrepareWorkdir_InputsAlwaysFresh` | 同上 | `inputs/` 每次 run 都被清空重建 |
| `TestPrepareWorkdir_LockBlocksConcurrent` | 同上 | 文件锁阻塞并发；释放后第二次能拿到（带 retry 语义） |
| `TestScanNewFiles_OnlyDiffSinceSnapshot` | 同上 | snapshot diff 只收本次 run 新增/修改的文件 |
| `TestScanNewFiles_SkipsClaudeHomeAndDotFiles` | 同上 | `.claude_home/`、`.brainrot_lock`、根目录 dotfile 不被当成 artifact |
| `TestGC_RemovesOldCardAgentDirs` | 同上 | GC 处理新的 (card, agent) 二层布局，保留最近 50 个 |
| `TestE2E_WorkdirPathPerCardAgent` | `test/e2e/session_persistence_test.go` | E2E 跑两轮，验证 `<root>/<cardShort>/<agentShort>/workdir` 复用 |

---

## 2. 单元测试结果

| Package | 结果 | 用时 | 备注 |
|---|---|---|---|
| `./internal/auth` | ✅ PASS | 1.975s | — |
| `./internal/blob` | ✅ PASS | 0.636s | — |
| `./internal/daemon` | ✅ PASS | 1.292s | 含本次新增 8 个 workdir/GC 用例 |
| `./internal/daemon/backend` | ✅ PASS | 0.493s | 含本次新增 AgentID 字段用例 |
| `./internal/daemon/backend/claude` | ✅ PASS | 0.690s | — |
| `./internal/daemon/backend/fake` | ✅ PASS | 0.712s | — |
| `./internal/events` | ✅ PASS | 0.658s | — |
| `./internal/service` | ✅ PASS | 0.714s | — |

无失败，无 skip。

---

## 3. E2E 测试结果（19 个全部 PASS）

| Test | 结果 | 用时 | 关注点 |
|---|---|---|---|
| TestE2E_HappyPath | ✅ PASS | 6.45s | 基础流程未坏 |
| **TestE2E_WorkdirPathPerCardAgent** | ✅ PASS | 7.03s | **本次新增的关键验收测试** |
| TestE2E_AssetAndArtifact | ✅ PASS | 6.33s | artifact 收集未回归（新 snapshot diff 工作正常） |
| TestE2E_AuthLifecycle | ✅ PASS | 5.12s | — |
| TestE2E_RBACMatrix | ✅ PASS | 5.59s | — |
| TestE2E_MultiAgentMention | ✅ PASS | 6.56s | 多 agent 隔离未坏 |
| **TestE2E_CancelClearsQueuedMessages** | ✅ PASS | 13.75s | **本次回归 + 修复的测试**（详见 §6） |
| **TestE2E_CancelClearsMultipleQueuedMessages** | ✅ PASS | 14.73s | 同上 |
| TestE2E_CancelRunPending | ✅ PASS | 5.61s | — |
| TestE2E_CancelRunRunning | ✅ PASS | 5.80s | — |
| TestE2E_CancelRunAwaitingApproval | ✅ PASS | 6.14s | — |
| TestE2E_QueueAutoPromoteOnDone | ✅ PASS | 8.46s | promoteQueued 仍正常 |
| TestE2E_QueueNoPromoteOnCanceled | ✅ PASS | 6.40s | — |
| TestE2E_ApprovalApproved | ✅ PASS | 6.53s | — |
| TestE2E_ApprovalDenied | ✅ PASS | 8.06s | — |
| TestE2E_RunFailure | ✅ PASS | 7.00s | — |
| TestE2E_BrowserWS_OrderingAndScope | ✅ PASS | 8.18s | WS ordering 未坏 |
| TestE2E_DaemonRegistration | ✅ PASS | 67.75s | 慢测试，含 daemon 注册流程 |
| TestE2E_DaemonOfflineThenDrain | ✅ PASS | 69.58s | 慢测试 |

E2E 总耗时：**265s**（顺序运行）。

---

## 4. P0 验证结果

按用户决策跳过了 Task 0（"已接受 spec 的前提"）。`--resume` 行为日志埋点未加，所以**没有直接证据**证明改造后 Claude CLI 的 `actual_session_id` 等于 `requested_session_id`。

间接验证：
- `TestE2E_WorkdirPathPerCardAgent` 跑两轮同 `(card, agent)`，确认两次 run 落在同一个磁盘路径
- 路径稳定意味着 Claude CLI 在两次 run 之间能在 `~/.claude/projects/<encoded-cwd>/` 找到同样的 jsonl —— 符合 spec §1.2 给出的 resume 工作前提

**建议：** 部署到 staging 后，第一时间在 daemon 日志里加一个临时的 `--resume` requested vs actual 对比日志（Task 0 的 5 分钟实测），最终关闭闭环。

---

## 5. 关键技术决策（实施过程中确认）

| 决策 | 依据 |
|---|---|
| `prepareWorkdir` 保留 `runID` 参数 | 路径不用，但日志/错误信息需要（"run X failed on (card Y, agent Z)"） |
| `inputs/` 每次 run 都清空 | spec §3.1 明确语义 |
| `scanNewFiles` 改成"白名单 + snapshot diff" | spec §3.2 推荐方案 A；同时显式 skip `.claude_home/`、`.brainrot_lock`、根 dotfile |
| `scanNewFiles` 改 `!mtime.Equal()` 而非 `mtime.After()` | code review 反馈，应对 NTFS 同 tick 写入 |
| 跨平台文件锁 | Unix flock，Windows `CreateFile` 独占 + `LockFileEx` 双保险 |
| `acquireWorkdirLock` 带 10s retry | §6 发现的 cancel race 的根本修复 |
| `seedIsolatedHome` 不动 `.claude/projects/` | spec §3.3；只更新注释把意图明示 |
| `workdir_gc` 保持 2 层扫描（旧路径已经 2 层） | 路径形态结构一致，旧 GC 自然兼容；只改注释和加 empty-card 修剪 |
| GC 中 DB 存活性扫描 | 列为 follow-up，本次不实现（避免跨服务改 API） |
| 迁移脚本带确认提示 | code review 反馈，避免误删 |

---

## 6. 实施过程中发现并修复的回归

**问题：** 第一轮跑全 e2e 时，`TestE2E_CancelClearsQueuedMessages` 和 `TestE2E_CancelClearsMultipleQueuedMessages` 失败。

**根因：** server 端的 cancel 流程：
1. `CancelActiveRun` 在 DB 把 run 标记为 `canceled`、清掉 queued 消息（事务内）→ 返回
2. 服务端通过 WS 通知 daemon `task_cancel`
3. 测试看到 DB status=canceled → 立即发起 mention #3 → 服务端开启 run_2
4. **此时 daemon 上 run_1 的 `handleTask` 还没退出**（还在 `b.Execute` → `scanNewFiles` → `Complete` → defer 释放锁 这条链路上）
5. daemon 轮询拿到 run_2 → `prepareWorkdir` → **锁还被 run_1 占着** → fail

baseline（base commit）通过是因为旧实现 per-run workdir 各自独立，永远不会撞锁。

**修复（commit `d161c26`）：**

1. `runner.go`：把 `releaseWorkdirLock(wd)` 从 defer 改成在 `Complete()` 之前显式调用。defer 改成 `if !lockReleased { release }` 作为 panic 兜底。
2. `workdir.go`：`acquireWorkdirLock` 带 10s retry + 100ms backoff。即使有上游已经发了 Complete 但 daemon 还在 unwinding 的小窗口，下一个 run 也能等到锁释放。
3. `workdir_test.go`：`TestPrepareWorkdir_LockBlocksConcurrent` 改写成在 goroutine 里测 retry 语义。

修复后两个 cancel 用例稳定通过（13.75s / 14.73s）。

---

## 7. 已知遗留 / Follow-up

1. **`workdir_gc` 还没接 DB 存活性扫描**：spec §3.5 提到 workspace/card/agent 删除时应级联清理 workdir。当前只靠 LRU + retention 兜底。需要 server 加 endpoint 或 WS 通知。
2. **真 Claude CLI 集成测试未做**：Task 8.4（build tag `claudecli`）跳过。需要环境装好 claude CLI + 凭证后单独跑。
3. **P0 实测日志没加**：spec §0 建议的"一行 init 日志对比 requested vs actual session_id" 没埋。建议部署后第一时间加。
4. **agent runtime 改绑时清 workdir**：spec §3.5 表格里"agent 绑定的 runtime 改了"这一行的清理逻辑没实现，需要 server 主动发通知。
5. **gopls `unusedparams` 提示**：`shouldSkipForArtifacts` 的 `info` 参数静态未使用，但保留它以保持与 `filepath.WalkFunc` 的形态一致，便于未来扩展。
6. **Windows 反病毒锁定**：理论风险，未在开发机观察到。如果生产看到锁失败，可能要把 lock 文件路径放到反病毒白名单里。

---

## 8. 回归风险评估

| 风险点 | 状态 |
|---|---|
| Windows 文件锁 vs 反病毒 | 开发机未观察到，部署后监控 |
| `.claude_home/` 跨 run 残留导致 artifact 误传 | `TestScanNewFiles_SkipsClaudeHomeAndDotFiles` 已覆盖 |
| 旧 session_id 在新 layout 下找不到 → 首次 resume 失败 | 预期行为，迁移脚本可选清 DB session_id |
| 旧 daemon 升级未跑迁移脚本 → 磁盘双占用 | 已在迁移脚本头注释说明，GC 最终会清理旧 run 目录 |
| Cancel race 复发 | 已加 10s lock retry 兜底 + e2e 覆盖 |
| Cancel race 在 retry 窗口外（>10s）依然失败 | 极端场景，需要监控 prepareWorkdir 失败率作为信号 |

---

## 9. 提交记录

```
d161c26 fix(daemon): handle lock-release vs server-side cancel race
800bffc fix(daemon,scripts): address code review feedback
681b05c test(e2e): verify per-(card, agent) workdir path layout
8ca9d61 chore: one-shot migration script for per-(card, agent) workdir
248d812 feat(daemon): workdir GC explicitly handles (card, agent) layout
fbffa0f docs(daemon): clarify why seedIsolatedHome skips .claude/projects/
429d129 refactor(daemon): scanNewFiles uses snapshot diff with artifact whitelist
1d25706 feat(daemon): per-(card, agent) workdir with cross-platform file lock
c82eb9c feat(daemon): add AgentID field to backend.Task
```

---

## 10. 验收建议

- [ ] 合到 main 前再跑一次完整 e2e（`-p 1`，顺序），确认没有跨提交退化
- [ ] 部署 staging 后第一时间加 §4 的实测日志，确认 `--resume` 真生效
- [ ] 部署前在 staging 跑一次迁移脚本 dry run（不传 `--yes`），确认提示符工作正常
- [ ] 部署后 24h 观察 daemon 日志里的 `workdir busy ... after 10s` 是否出现 —— 出现说明 retry 窗口可能要调长，或者并发模型有别的问题
- [ ] 高频对话场景观察连续 3+ 次 run 的 daemon 日志，确认 `actual_session_id` 在第二次起稳定
