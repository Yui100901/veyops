# 维序 Go 版安装与回退

默认容器和安装包的 `start.sh` 使用同一套启动步骤。入口先检查旧 Worker 配置、端口、任务并发、主密钥格式和前端文件，再运行 `./veyops migrate`，最后用 `./veyops serve --standalone` 接管 HTTP、定时任务与内嵌 Worker。进程直接接收 SIGTERM。独立运行不访问 Nest。无参数的 `./veyops` 与 `./veyops serve` 启动迁移期的分域网关。直接运行 `./veyops serve --standalone` 会跳过启动脚本的配置检查与迁移步骤。

## 安装范围

默认保留全量安装。可在首次启动前运行 `./veyops/start.sh modules install --preset monitor`，只装独立监控、日志、站内通知及依赖。请先设置目标 `DATA_DIR`。其他预设与容器命令见[安装组合、依赖检查和健康状态](install-modules.md)。

## 全新安装

任选以下方式。只在全新实例生成新的主密钥。将其单独备份，升级和恢复始终使用同一个值。密码、数据库连接串和密钥均不要提交到仓库。

### 从 Linux 归档运行

在只有这次下载的归档和校验文件的目录操作。核对文件来源与预期提交后启动。下列命令使用 Bash，`DATA_DIR` 指向归档之外的新目录。

```sh
sha256sum -c veyops-*.tar.gz.sha256
tar -xzf veyops-*.tar.gz
cat veyops/REVISION
umask 077
mkdir -m 700 instance && openssl rand -hex 32 > instance/key
export DATA_DIR="$PWD/instance/data"
export DATABASE_PATH="$DATA_DIR/database/app.db"
export ENCRYPTION_KEY="$(cat instance/key)"
./veyops/start.sh
```

解压后在 `veyops/README.md` 查看本指南。`veyops/docs/` 随包提供[安装预设](install-modules.md)、[升级与回退](platform-upgrade.md)、[协议示例](device-messages.md)和[逐项验收](platform-verification.md)等离线文档。源码链接指向 `REVISION` 中的提交，访问这些链接需要联网。

服务监听 `127.0.0.1:3000`。启动脚本从环境变量读取配置，不自动加载 `.env`。重启时仅需重新导出配置并运行脚本。使用服务管理器时为其配置持久环境变量和至少 45 秒的停机宽限期。服务账号需能写入数据和临时目录，程序和静态资源可设为只读。可选 Agent 使用归档内的 `apps/agent/dist/worker.js`，需要 PATH 中有 Node 24 并设置 `VEYOPS_AI_AGENT_ENABLED=true`。缺少运行时或入口脚本时，启动脚本会发出警告并禁用 AI。

### 从源码构建容器

在全新检出的仓库根目录新建仅当前用户可读的 `.env`，至少设置 `ENCRYPTION_KEY`。通过 `openssl rand -hex 32` 生成 64 位十六进制值。使用 Docker Compose v2 构建。默认容器包含 Go 核心、React 静态文件、CA 证书和 PostgreSQL 客户端。可选 Agent 需要在构建之前设置 `VEYOPS_AI_AGENT_ENABLED=true`，该构建会带上 Node 与 Agent 脚本。切换后重新构建镜像。

```sh
docker compose up -d --build --wait
docker compose logs veyops
```

默认仅通过宿主机环回地址暴露端口，数据在 `veyops-data` 命名卷中。Compose 项目名决定卷名。容器用户 UID 为 1000。默认本地镜像标签是 `veyops:go-local`，回退时需保留旧镜像及其独立标签。启用 HTTPS 反代时设置 `COOKIE_SECURE=true`，保留原始 Host。

### 配置与检查

