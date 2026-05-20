# Agent `instructions` 字段使用指南

## 是什么

`instructions` 是 agent 维度的**长期指令**，等价于 Claude Code 的 `CLAUDE.md`。
daemon 在每次该 agent 处理消息时把它拼进 Claude CLI 的 system prompt（当前实现：
stdin 拼接，见 `internal/daemon/backend/claude/claude.go` 的 `buildPrompt`）。

## 写什么

- **代码规范**：缩进、命名、错误处理、提交流程
- **项目结构**：关键目录、模块边界、入口文件
- **agent 人设**：语气（terse / verbose）、回答语言、领域偏好
- **常用命令**：构建、测试、部署的标准命令片段

> 一句话：把你每次都想对该 agent 重复说的话写在这里。

## 长度上限

| 阈值      | 行为                                                              |
| --------- | ----------------------------------------------------------------- |
| **8 KB**  | 软警告：保存成功，但 API 响应里 `instructions_bytes >= 8192`，前端可渲染黄色 banner |
| **32 KB** | 硬上限：保存被拒绝，返回 400，错误信息形如 `内容过长 N 字节，上限 32768 字节` |

字节数是 `len(instructions)`（UTF-8 字节）。每次 run 都会消费同等量级的输入 token，
所以建议尽量精简——它每次都会被算进 prompt 成本。

## 快照语义（重要）

`instructions` 改动**不影响在飞的 run**。每次入队 run 时，agent 当时的完整配置
（含 `instructions`）会被冻结进 `agent_snapshot`，run 跑完之前不再读 agent 表。

含义：

- 改 instructions 后，**新发起的消息**才会用新版本
- 已经在跑的 run 用的是发起时刻的快照
- 想让旧 run 立即生效，必须取消并重发

## 文案常量（zh-CN，前端用）

```
placeholder: 类似 CLAUDE.md 的项目长期指令——代码规范 / 项目结构 / agent 人设。每次该 agent 处理消息时都会作为 system prompt 一部分注入。
help:        这段内容会随每次 run 冻结进 agent_snapshot，对已入队的 run 不生效。
warn (≥8KB): 内容较长（{N} 字节）。每次 run 都会消费同等量级的输入 token，建议精简。
error (>32KB): 内容超过 32 KB 上限，无法保存。
```

## API 形态

- `POST /api/workspaces/:ws_id/agents` 和 `PATCH /api/agents/:agent_id` 接收
  `instructions: string`
- 响应 `AgentView` 多了 `instructions_bytes: int`（即 `len(instructions)`）
- 超长返回 400，body 是错误文本
