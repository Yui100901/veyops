# 第三批 Go 迁移：内嵌 Worker、命令和配置文件执行

本批从第二批合并点 `1c9a9ce` 开发，评审目标为 `migration/go-core`。当前可以在独立演练数据库上，由原有 React 页面提交工作，Go 在同一个 `veyops serve` 进程中消费任务。数据库仍使用原有任务表、目标表、步骤表和磁盘日志格式。

## 所有权与入口

| 功能 | 本批入口及责任 |
| --- | --- |
| 领取、续租、取消、回收、排空 | `internal/taskworker/host.go` 和 `queue.go`。只领取已到期可运行的人工 COMMAND、OPERATION_PLAN、CONFIG_FILE。调度来源、执行图、带运行环境的快照及 AI 修复交给原执行器。 |
| 主机队列 | `targets.go` 对任务和执行图使用相同的排队时间、服务器锁、容量设置。领取时先检查可用目标，执行前在事务内再次检查。每进程最多同时占用 32 个目标额度，同一服务器 4 个，其中配置文件最多 2 个。数据库主机容量更小时以其为准。 |
| 命令与运维方案 | 人工选择、模板、参数渲染、方案版本和失败目标选择仍从 Nest 提交。Go 读取已经冻结的命令或条件图。条件图按每台主机单独解析 OS、包管理器和默认分支。并行模式允许其他目标继续，显式顺序模式支持首错停止。批量命令的确认编号同时绑定操作者、输入和目标快照；同一确认可安全重送。 |
| SSH、交互、SFTP、本机进程 | `internal/transport` 封装指纹检查、认证、取消及 SFTP 工作区操作。Go 命令执行器在握手后重查凭据和任务租约。交互输入由 `POST /api/v1/commands/{taskId}/input` 校验操作者、当前正在运行的目标和队列容量，使用目标 ID 作为加密关联数据。领取输入时先事务出队，再向 SSH 通道写入。Linux 下受控本机进程按进程组取消，PostgreSQL 备份工具已经使用该适配器。 |
| 日志 | `GO_CONTROL_MODULES=task-logs` 开启任务日志、单目标日志及 SSE。游标为字节偏移，`Last-Event-ID` 优先；跨 256 KiB 的中文按完整字符读取。每次流式读取重新校验登录状态，慢客户端有独立写超时。清理器按已删除的终态任务和原生成路径回收相应日志。 |
| 文件分发与恢复 | 文件差异预览、确认名单、重试预览及发起恢复由 Nest 提供。Go 执行已确认的单目标写入与恢复，通过私有 stdin/stdout 使用与 Nest 共用的 `internal/configfile/agent.py`。它在目标机核对路径、文件身份和旧内容，保留原有暂存、原子替换和恢复凭据。Go 在数据库事务中写入结果和审计，结果页按当前角色返回可恢复、可重试标记。 |
| SFTP 使用范围 | 用于受信管理员控制的工作区，支持限量读取和新文件发布，拒绝越界、非规范父目录和覆盖已有对象。没有 hardlink 扩展的服务端会使新文件发布失败。配置文件原位更新仍走带备份和冲突检测的专用协议。 |

## 从演练库启动

1. 在 SQLite 副本或独立 PostgreSQL schema 上启动迁移版 Nest API，设置 `WORKER_ENABLED=false`、`TASK_EXECUTOR=go`。API 仍负责未迁移路由。停掉该数据库原有的独立 TS Worker。演练期间，定时触发、执行图及其他未接管类型会等待。
2. 使用同一 `DATABASE_CLIENT`、`DATABASE_PATH` 或 `DATABASE_URL`、`DATA_DIR`、`ENCRYPTION_KEY`，执行 `veyops migrate`。Nest 与 Go 必须看到同一份任务日志目录。生产模式需要配置原安装密钥。
3. 启动 Go 网关。`GO_WORKER_MAX_JOBS` 是此进程能同时处理的任务数，缺省读取 `WORKER_CONCURRENCY`，两者都未设置时取 4。每项任务设计的目标并发度继续生效。

```sh
TASK_EXECUTOR=go WORKER_ENABLED=true GO_WORKER_MAX_JOBS=4 \
  GO_CONTROL_MODULES=task-logs,command-input,config-file-results \
  TS_UPSTREAM=http://127.0.0.1:3001 PORT=3000 veyops serve
```

4. 请求 `GET /readyz/worker`，确认 `ready`、`active`、`pending`、`draining` 和最近领取时间。积压数量仅统计本 Worker 识别的快照，定时刷新。SQLite 检测到其他仍有效的 Worker 所有者时启动失败。只读影子网关应使用 `WORKER_ENABLED=false`。
5. 分别从批量命令、交互命令、运维方案和配置文件对比页面发起一次操作。在任务详情核对逐目标状态、退出码、日志游标及审计。手工移除或变更凭据后重新预览目标。

## 中断、重启与回切

- 任务意图在发送任何业务命令前持久化，阶段回执按任务 ID、owner、attempt 和未到期的租约提交。浏览器断连仅停止订阅。
- SIGTERM 停止领取新任务，已领取任务在 15 秒排空期内继续执行和续租。强制停止后的无回执命令需要核查。SIGKILL 后，等待任务租约和 SQLite 所有者过期，再启动接管进程。默认任务租约 60 秒，SQLite 所有权 45 秒。
- 回收保留已确认的目标及步骤。所有目标已经完成时可据此补写父任务；配置文件若已提交专用结果及审计，可据此补全通用回执。无确认的远端写入进入 `NEEDS_ATTENTION`。确认现场情况后，在页面只选择需重试的目标。
- 回切时先停止提交，并排空 Go Worker。若进程被强制终止，先让迁移版 Go 回收过期任务并核对不确定的远端结果。然后停止 Go 消费，恢复原 Nest Worker，并按需撤下 Go 路由开关。

## 验收与工单

| 工单 | 本次验证 | 后续验收 |
| --- | --- | --- |
| #83 | 双库、两个独立连接争领唯一任务；错误 attempt 和过期回写被拒绝。覆盖意图之前、收到目标回执、已发出 SSH 命令后被杀三种持久化状态。HTTP 测试真实杀掉 serve 并重启。 | 每种后续专用任务增加自己的恢复判断；完整平台调度切换随相应业务迁移。 |
| #84 | OpenSSH 握手、错误指纹、退出码、SFTP 新文件和越界拒绝；受控子进程的工作区与取消；10 个混合快慢/失败目标的独立放行。 | 发布、诊断等现有调用方随模块接入。 |
| #85 | Nest/Go 共库提交和确认防重、逐目标认证或命令失败、交互输入回显脱敏、无换行的终端提示、选择两台失败目标重试、单目标日志、中文游标、Chromium EventSource 断开续读。 | 目标规则解析、模板和全部提交/重试 HTTP 路由向 Go 收口。 |
| #86 | Chromium 操作真实 React 页面，预览后人工改动、并行分发、缺失文件显式创建、单机丢回执、仅失败机重试、保留权限恢复，以及 Viewer 权限。 | 方案版本编辑、配置预览、确认、重试和恢复申请的 HTTP 实现仍在 Nest。 |

自动化入口为 `.github/workflows/go-core.yml`、`tools/go-wave3/commands.cjs` 和 `tools/acceptance/config-file-distribution-browser.cjs`。本地运行 Go 竞态测试时，可通过 `VEYOPS_TEST_POSTGRES_URL` 提供临时 PostgreSQL 数据库，通过 `VEYOPS_TEST_SSHD` 指定 OpenSSH 服务端程序。