| 配置项 | 行为 |
| --- | --- |
| `ADMIN_PASSWORD` | 仅用于首次初始化管理员 `root`，可设置 12 至 256 个字符。留空则生成随机密码并在初始化成功时输出一次。 |
| `DATABASE_CLIENT=sqlite` | `start.sh` 默认使用 `$DATA_DIR/database/app.db`。裸二进制默认读取当前目录下的 `data/database/app.db`。沿用旧数据时显式导出 `DATABASE_PATH` 和 `DATA_DIR` 的绝对路径。Compose 将两者固定在 `/app/data` 卷内。 |
| `DATABASE_CLIENT=postgres` | 还须提供 `DATABASE_URL`，指向已创建的隔离数据库，账号需对目标 schema 有建表权限。备份和恢复建议使用与服务端主版本一致的 `pg_dump`、`pg_restore`。例如用 17 版工具还原到 16 版服务端时，服务端会拒绝 `SET transaction_timeout`。 |
| `GO_WORKER_MAX_JOBS` | 1 至 100 的整数。未设置时沿用 `WORKER_CONCURRENCY`，未指定两者时默认 4。 |
| `HOST`、`PORT` | 归档的默认监听地址为 `127.0.0.1:3000`。Compose 将宿主机 `127.0.0.1:$PORT` 映射到容器的 `3000`。 |
| `VEYOPS_SHUTDOWN_ON_STDIN_CLOSE` | 默认关闭。父进程以管道启动 `serve` 或 `serve --standalone` 时可设为 `1`，保持标准输入打开，关停时关闭管道并等子进程退出。Windows 的验收脚本用这个方式让 Worker 正常释放租约。标准输入已关闭的服务不要启用此项。 |
| `VEYOPS_AI_AGENT_ENABLED` | 启动脚本和默认 Compose 设为 `false`。直接运行二进制时应显式设置，未设置时模型调用会尝试启动 Node。 |
| `VEYOPS_AUTO_DELIVERY_TRIGGERS` | 默认空。需要自动交付时，从 `API`、`WEBHOOK`、`CRON`、`UPSTREAM` 中选择批准的触发类型并用逗号分隔，并确认每台执行服务器的自动执行授权。 |
| `CONFIGURATION_SAMPLE_CONCURRENCY` | 配置盘点并发为 1 至 16，默认 4。 |

在另一终端检查 HTTP 服务和已取得执行权的 Worker。登录后核对服务列表、工作区、既有任务日志和会话能否读取。

```sh
curl -fsS http://127.0.0.1:3000/api/v1/health
curl -fsS http://127.0.0.1:3000/readyz/worker
```

就绪检查返回的 `active` 和 `pending` 只统计内嵌 Worker 的任务。它们不含所有调度器、旧执行器或远端未决操作。收到 SIGTERM 后 Worker 停止领取，给予运行中的任务 15 秒排空时间，之后请求取消。停止进程后仍需核对远端结果。

## 离线备份与恢复

在解压后的 `veyops` 目录中，以运行服务时相同的配置执行。以下示例使用已停机的 SQLite 实例，目标为从未使用的隔离目录。先准备只允许服务账号访问的 `/srv/backups`，并将主密钥另存。Go 备份包含数据库、日志、本地托管产物、配置和已登记的加密应用迁移包，不包含独立保存的密钥、远端工作区或远端镜像。

```sh
set -eu
./start.sh backup create /srv/backups/before-go
./start.sh backup verify /srv/backups/before-go
(
  export DATA_DIR=/srv/veyops-rehearsal/data
  export DATABASE_PATH="$DATA_DIR/database/app.db"
  ./start.sh backup restore /srv/backups/before-go
  ./veyops modules check
  ./veyops migrate
  ./start.sh check-standalone
)
```

这些维护命令不会启动 API、Worker 或定时器。恢复需要原主密钥，SQLite 目标数据库文件必须不存在。使用 PostgreSQL 时改用隔离的新 `DATABASE_URL`，首个可用 schema 与原库同名且为空。已占用的目标不可覆盖。容器示例和旧版维护命令见 [备份与恢复](BACKUP.md)。

## 从旧版交接

**节点及平台升级** 请按[节点存量升级](node-upgrade.md)核验分组、在途操作和回执，再按[平台升级与故障接管](platform-upgrade.md)核验模块清单、规则、场景、审批与快照后的真实变更。本版使用独立 Go 服务及配套 Web。旧 API 与 Worker 须先停机并隔离。

**先确认数据库版本。** Go 的 `migrate` 可以创建新库，首次接管的旧库必须符合冻结基线 `4757176a9e33888eb86dceee6f0e86a2789b6f1f`。它会核对 92 条 Kysely 迁移记录（最后一条为 `093_git_sources`）和实际表结构。已接管的库还校验 Goose 账本与对应结构指纹。当前版本为 21，可从已登记的连续旧版本逐步迁移。原版 `v1.0.0` 只到 `005_batch_operations`，不能直接换用 Go 镜像启动。版本号相同的安装也需检查 `SELECT name FROM kysely_migration ORDER BY name`。禁止补写账本、删除旧库或改用空库绕过检查。

