# 第一批 Go 核心迁移

> 历史迁移记录，仅适用于当时的修订与隔离旧库。现行版本使用[独立 Go 安装和升级步骤](go-install.md)，旧执行器不得访问节点库。复验入口见[兼容清单](legacy-validation.md)。

本批次交付 #74、#75、#76。Go 网关与 React 共用一个对外地址。TS 继续处理登录、收藏写入和未迁移的 API，并作为现有后台任务的唯一执行方。Go 服务启动时只打开已启用路由所需的只读连接。Docker SDK 的接入属于后续批次。

## 启动与逐路切换

在仓库根目录编译前端和可执行文件。需要 Node 22.12 以上和 go.mod 指定的 Go 工具链。

```sh
npm ci
npm run build
CGO_ENABLED=0 go build -o ./veyops ./cmd/veyops
```

先备份现有数据库，暂停旧服务，在同一套数据库环境变量下运行 `./veyops migrate`。新库安装冻结版本的结构和必要种子。已有库先核对 92 条 Kysely 迁移记录、业务表、列、约束和索引指纹，再写 goose 版本 1。任何校验错误都会回滚本次事务。版本表保留原始历史。PostgreSQL 的锁范围是数据库与当前 schema，SQLite 使用立即写事务。旧版在安装时写入的四个变量时间戳默认值会按类型归一化后参与比对。应先核对实际结构差异再处理迁移报错。

```sh
export DATABASE_CLIENT=sqlite DATABASE_PATH="$PWD/data/database/app.db"
./veyops migrate
# 终端一。沿用原有生产密钥、管理员及 Worker 配置。
DATABASE_MIGRATION_OWNER=go TS_BEHIND_GO_GATEWAY=true HOST=127.0.0.1 PORT=3001 npm start
# 终端二。切换的 GET 路由逐个列出。
HOST=127.0.0.1 PORT=3000 TS_UPSTREAM=http://127.0.0.1:3001 \
  GO_READ_ROUTES='project-catalog,portal,service-portal,service-portal/options,search' ./veyops serve
```

使用 PostgreSQL 时，两个进程均设置 `DATABASE_CLIENT=postgres` 和同一个 `DATABASE_URL`。非默认 schema 可使用连接参数 `options=-c%20search_path%3Dveyops`，须预先创建 schema。Go 读池以只读事务运行。生产环境只将外部流量转发到网关，TS 上游使用独立监听端口。静态资源默认读取 `apps/web/dist`，可通过 `WEB_DIST` 设置。`TZ` 可指定 IANA 时区。`./veyops version` 输出版本，发布构建可通过 `-ldflags "-X github.com/Yui100901/veyops/internal/bootstrap.Version=..."` 注入。

| GET 路由开关 | Go 读取内容 |
| --- | --- |
| `project-catalog`、`portal` | 项目、地址、变量标签、当前交付、最近执行和监控位置。两条别名可各自切换 |
| `service-portal` | 可访问服务、地址探测摘要和当前登录用户的收藏 |
| `service-portal/options` | 当前可见服务的项目及标签筛选项 |
| `search` | 十类资源的已有记录，包括服务器镜像库存及 Registry 仓库和标签缓存 |

清空某一路由开关并重启 Go 即可把该入口交回 TS。`GO_READ_ROUTES` 默认留空。登录 Cookie 延续旧格式，每次原生查询均验证会话是否撤销、过期、账户停用或需要修改密码。收藏 PUT/DELETE、服务完整交付详情、日志和下载经同源网关转发到 TS。HTTP 健康检查保留 `/api/v1/health` 的响应格式。

## 工程与复验入口

| 目录 | 职责 |
| --- | --- |
| `cmd/veyops`、`internal/bootstrap` | 配置、监听、静态文件、响应、停机与逐路切换 |
| `internal/store` | sqlc 会话查询、双库连接策略、事务与 goose 账本 |
| `internal/store/baseline` | 从冻结标签 `pre-go-20261209` 的真实空库导出的 DDL、初始化数据、迁移列表及结构指纹 |
| `internal/catalog` | 项目与服务分页、批量关联交付/监控、资源搜索 |
| `api/openapi` | HTTP DTO、Agent v1 调用身份、取消和事件帧，以及 Go/TS 共用样例 |
| `tools/go-wave1` | 实际浏览器、双库同源对照、会话和契约测试 |

`go test ./...` 默认覆盖 SQLite 和 HTTP。设置 `VEYOPS_TEST_POSTGRES_URL` 后额外在 PostgreSQL 临时 schema 上运行同一套存储测试。`tools/go-wave1/parity.cjs` 需要已编译的 API、React 和 `VEYOPS_BINARY`，支持 `sqlite` 或 `postgres`。通过 `VEYOPS_FROZEN_ROOT` 可指定已编译的冻结版本生成历史样本。CI 固定 Go/TS 契约生成器和 sqlc 版本，检查生成文件，然后执行无 CGO 构建以及 Chromium 对照。Agent 在此批仅交付协议，实际工具调用和取消执行随 Agent 进程迁移交付。

### 双库安装、升级与回退演练

构建当前 Go 二进制后设置 `VEYOPS_BINARY`。将 `VEYOPS_FROZEN_ROOT` 指向冻结基线 `4757176` 的检出目录，按 `.github/workflows/go-core.yml` 的方式加入测试数据生成器并编译其 API。分别运行 `node tools/go-wave7/restart-install.cjs sqlite` 和 `node tools/go-wave7/restart-install.cjs postgres`。后者使用 `VEYOPS_TEST_POSTGRES_URL` 所指的测试实例创建三个独立临时库，并通过 pg_dump 和 pg_restore 从源库副本升级。

