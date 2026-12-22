# 数据备份与恢复

备份包含数据库和其中的凭据密文、任务日志 `DATA_DIR/logs`、本地托管产物 `DATA_DIR/artifacts`、系统设置以及 `DATA_DIR/config` 中的文件。SQLite 备份包含已提交的 WAL 数据，PostgreSQL 使用 `pg_dump` 保存 VeyOps 当前 schema。备份目录内的清单记录文件 SHA-256，并使用实例的加密主密钥认证。

默认安装清单 `DATA_DIR/modules.json` 存在时，当前 Go 版会核对清单格式与模块依赖，按原始字节将其纳入备份。目标有同名文件时拒绝覆盖。旧备份不含清单时不会自动生成，启动前须从安装记录核对选择范围。单独指定的 `VEYOPS_MODULE_FILE`、`VEYOPS_PRESET`、`VEYOPS_MODULES` 和 TLS 证书需另外保管。备份程序不会为此读取任意外部路径。在线启停的修订、排空进度与规则状态随数据库保存。详见[平台升级和恢复](platform-upgrade.md)。

通过部署环境或密码管理器独立保存原有的 `ENCRYPTION_KEY`，恢复时使用相同的密钥。旧开发实例曾生成的 `DATA_DIR/config/encryption.key` 也需要单独保管。外部 `.env`、数据库账号、容器 Registry 内的镜像及部署目标端的数据各自保留。备份文件可能包含敏感日志和应用数据，请按生产数据限制目录访问。

## 节点、网关和在途任务

节点、组和顺序、版本化定义、网关映射、凭据密文、上报及回执身份摘要、历史读数、任务目标和确认记录随数据库快照保存。仅显示一次的设备令牌无法从备份找回。网关侧的去重记录、现场状态和设备本地设置需单独保留。