1. 记录原始提交、镜像摘要、数据库版本、Compose 项目名、数据卷与配置。核对同一修订的 `http-route-ownership` 报告，包括每组路由、表写入点、任务和定时器。按项目实际使用的流程在无 Nest 的副本上验证，特别检查触发、执行、产物、发布、监控与 AI 工具。尚未移交的任务种类不得继续受理。
2. 暂停写流量与自动触发，停止领取，记录待执行和在途任务、目标、触发槽、日志位置及回执。排空或核查未完成操作。对于旧版 split-worker 部署，使用原 Compose 配置执行 `docker compose --profile split-worker stop -t 45 worker veyops`。同时检查宿主机服务和其他容器，确保没有其他写入者。禁止删除卷。
3. 停机后保留一份不可变备份。SQLite 复制整个数据目录及数据库相关文件。PostgreSQL 用 `pg_dump -Fc` 备份，另存数据目录。用新目录、新库或独立卷演练还原，确保演练环境无法连接生产 SSH、仓库与通知目标。切换前处理所有结果未知的操作，保存人工核对记录，不直接重发。
4. 对早期数据库，先按下节在停机副本补齐 TypeScript 迁移。已达到冻结基线可跳过该步骤。进入 Go 安装目录，确认 `DATA_DIR`、`DATABASE_CLIENT` 和 `DATABASE_PATH` 或 `DATABASE_URL` 都指向隔离副本，路径使用绝对路径，运行 `./veyops migrate`，成功后运行 `./start.sh check-standalone`。退出码为 0 表示队列、触发器和活动执行图通过交接检查。出现错误时，先在旧执行端核查或排空对应任务和执行流，再对更新后的副本复查。
5. 演练通过后，在停写期间用最终完整副本重复同一升级和检查过程，确认数据、配置和任务回执一致，保留原库和原卷。将正式配置指向通过检查的副本，只有一个 Go 实例接管。清除 `COMPOSE_PROFILES=split-worker`、`WORKER_ENABLED=false`、`TASK_EXECUTOR=ts` 和旧网关分流变量。启动脚本拒绝前三类冲突。检查旧租约已经释放，核对 `/readyz/worker`、迁移账本、历史运行与当前服务版本，再恢复流量。切换初期逐项检查同一触发槽和确认标识仅执行一次。

### 早期数据库升级至冻结基线

先保存原库及整个数据目录，并单独留存仍需查询的旧项目依赖、项目视图和定时命令配置。历史迁移会删除项目依赖表和视图表，停用旧命令模板计划。核对影响并准备相应的运维方案后再切换。不要对唯一数据副本执行这些操作。

在冻结提交的独立源码目录执行。下例使用 Node 24 和已还原的 SQLite 副本。先确认目录和库文件确实来自原实例，避免误建新库。使用 PostgreSQL 时，将下例中设置 SQLite 和检查库文件的三行改为导出 `DATABASE_CLIENT=postgres` 和指向隔离副本的 `DATABASE_URL`，并在目标 schema 复查迁移账本。

```sh
set -eu
test "$(git rev-parse HEAD)" = 4757176a9e33888eb86dceee6f0e86a2789b6f1f
npm ci
export DATA_DIR=/srv/veyops-rehearsal/data
export DATABASE_CLIENT=sqlite
export DATABASE_PATH="$DATA_DIR/database/app.db"
test -s "$DATABASE_PATH"
npm run db:migrate
```

也可在同一冻结提交构建的旧镜像中，用 `node apps/api/dist/core/database/migrate.js` 作为一次性容器命令，明确挂载已还原的独立卷并使用隔离库连接。两种命令都只运行历史数据库迁移。完成后回到上面的第 4 步，使用原主密钥，核对项目、用户、凭据、任务日志及应用包。任一步报错时暂停交接，保留失败副本用于排查。旧版本回退时须区分升级前的原库和升级后的副本。

### 交接检查的范围

`check-standalone` 只读检查数据库，不领取任务、不推进执行图、不连接远端主机。它按独立模式的领取规则检查所有待执行任务，包括尚未到期或正在等待审批的旧 `PIPELINE`。它还检查待执行目标、在途任务的租约归属和过期时间是否支持 Go 回收，并按冻结版本验证活动执行图能否继续。错误提示列出不兼容任务总数、最多五条任务的 ID、类型和状态，以及首个不兼容的执行流 ID。已结束的历史记录保留。任务仍需通过执行时的主机、凭据和权限校验。

`serve --standalone` 在初始化和启动调度器之前，自动检查已经到期且 Go 无法领取的待执行任务和旧版待派发触发事件。发现任一项时进程退出。尚未到期的任务、在途租约和活动执行图需要通过上面的显式命令检查。正常的 Go 队列重启仍会等待可用名额和租约到期。交接检查无法判断命令是否已经在远端执行，遇到结果不明的任务需先核对远端状态。

