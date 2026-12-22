# 选择安装与启动组合

适用于 Go 独立主机。一个发行版包含领域代码与 React 资源，模块选择限制可装配的业务能力。数据库沿用统一迁移账本，未选模块的表会保留，已有数据不会因选择安装而被清理。

## 安装步骤

先选定部署使用的 `DATA_DIR`。下面的预览和安装命令不访问数据库、不初始化管理员、不启动监听器。安装命令只创建一次 `$DATA_DIR/modules.json`，文件权限为 0600。安装前后的变更用模块 ID 列出。

```sh
export DATA_DIR="$PWD/instance/data"
./veyops modules presets
./veyops modules plan --preset monitor
./veyops modules install --preset monitor
./veyops modules check
```

使用发行包时也可运行 `./start.sh modules …`。安装后按[安装文档](go-install.md)设置数据库、加密密钥等参数并启动。旧版本没有模块文件或相关环境变量时继续全量启动。只读交接检查 `./veyops check-standalone` 和实际启动使用相同配置。

| 预设 | 功能 | 有意留出的选择 |
| --- | --- | --- |
| `delivery` | 项目、执行链、节点、SSH、构建发布、运维、容器与通知 | 可加监控和日志 |
| `operations` | 服务器、命令与计划、节点控制、容器、监控、日志和通知 | 不要求项目、构建或执行链 |
| `monitor` | 服务器、监控、日志、通知 | 不要求终端、容器管理或发布。参见[独立监控](monitor-only.md) |
| `iot` | HTTPS、MQTT、WSS、属性、事件、日志、控制、项目、执行链和通知 | 无 Git、容器、发布或 SSH 运行依赖 |
| `full` | 当前版本全部模块 | 外部协议、AI 和容器仍需各自的配置 |

### 选择与编辑

- `--install projects,nodes,delivery` 只列所需用途，自动补齐执行链、服务器、凭据和基础模块。`--preset` 和 `--install` 二选一。
- `--preset monitor --add https --exclude notifications` 对预设增减功能。若排除必需依赖，命令指出依赖路径并拒绝写入。
- `--preset full --enable monitor,logs,notifications` 安装全部功能，只开启监控组合。清单中 `install` 是允许安装的目标，`enable` 是本次启用目标。两者分别补齐必需依赖，`exclude` 显式禁止安装，`enable: []` 只保留核心与账号。
- `version` 为 1。`preset` 记录起始模板，用 `custom` 表示自定义。清单保存当时的目标列表，升级不会用新模板覆盖它。再次运行安装时 `created` 为 false，`notApplied` 列出尚未应用的差异。保留本地修改，包括显式停用项。
- 调整安装范围前先备份、停机和排空。编辑现有清单后用 `modules check` 和 `check-standalone` 检查，再启动。检查失败时保留原始文件并修复提示中的问题。回退配置不会降级数据库。
- 无文件时可只配置 `VEYOPS_PRESET` 或沿用 `VEYOPS_MODULES` 的完整依赖列表。显式环境列表固定安装与启用范围。`VEYOPS_MODULE_FILE` 指向自定义清单路径，指定后文件必须存在。文件与环境列表或预设不能同时使用。

## 容器与可选运行依赖

在 Compose 配置的持久卷中生成安装清单，示例使用已有 `.env` 密钥和 SQLite。已有运行实例先停止并备份。首次构建前要确认 `.env` 未设置另一个选择来源。

```sh
export VEYOPS_AI_AGENT_ENABLED=false VEYOPS_POSTGRES_TOOLS=false
docker compose build veyops
docker compose run --rm --no-deps veyops ./start.sh modules install --preset monitor
docker compose up -d --wait
```

如果构建网络由企业 TLS 代理签发证书，配置 `VEYOPS_BUILD_CA` 指向本机可信的 PEM 根证书集合，构建时使用 `docker compose -f docker-compose.yml -f tools/go-wave7/build-ca.yml build veyops`。仅依赖安装步骤临时读取该文件。不要提供私钥。

- 同一 Go 进程提供管理 HTTP 和内嵌 Worker。管理端默认为 3000。未安装模块不会挂载业务入口，未启用模块不会接收新任务。子系统使用独立的定时任务、订阅、工具、资源类型和导航清单。
- MQTT 使用用户提供的外部 Broker，配置连接后出站。WSS 只有启用且同时配置 `VEYOPS_WSS_ADDR`、`VEYOPS_WSS_CERT`、`VEYOPS_WSS_KEY` 时才单独监听。没有配置 Broker 或 TLS 监听器时，可继续使用其余功能。
- 默认运行镜像没有 Node.js。Agent 需要选择 `ai`、构建并运行 `VEYOPS_AI_AGENT_ENABLED=true` 的镜像、配置 Provider 与凭据。模型调用按需拉起 IPC 进程。构建 Linux 归档时可设 `VEYOPS_PACKAGE_AGENT=false` 省略可选脚本。
- 容器默认带 PostgreSQL 备份客户端。仅使用 SQLite 时可用上述构建变量省略，PostgreSQL 备份和恢复应保留匹配主版本的客户端。远端项目构建工具、Docker Engine、SSH 服务与外部消息服务不随应用安装。

运行中调整已安装模块见[在线启停和接管](module-lifecycle.md)。启停不重写安装清单。重启仍使用最后确认的运行状态。

## 备份和恢复选择

默认 `DATA_DIR/modules.json` 由当前 Go 备份保存。新目标中已存在同名文件时，先在独立空目录恢复并比较差异。外部清单、环境选择和证书需分别保存。恢复旧格式的备份时，不能仅凭 `modules check` 成功推断原选择是全量。根据原部署记录核对 `installed`、`enabled`，再登录管理员账号检查 [在线变更修订](module-lifecycle.md)。同一份安装清单中的已安装功能可能已经在线停用。

恢复后先在隔离环境验证每种任务、定时器和订阅的数量。禁用模块的收藏与直调接口仍须受限。详见[平台故障接管](platform-upgrade.md)和[双库验收](platform-verification.md)。

## 健康检查与验收

`GET /api/v1/health` 提供版本和存活状态，`GET /readyz/worker` 检查任务领取器，`GET /readyz/modules` 校验数据库与 Worker、返回安装和启用数量以及定时器数量。登录后 `GET /api/v1/modules` 返回模块、已启用能力、缺失可选项、导航、任务、定时器和订阅。`availability` 区分未安装、已停用、未配置、降级和就绪。可选服务未配置不会使整个主机离线。检查不会发起模型调用或测试连接。

`go test -race ./internal/modules` 验证依赖闭环、错误配置、并发安装和重复安装。构建当前二进制并设置 `VEYOPS_BINARY` 与指向专用 PostgreSQL 的 `VEYOPS_TEST_POSTGRES_URL` 后，执行 `node tools/platform/presets.cjs`。它在两种数据库分别启动五种预设，检验 API、实际启用清单与健康检查。在 Linux 还检查子进程与 TCP 连接。`node tools/platform/selection.cjs` 复验精简组合下的任务交接保护。
