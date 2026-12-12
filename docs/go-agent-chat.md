# 可选 Agent 的 Go 会话与命令审批

此项跟踪 [#105](https://github.com/Yui100901/veyops/issues/105)。独立运行用 `veyops serve --standalone`。分域验证时同时设置 `GO_CONTROL_MODULES=agent-providers,agent-policies,agent-chat`。三个模块使用同一数据库、登录会话和凭据库。切换前应处理已有待办，禁止让两套应用同时处理同一会话。

## 数据与执行边界

| 持久化对象 | 负责写入的入口 | 核查点 |
| --- | --- | --- |
| `ai_providers` 及关联凭据 | Go 的供应商管理 | 只使用启用的连接，API Key 由 Go 解密和发送 |
| `ai_permission_policies` | Go 的策略管理 | 管理员修改策略，提案按当前角色、项目、服务器、会话和拒绝规则复核 |
| `ai_conversations`、`ai_messages` | Go 会话、对话与工具回执 | 首条消息先落库，按会话租约串行处理，模型应答与工具结果带权限摘要 |
| `ai_action_proposals` | Go 命令提案、审批和拒绝 | 当前命令只产生待确认提案。审批的任务、审计、提案状态和会话回执在同一个事务提交 |
| `system_settings` 中的会话租约 | Go 对话 | 轮次上限 6 分钟，租约每 30 秒续期，进程退出或失租后不能提交迟到的答复 |

Go 与可选的 `apps/agent/dist/worker.js` 使用 stdio 协议 v2，工具请求先取得短期授权。只允许约定的模型选项。供应商 URL、Authorization、原始响应中的推理信息和环境变量中的数据库、主密钥留在 Go 端。HTTP 不跟随重定向。协议不匹配、模型超时、Node 缺失或 `VEYOPS_AI_AGENT_ENABLED=false` 时，聊天报错并保留已有回执。人工操作使用独立入口。

## 使用与恢复

- 当前可以列出授权范围内的项目、仓库、服务、环境、产物定义、变量集合名称、已发布执行流、服务器、任务和运维方案摘要。模型上下文最多使用 20 条最近的已完成请求和授权回复。工具输出只包含选定字段。
- 只读会话不提供命令提案。确认和完全控制会话中的 `execute_command` 均须本人审批。运维目标页的服务器选择是上限。命令预览保留完整命令和目标名称、地址。15 分钟内在会话卡片确认或拒绝。审批请求不能修改命令、目标或凭据。
- 断线时按原 `runId` 找回已登记的轮次。调模型失败且没有发起工具时可以沿用原请求重试。已经开始工具调用的轮次只能对账。每个工具回执绑定轮次、工具调用标识和参数摘要。重复审批返回原任务。审批前策略、关注资源、目标或 SSH 凭据发生变化时重新生成提案。
- 当前独立入口不接受无绑定摘要的旧提案。图提案、源码修改、安装组件、故障修复和自动写入仍需独立的权限和恢复验收。路由已注册不能替代这些场景的签收。

## 本地验证

构建 Web 与可选 Agent 后设置 `VEYOPS_TEST_AGENT_ENTRY` 为编译后的 worker.js 的绝对路径，设置 `VEYOPS_TEST_POSTGRES_URL` 指向测试库。运行 `go test -race ./internal/control ./internal/agentreceipt -run 'TestAgent|TestControl|TestReceipt'`。审批测试使用本地模型替身与真实 Node 进程，注入审计错误再并发确认同一提案，不执行远程命令。

浏览器验收在 `VEYOPS_AGENT_GO_BINARY`、`VEYOPS_CHROMIUM_EXECUTABLE` 和 `VEYOPS_PLAYWRIGHT_MODULE` 指向构建产物和浏览器后执行 `node tools/go-wave7/agent-turn-browser.cjs --standalone`。它启动独立 Go 和临时 SQLite，验证刷新找回、工具中断、重试和会话删除。