### 交接执行图触发器

1. 旧版切换前，停止向 API 和 Webhook 投递新事件，记录各项目的规则 ID、入口、周期、仓库分支、上游来源和最近一次成功事件。保留旧执行端处理已接收的事件，核对事件与运行记录后再暂停规则、排空任务、停止旧执行端。
2. `./start.sh check-standalone` 分别列出待派发事件和缺少 Go 授权的已启用规则数量，每类最多显示五个 ID。遇到 `PENDING` 事件，应回到旧执行端查看“接收设置与事件”，核实派发结果后再制作副本复查。Go 将事件和运行一起提交，无法确定旧事件是否已发起操作，因而不会重放或删除它们。不要手工改写状态绕过检查。
3. 对缺少授权的规则，先在旧版暂停，再复查交接结果。已暂停的规则和历史事件可以保留。若已启动独立模式，管理员可直接处理标有“待重新授权”的规则。旧授权不会随发布自动转移，定时器跳过这些规则，新的 API 和 Webhook 投递将被拒绝。
4. 管理员在项目执行图选择相应开始节点，打开“触发器管理”，对已暂停规则选“配置与启用”，对待重新授权的规则选“编辑”。核对当前发布版、目标服务器的 SSH 身份及自动执行授权、仓库和凭据、关联产物、周期与时区。涉及远端操作时，检查 `VEYOPS_AUTO_DELIVERY_TRIGGERS` 是否包含该规则类型。执行“预检”后按需选择“预检并启用”或“预检并保存”。只执行预检不会授权。无法核验来源时保持暂停。
5. 逐条恢复投递，在事件页核对首条新事件及其运行 ID。若切换期间发生分支推进或有未处理的外部事件，先检查已有记录，再决定是否另行投递。画布仅调整节点位置不会使系统信息条件的授权失效。

## 回退

1. 暂停入口、Webhook、定时器和设备联动。停止 Go 并确认旧进程和租约均已释放。保留完整现场，单独保存切换后数据库、数据目录、模块清单和审计导出。
2. 只把**升级前**的备份还原到另一个空数据库和空目录。使用原密钥、原配置和原版本，先隔离 SSH、Broker、WebSocket、通知与外部仓库。禁止在升级后的数据库或其副本上运行旧版 API、Worker 或迁移工具。节点库只允许结构相容的 Go 版本打开。
3. 逐项核对快照后变更的权限、凭据用途、节点绑定、组成员、审批、产物、任务与真实远端结果。回退库没有升级后的新写入。不能核实的请求保留现场并暂停，避免重放或恢复已经撤销的授权。包含 `.veyapp` 的新备份另由相容的 Go 离线恢复到空目标，仅用于核实和向前恢复。
4. 确认新端停止、旧端只指向隔离的旧副本且差异已处理，再决定是否恢复唯一执行权和流量。演练见[验证清单](legacy-validation.md)。`Dockerfile.nest` 与 `docker-compose.nest.yml` 只用于合成旧库对照，不能作为升级后现场的启动入口。

## 构建与验收

[逐项验收记录](platform-verification.md)列出模块、设备协议、执行链、五场景和双库恢复的对应提交与复验入口。

在同一提交的干净仓库根目录使用 Go 1.27、Node 24、npm 和 Linux 归档工具构建。无需编译 Nest API。

```sh
npm ci -w apps/agent -w apps/web --include-workspace-root
npm run build -w apps/agent -w apps/web
mkdir -p artifacts
GOWORK=off CGO_ENABLED=0 go build -mod=readonly -trimpath -o artifacts/veyops ./cmd/veyops
VEYOPS_BINARY="$PWD/artifacts/veyops" bash tools/go-wave7/package.sh artifacts/install
```

`tools/go-wave7/container-install.sh` 使用临时 Compose 项目构建三种镜像，验证无 Node 的核心与带 Agent 的重启、登录和就绪状态，以及复用 SQLite 数据卷的独立监控组合。双库升级、升级前独立副本回退与 Go 中断接管演练使用 `tools/go-wave7/restart-install.cjs` 和 `tools/go-wave7/worker-handoff.cjs`。`tools/go-wave7/offline-backup.sh` 使用独立 SQLite 数据目录校验归档内的备份、恢复和拒绝覆盖。完整切换仍需核对同一提交上的真实服务测试与各业务验收记录。
