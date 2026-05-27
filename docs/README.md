# brainrot 文档索引

## Daemon 派单 & Claude Code 集成（2026-05-18 系列）

这组文档围绕 daemon 如何派单、Claude CLI 如何被驱动、以及由此发现的两个改进方向。建议按下面顺序读。

| # | 文档 | 类型 | 一句话 |
|---|---|---|---|
| 1 | [daemon-dispatch-walkthrough.md](./daemon-dispatch-walkthrough.md) | 现状说明 | install token、runtime 注册、agent↔daemon 绑定、claim 流程、WS 门铃、AgentSnapshot 的完整链路 |
| 2 | [prompt-redundancy-tradeoffs.md](./prompt-redundancy-tradeoffs.md) | 现状分析 + 待决策 | stdin 拼完整 prompt 跟 `--resume` 的冗余；查证官方文档后发现 `--resume` 在 brainrot 当前架构下根本没工作过 |
| 3 | [per-card-workdir-proposal.md](./per-card-workdir-proposal.md) | 修改提案 | 把 workdir 隔离粒度从 per-run 改成 per-(card, agent)，让 `--resume` 真正生效 |
| 4 | [agent-instructions-and-skills-proposal.md](./agent-instructions-and-skills-proposal.md) | 修改提案 | 方案 A 用 `instructions` 当 CLAUDE.md（零代码）+ 方案 B 给 agent 表加 `skills` JSONB 字段 |

**阅读路径：**
- 想了解架构 → 1
- 想知道有哪些待决策的优化 → 2
- 想推进 session 复用 → 1 → 2 → 3
- 想给 agent 加长期能力（CLAUDE.md / skills）→ 4
- 想推 4 里方案 B 的"agent 自己写 CLAUDE.md"扩展玩法 → 4 → 3

---

## 其它现有文档

### 架构和参考
- [ARCHITECTURE.md](./ARCHITECTURE.md) — 系统整体架构
- [API.md](./API.md) — HTTP API 参考
- [../../frontend/docs/FRONTEND.md](../../frontend/docs/FRONTEND.md) — 前端说明（单一权威源，只在前端目录）
- [backend&daemon_design-reference.md](./backend&daemon_design-reference.md) — 后端 + daemon 设计参考
- [daemon_and_agent_spawn_design-reference.md](./daemon_and_agent_spawn_design-reference.md) — daemon 和 agent spawn 设计参考
- [database_schema_design-reference.md](./database_schema_design-reference.md) — 数据库 schema 设计参考

### 测试 & 工作流
- [E2E_TEST_REPORT.md](./E2E_TEST_REPORT.md) — 后端 E2E 测试报告（16 用例 + 2 个顺带修复的 bug）
- [multi-claude-workflow.md](./multi-claude-workflow.md) — 多 Claude 协作工作流
- [smoke-tests/](./smoke-tests/) — Smoke 测试

### Superpowers
- [superpowers/specs/](./superpowers/specs/) — 设计 spec
- [superpowers/plans/](./superpowers/plans/) — 实施计划