恢复前先隔离外部通道并停止旧执行器。使用原主密钥和相容的 Go 二进制，验证后在新目标运行 `migrate` 与 `check-standalone`。PostgreSQL 还原到独立库的同名空 schema。按[恢复时先核对已发出的操作](node-upgrade.md#恢复时先核对已发出的操作)对账，尤其检查快照之后可能已执行的任务和已撤销的授权。不要同时启动原实例与恢复副本，也不要在新版库上运行旧 Worker。

## 已登记的应用迁移包

Go 版在线和离线备份都以同一份数据库快照中的 `docker_app_packages` 为准，复制 `DATA_DIR/app-transfers/<UUID>.veyapp` 成品密文。SQLite 从备份快照读取登记记录，PostgreSQL 通过 `pg_export_snapshot()` 与 `pg_dump` 共享快照。备份不遍历应用包临时目录，不复制未登记文件、`work-*` 工作区或解密后的内容。已登记文件缺失、为符号链接、长度与登记不符或密钥包头认证失败会阻止备份发布。

备份清单使用主密钥认证，下载、校验和恢复会核对整个密文的 SHA-256。恢复时 `app-transfers` 目录必须为空或不存在。校验和只能证明备份后的字节一致。切换前在隔离环境打开应用包恢复预览，验证解密、内容和签名，不要确认执行。

Go 可还原未包含应用包的旧版备份。旧版备份可能只保存了登记记录，校验成功无法补回缺失文件。还原到空目标后、启动前，按源库快照的 `SELECT id, bytes FROM docker_app_packages` 核对应用包清单。对缺失项，从同一停机副本的 `app-transfers` 目录单独复制同名的普通 `.veyapp` 文件，禁止跟随链接或覆盖已有文件。核对长度、复制前后 SHA-256 和服务账号读权限，沿用原主密钥及签名信任配置。若找不到原文件，保留原卷并暂停交接。早于该功能的数据库没有此表。

冻结版 TypeScript 备份工具不接受包含 `app-transfers` 的新清单。新备份只能由相容的 Go 版本离线恢复到隔离空目标。历史回退必须从升级前的备份另行恢复，不能让旧版连接已升级的数据。早期版本升级数据库的步骤见安装包 README 或仓库中的 `docs/go-install.md`。

## 控制台

管理员可在「系统设置 → 备份管理」创建在线备份、核对备份完整性并下载 `.tar.gz`。备份存放在 `DATA_DIR/backups`。通过 CLI 创建并放在该目录下的备份也可在页面管理，目录名需以字母或数字开头，由最多 96 个字母、数字、下划线或短横线组成。旧版页面下载需要服务端有 `tar`。Go 版直接生成归档。

在线备份先取得数据库快照，随后复制日志、产物和配置文件。建议在业务写入较少时执行。需要在同一维护窗口保存数据库和托管文件时，按下文停止源 API 和 Worker，再用维护命令创建备份。

下载后把归档解压到新的专用目录，将该目录传给 `restore` 命令。在空目标实例中使用源实例的主密钥。恢复会保留任务队列，启动服务前先核对待执行任务、活跃执行流和远端结果。使用原始目录和数据库的离线副本进行演练，确保演练环境无法连接生产目标。

## Go 独立模式

### Linux 归档

进入解压后的 `veyops` 目录，显式导出与服务相同的 `ENCRYPTION_KEY`、`DATA_DIR`、`DATABASE_CLIENT` 以及 `DATABASE_PATH` 或 `DATABASE_URL`。路径请使用绝对路径。脚本不加载 `.env`。以下示例在源实例停机后创建新备份，再恢复到隔离的 SQLite 目标。

```sh
set -eu
./start.sh backup create /srv/backups/before-go
./start.sh backup verify /srv/backups/before-go
(
  export DATA_DIR=/srv/veyops-rehearsal/data
  export DATABASE_PATH="$DATA_DIR/database/app.db"
  ./start.sh backup restore /srv/backups/before-go
  ./veyops migrate
  ./start.sh check-standalone
)
```

### Go 容器

使用 Go 版 Compose 配置和 UID 1000 可写的专用备份目录。登录凭据和密钥留在实例环境中。先停止源服务。恢复使用新的 Compose 项目名、新数据卷与 `restore.env`。为该文件设置原主密钥、隔离目标库连接和已验证的同版本 `VEYOPS_IMAGE`。不要挂载原数据卷作为恢复目标。

```sh
set -eu
docker compose stop -t 45 veyops
docker compose run --rm --no-deps -v /srv/backups:/backup veyops \
  ./start.sh backup create /backup/before-go
docker compose run --rm --no-deps -v /srv/backups:/backup:ro veyops \
  ./start.sh backup verify /backup/before-go
docker compose -p veyops-rehearsal --env-file restore.env run --rm --no-deps \
  -v /srv/backups:/backup:ro veyops ./start.sh backup restore /backup/before-go
docker compose -p veyops-rehearsal --env-file restore.env run --rm --no-deps veyops ./veyops migrate
docker compose -p veyops-rehearsal --env-file restore.env run --rm --no-deps veyops ./start.sh check-standalone
```

`backup`、`migrate` 和 `check-standalone` 均为一次性命令，不启动 HTTP 服务和 Worker。备份目录必须是新路径，恢复时 SQLite 目标数据库须不存在。PostgreSQL 需要兼容的 `pg_dump` 和 `pg_restore`，目标库首个可用 schema 须为空并与源同名。目标的日志、产物、应用迁移包和配置目录应为空。任何一步失败后暂停交接，先检查错误和目标状态。Go 服务启动即启用内嵌 Worker，不能设置 `WORKER_ENABLED=false` 启动只读实例。

## 旧版 TypeScript 对照环境

以下命令仅供在升级前备份的独立旧库上验证历史发布物。Compose 示例在相应旧发布物的目录内操作，严禁将新库或新备份指向旧版。当前仓库的 `docker-compose.nest.yml` 使用独立的 `VEYOPS_COMPAT_*` 变量和卷，限隔离测试，见[历史验证清单](legacy-validation.md)。

```sh
mkdir ./restore-bundle
tar -xzf ./downloaded-veyops-backup.tar.gz -C ./restore-bundle
node apps/api/dist/core/database/backup-cli.js restore ./restore-bundle
```

### TypeScript 源码安装

在当时的历史修订上按该版本说明构建。若使用本仓库的合成旧库对照，先运行 `npm ci` 和 `npm run compat:build`。命令读取与运行实例相同的环境变量和 `.env`，其中包括 `DATABASE_CLIENT`、`DATABASE_PATH` 或 `DATABASE_URL`、`DATA_DIR` 以及主密钥。PostgreSQL 需要安装兼容的 `pg_dump` 和 `pg_restore`，可通过 `VEYOPS_PG_DUMP` 和 `VEYOPS_PG_RESTORE` 指定可执行文件路径。优先选择与服务端主版本相同的客户端。[PostgreSQL 客户端文档](https://www.postgresql.org/docs/17/app-pgdump.html)

等待正在运行的任务结束，停止源 VeyOps 实例的 API 和 Worker，让数据库与日志、产物处于同一状态。`/srv/backups/veyops-2026-11-13` 是待创建的目录，可替换成可写的绝对路径。成功后重新启动源实例。

```sh
node apps/api/dist/core/database/backup-cli.js create /srv/backups/veyops-2026-11-13
```

恢复时使用目标实例配置和原主密钥。SQLite 指向全新的数据库文件。PostgreSQL 先创建一个空数据库或空 schema，确保连接的 `search_path` 首个可用 schema 与源同名。数据库角色需要能在该 schema 内创建对象。目标 `DATA_DIR` 的日志、产物和配置目录应为空，开发模式可以预置原 `config/encryption.key`。在启动目标实例前执行恢复。

```sh
node apps/api/dist/core/database/backup-cli.js restore /srv/backups/veyops-2026-11-13
```

恢复验证主密钥和文件校验和，再写入目标。对 PostgreSQL 使用单事务恢复。若提示恢复中断或 PostgreSQL 结果无法核实，先检查目标数据库和数据目录，再决定是否使用新的空目标重试。

### 旧版 Docker Compose 安装

平台镜像默认包含 PostgreSQL 17 客户端。数据库使用其他主版本时，可用 `docker compose build --build-arg POSTGRES_CLIENT_MAJOR=<主版本> veyops` 构建包含同版本客户端的镜像。备份前停止源项目的 VeyOps 容器和同项目中运行的独立 Worker，保持 PostgreSQL 可用。准备宿主机备份目录 `/srv/backups` 并允许镜像的 `node` 用户写入。将其挂载到一次性容器，容器从当前 Compose 项目挂载原数据卷并继承原实例配置。

```sh
docker compose stop veyops
docker compose run --rm --no-deps -v /srv/backups:/backup veyops \
  node apps/api/dist/core/database/backup-cli.js create /backup/veyops-2026-11-13
docker compose up -d veyops
```

恢复使用新 Compose 项目及独立数据卷。准备 `restore.env`，保留原主密钥，设置独立的 `PORT` 和目标数据库连接，并设置 `WORKER_ENABLED=false`。先创建新的 PostgreSQL 目标数据库（SQLite 无需此步）。

```sh
docker compose -p veyops-restore --env-file restore.env run --rm --no-deps \
  -v /srv/backups:/backup:ro veyops \
  node apps/api/dist/core/database/backup-cli.js restore /backup/veyops-2026-11-13
docker compose -p veyops-restore --env-file restore.env up -d veyops
```

登录恢复实例，确认任务记录、日志和产物均可读取，核对产物校验和并使用专用测试凭据验证解密。恢复会保留队列状态。检查并取消无需再次执行的历史任务后，按需启用 Worker。

管理端目录产物随备份保留压缩归档。恢复实例校验归档大小和 SHA-256 后，可按原执行流配置重发整个归档或其中的相对子路径。

## 项目服务的业务 PostgreSQL 备份

在项目的「服务 → 数据保护」为单个业务库建立备份计划。服务页面分别记录最近成功落盘的异机副本，以及最近一次在独立 PostgreSQL 集群完成恢复验证的副本。可以先配置备份，稍后再增加验证目标。

新副本清单记录 `pg_dump` 主版本。验证端在创建临时库前核对 `pg_restore` 和验证库主版本，并检查验证库能否读取源归档。任务日志和审计记录导出、中转、发布和验证阶段。验证失败后可重新验证已登记副本。清理重试会重新筛选仍然到期的副本。

1. 在服务器管理登记生产源机、异机存储和可选的验证机，确认 SSH 主机指纹。相关 Linux 主机需要 Python 3、可用的 SFTP 子系统和有效的 `/etc/machine-id`。计划任务使用的源机、存储机须启用自动执行授权。
2. 在源机准备版本兼容的 `pg_dump`、`psql`。平台通过 SSH 在源机连接 `127.0.0.1` 指定端口的数据库。将有权读取全部待备份对象的专用角色存为「用户名密码」凭据，并在业务库授予该角色执行 `pg_catalog.pg_control_system()` 的权限。无需给源角色建库或写业务数据的权限。
3. 在独立存储机预建 SSH 用户可写的绝对目录。各级目录须为真实目录。平台在其中创建私有的 `.veyops-postgres` 子目录，按副本 UUID 保存归档。源机和验证机需要临时归档空间。独立模式的 Go Worker 通过 SFTP 流式中转。使用旧版 Worker 的本地中转方式时，管理侧临时目录还要能容纳一份完整归档。
4. 由管理员保存业务库、异机目录、保留天数和可选的五段 Cron 与时区。管理员和运维员可立即备份。任务使用 PostgreSQL 一致性导出，经 SFTP 传输，核对大小与 SHA-256 后登记副本。异机写入失败可从作业记录查看原因。
5. 演练时，选择确切的副本。验证机需要版本兼容的 `psql`、`pg_restore`，并准备与生产隔离的集群。配置中的数据库是用于建库的连接入口，例如 `postgres`。验证角色需有 `CREATEDB`、连接入口库和执行 `pg_catalog.pg_control_system()` 的权限。使用专用的普通角色，超级用户、角色管理、复制、绕过行安全策略及管理服务器文件或命令的权限会导致隔离检查失败。
6. 需要验证业务内容时，填写一个预期存在的表，或再填写标记列及预期值。演练校验归档、生产主机与集群身份，创建专用空库，恢复数据并执行只读检查。完成后核对本次临时库的身份再清理。扩展等对象如需额外依赖，应提前在验证主机准备。恢复失败、校验失败与存储不可达会分别留痕。演练需要能连接当前源库以复核其身份；生产源失联时的灾难接管须使用独立恢复流程。
7. 可固定需要长期保留的副本。保留清理跳过固定、正在演练、最近备份和最近验证的副本。凭据轮换或 SSH 主机身份变化后，重新核对、授权并保存配置，再发起作业。

接口前缀为 `/projects/:projectId/services/:serviceId/data-protection`。读取详情使用 `GET`，管理员保存配置使用 `PUT` 并带上 `expectedRevision`（首次为 0）。`GET /copies` 与 `GET /jobs` 支持按 `page` 分页。通过 `POST /backups`、`POST /copies/:id/verify` 或 `POST /cleanup` 获取任务 ID，通过 `PATCH /copies/:id/pin` 设置 `pinned`。完整备份文件保存在存储服务器，页面展示副本元数据及操作记录。

若 Worker 在异机归档写完、写入副本记录之前被强制终止，任务可能显示「需要关注」。从该任务的数据保护作业查到副本 ID，用它核对存储机的 `.veyops-postgres/<副本ID>.dump` 和平台副本记录。保留清理只处理有登记记录的副本；孤立文件需由管理员核查。重新执行备份可生成一份经过完整校验的新副本。