脚本先在临时目录准备一份已停机的旧版实例，再将整份目录复制到新位置，在副本执行迁移。旧版签发的会话、已有凭据引用、历史任务日志和工作目录文件需在 Go 进程连续重启两次后仍可读取。另一组从空库安装，检查首次启动写入的会话和凭据。升级副本还会在 Go 新建凭据后切回原版本，复用原会话核对新凭据和原有任务日志。

在已构建 API、前端与 Go 可执行文件的同一检出目录运行 `bash tools/go-wave7/package.sh OUT`。CI 使用无 CGO 的 Linux amd64 二进制，并提供 tar.gz、SHA-256 和源码提交。解压后以 `veyops/` 为工作目录，配置数据库、密钥及所需的 `GO_CONTROL_MODULES`，运行 `./veyops migrate`、`./veyops serve`。静态前端由 Go 提供。仍由 Nest 提供的生产接口需要配置 `TS_UPSTREAM`；包中可选的模型子进程由匹配版本的 API 使用 Node 启动。

`node tools/go-wave3/commands.cjs DRIVER --worker-handoff` 在 SQLite 或 PostgreSQL 上演练 Go → TS → Go 交接。丢失远端回执时等待真实租约过期，核对人工待查状态、原确认标识和 SSH 下发次数，再检查回退期间提交的新任务。


## 隔离验收已迁入 Go 的功能

解开第七批 Linux 安装包，在解压目录中配置 `DATA_DIR`、`DATABASE_PATH` 和 `ENCRYPTION_KEY`，运行 `./veyops migrate`，然后运行 `./veyops serve --standalone`。使用 PostgreSQL 时设置 `DATABASE_CLIENT=postgres` 和 `DATABASE_URL`。已有数据应在切换演练的隔离副本上运行。

此模式启用全部已注册的 Go 模块、目录查询、定时工作和一个内嵌 Go Worker。可以通过 `/readyz/worker` 查看就绪状态。移除旧配置中的 `TASK_EXECUTOR=ts` 和 `WORKER_ENABLED=false`，并先停止此前拥有该数据库的执行器。需要停用可选模型进程时设置 `VEYOPS_AI_AGENT_ENABLED=false`。

未注册的 API 返回 404，仍需外部编译器或执行器的业务操作会报告功能不可用。第七批跟踪这些入口，完整交付以 #105–#107 签收为准。

## 第七批混合部署与会话交接

使用 `GO_CONTROL_MODULES=agent-policies` 时，Go 处理会话删除以及服务环境的故障处理配置和读取。聊天和提案确认仍由 Nest 提供，故障诊断与维修验证仍需原有 Worker。切换前先暂停接收新聊天并等旧版回复结束，再同时更新 Nest API 和 Go 二进制。旧版 Nest 的内存标记无法向 Go 表示某次回复仍在进行。回退前也应先排空在途回复。

同版本 API 在 `system_settings` 中按会话登记 `ai:chat:<id>` 租约，每 30 秒续约。回复期间删除返回 409。写入进程意外退出后，最后一次续约满 120 秒可重新取得租约或删除会话。失去租约的旧回复不能覆盖后续回复。删除成功返回空的 204，未决提案变为已拒绝，已执行任务和提案审计记录保留。

| Go 模块 | 可由 Go 直接提供的新增功能 | 仍需 Nest 的相关操作 |
| --- | --- | --- |
| `settings` | 产物列表、实例详情、候选版本、归档保留预览与指定实例清理预览 | 选用校验、实物验证、清理确认与执行 |
| `execution-graphs` | [字段校验、画布编译、发布与恢复](go-graph-drafts.md)、运行详情、单目标控制流程的启动、推进、取消和历史普通审批 | 启用规则联动发布、远端执行、多目标、交付、混合部署的运行写入 |
| `operation-plans` | 运维方案画布编译、保存和版本更新 | 画布运行与定时调度 |
| `docker-inventory` | Docker 容器及 systemd 服务清单、日志、操作、历史与核对 | 无（运行服务接口已接入 Go） |

在同一构建目录中设置 `VEYOPS_BINARY` 后，运行 `node tools/go-wave7/graph-run-detail.cjs sqlite` 或 `node tools/go-wave7/graph-run-detail.cjs postgres`，核对 Nest 停机前与 Go 独立启动后的运行详情及访问权限。PostgreSQL 测试需要隔离的测试库连接 `VEYOPS_TEST_POSTGRES_URL`。


### 产物清理预览交接

管理员通过 `GET /api/v1/artifact-retention/preview` 查看保留策略下的过期归档，通过同路径的 `POST` 预览指定产物的清理计划。每次最多选择 50 个引用，解析后最多涉及 500 个实例。Go 在同一只读事务中核对部署、回滚、执行图和共享副本，返回实例列表和 `planDigest`。仅 `eligible=true` 的实例能进入清理队列。共享实物还有其他引用时，`DETACH` 只解除本次选中的引用。

混合部署时继续将 `POST /api/v1/artifact-retention/prune` 交给 Nest，并保留清理 Worker。确认时会重新计算计划，保护状态或实物身份变化导致摘要失效时返回 409。此时需重新预览并核对。独立 Go 模式当前仅支持预览、查询已有清理任务和登记重试，不能独立完成清理。

在编译 API 后运行 `VEYOPS_TEST_CLEANUP_PREVIEW_GATEWAY="$VEYOPS_BINARY" node --test apps/api/dist/tests/artifact-retention.test.js`，配置 `VEYOPS_TEST_POSTGRES_URL` 后同时覆盖两种数据库。测试关闭清理 Worker，在隔离数据库中校验旧摘要被拒绝、新摘要可以确认，并核对计划入队结果。
