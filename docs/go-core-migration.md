# 维序核心后端 Go 迁移实施方案

**切换时请先看[独立运行审查与验收](go-cutover-review.md)和[安装与回退](go-install.md)。** 下文保留各批次立项时的设计、对照过程与阶段状态。首版安装包使用 `start.sh`，对应 `veyops serve --standalone`。不带独立运行参数的 `serve` 用于兼容网关。

迁移工单已于 2026-12-10 建立。开发顺序、依赖和关闭条件见[第 9 节工单台账](#migration-issue-register)。第三批合入后的下一份 PR 和后续优先级见[当前开发顺序](#post-wave3-order)。迁移前基线为包含 Git 来源选仓（#62）和镜像重建参数（#53）的主线。代码链接使用仓库相对路径，便于在同一提交上核对。

## 1. 交付目标与边界

用户继续在同一个 React 工作台管理项目发布、服务监控、镜像、容器、命令和任务。项目图仍由开始节点收集输入、中间节点执行、结束节点登记工作区及镜像。多目标命令同时发起，按目标返回失败和异常。迁移的收益用实测的 API 延迟、常驻内存、连接数、任务排队和恢复正确性衡量。SSH、远端构建、镜像传输耗时分别计量。

| 部分 | 最终交付物 | 进程与数据责任 |
|---|---|---|
| 核心 API | 首版以 `veyops serve` 启动 HTTP 和一个内嵌 Worker，`migrate` 管理数据库升级，`backup`/`restore` 处理备份 | 一个 Go 进程同时提供前台和后台能力，SQLite 和 PostgreSQL 均采用此部署方式。沿用数据目录、会话和反代。既有 TS split-worker 安装按照第 8.1 节切换；独立 Go Worker 的交付条件见第 6 节。 |
| 前端 | 保留 `apps/web`、React、TypeScript、Vite 和现有路径 | 对外继续使用同源 `/api/v1` 和会话 Cookie。用真实页面走登录、项目配置、草稿、任务流、日志重连和错误提示。 |
| AI Agent | 从 `apps/api/src/modules/ai` 和 `infrastructure/ai-provider` 抽出独立 TS 包和可选进程 | 模型适配、上下文构造、工具循环、流式输出在 TS；Go 持有身份、授权、凭据、提案审批和业务副作用。关闭 Agent 后核心运维独立可用。 |
| 独立 Docker CLI | 继续从 docker-manager 发布 `dm`，两个项目共同依赖版本化 Docker SDK | CLI 独立连接 Docker/Registry。平台按服务器与凭据选择端点，耗时操作由内嵌 Worker 处理。开发和验收见第 7 节。 |
| 存储和远端 | 默认 SQLite，可选 PostgreSQL；Docker Engine、SSH/SFTP、Git 使用 Go 适配器 | 业务引用继续保存平台 UUID、项目仓库 ID、服务器 ID、镜像 ID/digest 和工作区引用。宿主机和用户编写的 Shell 继续按现有行为运行。 |

## 2. 现有后端审视

| 核查对象 | 可保留的契约 | 迁移时优先拆分的边界 |
|---|---|---|
| [应用装配](../apps/api/src/app.module.ts)、[启动中间件](../apps/api/src/bootstrap.ts)、[独立 Worker](../apps/api/src/worker.ts) | 当前是 NestJS/Express 模块化应用。启动统一挂载守卫、DTO 校验、响应封装、错误过滤和静态资源；Webhook 验签使用原始字节，配置分发有专门请求体上限。 | 按真实注册的 Controller、Task Handler 和注入关系建清单。记录路径、角色、读写、事务所属模块及实际启用的后台定时器。将 TS 的 API 内嵌启动钩子和独立 Worker 入口分开取证。Go 由 serve 统一注册后台作业并启动一次，后台包与 HTTP 路由分开构造。 |
| [项目资源](../apps/api/src/modules/projects/projects.service.ts)、[执行图](../apps/api/src/modules/execution-graphs)、[任务](../apps/api/src/modules/tasks) | 项目与服务、开始节点、发布版本与运行实例有独立身份；配置编辑与已执行历史分开。任务表、日志和租约已能跨进程协作。 | 分离路由、应用命令、读投影、数据库适配和远程执行。将图的校验与编译做成确定性的纯函数；Runner 通过 Work Port 申请任务，结果通过持久记录推进图。 |
| [Docker](../apps/api/src/infrastructure/docker)、[SSH](../apps/api/src/infrastructure/ssh)、[构建执行](../apps/api/src/infrastructure/build-runner) | 已集中部分协议原语、端点身份、限流和恢复逻辑。平台管理动作和用户脚本有清楚的责任边界。 | 协议包只管连接、类型转换、取消和错误映射。建任务、预览、审批、审计、重试判定属于应用层；重建、迁移和回滚保留持久状态机。 |
| [数据库](../apps/api/src/core/database/database.service.ts)、[迁移链](../apps/api/src/core/database/migrations.ts)、[备份](../apps/api/src/core/database/backup.ts) | Kysely 当前在启动时迁移。SQLite 启用 WAL、外键、5 秒 busy timeout；PostgreSQL 按 search_path 选择迁移表，显式处理 JS 安全整数。备份包含清单和校验。 | 先接管读取和事务契约，再接管迁移入口。校验迁移账本、所有索引/约束、文件布局和恢复完整性。持久层禁止把 JSON 数值无条件解码为 float64。 |
| [鉴权](../apps/api/src/modules/auth)、[凭据](../apps/api/src/modules/credentials)、[AI 工具](../apps/api/src/modules/ai) | 角色、会话撤销、凭据轮换、任务确认和审计与资源绑定。某些 AI 服务会直接访问任务或执行图。 | Go 成为最终授权处。旧 scrypt 摘要、会话哈希和 AES-GCM 的 nonce、认证标签、编码及关联数据均有跨语言向量；首次启动并发创建 root、轮换后缓存失效、旧待执行提案拒绝均需验收。 |

### 2.1 基线清单如何产生

第 0 批的可执行基线以 `pre-go-20261209` 为源版本。运行命令、逐模块测试映射、路由与写表清单、双库备份回放及实测口径见[第 0 批验收说明](../tools/migration-baseline/README.md)。

从 [入口装配](../apps/api/src/app.module.ts) 开始递归展开 imports、providers、controllers，另列 [Worker](../apps/api/src/worker.ts) 的生命周期注册、健康探针、HTTP 下载、静态文件和 SSE。对照 React 的 API 调用和现有真实 API 测试，补全动态注册、原始请求体以及省略字段和 null 的差异。阶段 0 输出 `route / method / role / owner / side effect / test` 和 `taskType / handler / lease / recovery` 两张可机器比较的清单。发现只有源码而无运行入口的类型，记录“历史数据解码”“共享执行逻辑”或“停用”，由测试验证可达性。迁移完成条件是启用入口、持久任务种类和后台作业逐项有归属。

## 3. 目标架构与技术选型

优先以一个 Go module 组织模块化单体，首版由一个 serve 宿主装配 HTTP、应用服务和内嵌 Worker。API 在事务中登记任务，Worker 通过持久化接口领取、续租和提交回执。单团队部署只需核心进程、一个数据库和按需启用的 Agent。先保持现有端口、会话和应用路由，阶段切换由同源入口按能力选择所有者。

```mermaid
flowchart TD
    Web["React 工作台"] --> API["Go HTTP API"]
    API --> Use["业务用例与权限"]
    Use --> DB[("SQLite 或 PostgreSQL")]
    DB --> Worker["Go serve 内嵌 Worker"]
    Worker --> Ops["Docker、SSH、Git 适配器"]
    Ops --> Targets["管理侧与目标服务器"]
    API --> Agent["TS Agent"]
    Agent --> Tools["工具请求与审批"]
    Tools --> Use
```

读请求可直接走授权读模型。写请求先登记意图；Worker 从数据库领取任务，远端回执写回同一任务。首版 API 与 Worker 运行在同一进程。图中二者通过数据库交接作业，这个接口也为将来迁出 Worker 保留边界。

| 位置（规划） | 责任 | 依赖规则 |
|---|---|---|
| `cmd/veyops`、`internal/bootstrap` | 组装配置、生命周期、HTTP、数据库连接、Worker、Agent RPC；接收 SIGTERM 进入排空 | 构造函数手工注入，启动时校验必需配置；全局状态只放只读配置。 |
| `internal/httpapi`、`api/openapi` | chi 路由、中间件、严格解码、WebHook 原始字节、SSE、文件流；前端共享生成类型 | handler 取 actor、校验入参、调用用例和序列化。只在适配边界转换状态码及错误结构。 |
| `internal/<domain>` | 按模块映射表拆分领域。每个域暴露窄用例接口；repo 方法按业务意图命名，显式传 ctx 和事务 | 跨域通过应用服务和带版本的数据契约。读视图可直接做命名查询，读事务与命令写事务独立。 |
| `internal/store/{sqlite,postgres}`、`internal/queue`、`internal/scheduler` | SQL 方言、任务领取、去重键、租约、回执、日志游标、定时槽和积压指标 | 业务层选择“抢占”“确认”“完成”等操作，由存储适配保证原子性；事务里只做本地状态变更。 |
| `internal/adapters/{docker,ssh,git,registry,agent}` | 远程协议、目标身份、证书与连接生命周期、传输限额 | 域定义消费方接口。适配器无权自行创建业务任务、提交审批或覆盖项目凭据。 |
| `apps/agent`、`apps/web`、`contracts` | TS Agent 与 React 分别依赖版本化协议；测试共享请求、响应、事件和故障样例 | Agent 内部通信与对用户的 HTTP 分开鉴权。公共契约发布前运行 Go/TS 两边的兼容测试。 |

| 能力 | 首选及落地方式 | 验收选择依据 |
|---|---|---|
| HTTP / OpenAPI | `net/http` + `github.com/go-chi/chi/v5`；`oapi-codegen` 生成 Go DTO、接口与类型检查，前端逐步生成 TS DTO。先固化 JSON API，再单独记录 SSE、下载、Webhook 二进制契约。 | `httptest` 对照 Nest 响应信封、可选/必填/未知字段、状态码、Cookie、CORS/同源策略；静态 SPA fallback 保持 API 404 独立。[chi](https://github.com/go-chi/chi) · [oapi-codegen](https://github.com/oapi-codegen/oapi-codegen) |
| SQL | `database/sql`；PostgreSQL 用 `pgx/v5/stdlib`，SQLite 用 `modernc.org/sqlite`。命名 SQL 使用 `sqlc` 为两个 dialect 分别生成；复杂 SQLite 特性或代码生成器尚未覆盖的语句使用显式 SQL 并跑双库契约。 | SQLite 的 sqlc 支持成熟度与 PostgreSQL 有差异；先做任务领取、索引分页、RETURNING、JSON 与备份试点，保留手写热点。[sqlc 支持矩阵](https://docs.sqlc.dev/en/stable/reference/language-support.html) · [pgx](https://pkg.go.dev/github.com/jackc/pgx/v5/stdlib) · [SQLite 驱动](https://pkg.go.dev/modernc.org/sqlite) |
| 迁移管理 | `pressly/goose/v3` 管理接管之后的成对 SQL；需要数据转换时用受测试的 Go 迁移。既有 Kysely 执行记录保持可读，迁移入口明确互斥。 | 空库安装、基线升级、失败回滚、双进程同时启动、PostgreSQL 自定义 schema 和备份恢复均通过，才切迁移所有权。[goose](https://github.com/pressly/goose) |
| Git、SSH 与 Docker | Git 数据面以 `go-git/v5` 为适配起点；提供方列表用 `net/http` 的带超时客户端。SSH 使用 `golang.org/x/crypto/ssh`，SFTP 使用 `github.com/pkg/sftp`。Docker 使用官方 Moby Go client/API，详见 Docker 专章。 | 固定工具链、go.mod/go.sum 和目标 CPU 架构；验证托管平台、自建子路径、主机密钥、远程工作区以及引擎协商矩阵。[go-git](https://pkg.go.dev/github.com/go-git/go-git/v5) · [SSH](https://pkg.go.dev/golang.org/x/crypto/ssh) · [SFTP](https://pkg.go.dev/github.com/pkg/sftp) · [Docker SDK](https://docs.docker.com/reference/api/engine/sdk/) |
| 并发与定时 | `context`、`sync`、`golang.org/x/sync/errgroup`、`semaphore` 支撑有界 I/O；使用 `robfig/cron/v3` 显式启用五段解析器，在数据库记录触发槽。 | 校验标准五段 cron、时区/夏令时和补触发策略；协程仅作为执行资源，持久状态决定能否执行。[cron](https://pkg.go.dev/github.com/robfig/cron/v3) · [errgroup](https://pkg.go.dev/golang.org/x/sync/errgroup) |
| 观测与测试 | `log/slog` 结构化日志、OpenTelemetry traces/metrics、仅受控诊断入口开放 `pprof`；`testing`、`httptest`、`go test -race`、真实 Postgres/SSH/Docker、Playwright 复用前端验收。 | 使用 trace_id 关联请求、运行、任务和远端回执。指标标签使用操作种类与结果；主机、项目、任务 ID 进入追踪与授权日志以控制指标基数。[OpenTelemetry Go](https://opentelemetry.io/docs/languages/go/) |

## 4. 三个跨语言和跨主机契约

**React 与 API。** 保持 `/api/v1`、`veyops_session`、角色、分页、HTTP 状态、409 的结构化冲突、受控重试、图的 expectedRevision 和 run 幂等键。以实际 TypeScript 请求为样本，特别验证未提供、null、空字符串/数组、毫秒时间和安全整数。SSE 比较事件名、数据格式、心跳、断开重连和最后一条日志；文件下载保持文件名、长度和流中错误处理。读请求镜像到 Go 时只回一份响应；HTTP GET 中隐含刷新/远程探测的接口按副作用接口处理。

**Go 与 TS Agent。** 抽出模型调用、工具 schema、上下文裁剪和对话编排；Go 负责对话资源归属、策略和提案执行。内部 API v1 使用 HTTP/JSON 与 SSE，单机 Unix socket/容器私网，跨主机时启用 mTLS；每次调用携带经过校验的会话/任务身份、作用域、短期有效签名、trace_id、deadline。定义 start/resume/cancel、token delta、tool proposed、approved/rejected、completed/failed 和单调事件序号；Go 以 `run_id + tool_call_id` 幂等登记，重复请求返回原结果。只读工具与写工具区分。写工具需 Go 复核 actor、资源、批准策略、参数摘要和当前版本后创建常规任务，关闭浏览器不撤销已入队的任务。Agent 通过带权限接口读取最小上下文，模型凭据短期提供或由 Go 代理模型访问。日志、审计和回放样例脱敏。演练模型超时、工具回执丢失、进程中断后恢复、重复回调与审批期间权限被收回。

**Go 与无 Agent 目标机。** 按现有主机指纹固定身份，单次会话独立取消；凭据轮换淘汰连接池，任务继续核验身份。Git 来源发现只读摘要 API；登记后才读取 refs；开始节点为多个仓库保留各自凭据和版本，锁定执行时解析出的 commit。远程克隆必须落在目标服务器已分配的工作区，`example.git` 默认落入 `<executionDir>/example`。优先实现两种明确的数据路径：本地用 go-git；远程以 Go 端创建隔离 checkout 并经 SFTP 暂存/校验/原子更名，或经验证的远程文件系统适配。比较二进制大仓吞吐、磁盘空间、软链、可执行位、`.git` 保留和最终所有权；验证 LFS、submodule、浅克隆、Tag/SHA、私有仓库和目标机专属内网可达性。控制面无法访问仓库、远端 Git 扩展或规模未达标的目标，保留原已授权 SSH 执行路径到达等价门槛；界面显示使用哪条路径及原因。若必须由目标本地进行原生大仓检出且不能运行既有 Git，再单独决策按次上传验签的 Go helper，其生命周期、清理和兼容要求另行验收。系统 Docker 管理统一经 Engine API；用户执行图中的自定义命令保持自由。

## 5. 现有业务模块逐项迁移清单

核对范围为 `apps/api/src/modules` 下的 36 个一级目录，以及实际装配这些目录的入口。表中 Go 包名均相对于拟建 Go 核心的 `internal/`。阶段名称表明依赖关系，表格的显示顺序不代表每一行必须串行开发。每个业务模块的最后一列链接到负责其迁移的工单。表中列出主要事务入口，完整 DDL 从迁移历史和实际数据库导出。

### 入口、存储和外部适配

| 当前入口 | 去向与交付 | 迁移时的核查方法 |
|---|---|---|
| `main.ts`、`bootstrap.ts`、`app.module.ts` | 分离 HTTP 装配、后台作业装配和生命周期管理。保留 `/api/v1`、Cookie、角色校验、分页、状态码、未知字段拒绝、嵌套错误详情、SSE、下载和 React 静态资产入口。 | 使用 React 的实际请求录制契约。图 Webhook 对原始字节验签，当前单独限制 1 MB 且禁止自动解压；配置文件预览有单独的 1600 KB 限制。分别验证边界、流式响应头、401、403 和 409。 |
| `worker.ts`、各服务的启动钩子 | 首版将调度器与 handler 装配在 Go 宿主内。集中登记各周期任务的 owner、触发条件、抢占方式、停机期限和可重入性。任务、保留清理、图推进、触发扫描、日志/运行时发现、地址探测、配置检查、通知和备份都需入册。 | 从一个 serve 命令启动，对每种启用的调度器验证只注册一次。异常退出后从数据库继续处理到期作业；切换前关闭旧侧相应的领取、过期回收与后台调度。 |
| `core/database` 及迁移、备份 CLI | 设置专门的迁移、备份、恢复子命令。保存 Kysely 已执行版本、表和索引、历史 JSON、外键、主键及时间戳含义。复用历史备份所需的原主密钥。Go 新迁移从已验证的基线继续编号。 | 对同一份脱敏已有数据分别验证 SQLite、PostgreSQL 的升级、空库初始化、索引、回滚及恢复；验证 PostgreSQL 非默认 schema、毫秒 BIGINT 与前端安全整数边界，SQLite 的 WAL、外键、busy timeout 和写锁。 |
| `core/config.ts`、`initial-configuration.ts`、`version.ts`、`http.ts`、结构化异常 | 统一读取数据根、时区、密钥和版本；由单个启动所有者导入一次性加密配置。将 `ExecutionPlanIssue`、字段错误、目标失败列表和当前草稿修订号作为 API 契约。 | 旧配置密文与真实历史凭据可解密；并发启动只创建一个默认配置；导入失败可重试，端口冲突及迁移失败清理已建资源，错误输出不含请求体或密钥。 |
| `infrastructure/ssh`、`build-runner`、`execution-variables.ts` | 用 SSH、SFTP 及受控本地子进程适配器承接主机身份、传输、用户脚本、工作目录、超时、双向取消和脱敏。保留经授权的用户自定义 Shell；为需要在远端运行的 Git 操作明确执行位置。 | 用真实 OpenSSH 验证 host key 变化、非零退出、连接中断、取消、传输截断、相对目录与分片密钥脱敏。本地 Go Git 库无法直接在远端服务器的目录运行，需要在目标执行协议中保留可用路径。 |
| `infrastructure/docker`（含 `app-transfer`） | 通过独立 Docker 适配层提供 Engine 连接、镜像、容器、资源清单、上下文构建、Compose 计划、重建恢复和迁移能力。业务只持有它需要的接口。 | 本地 socket、经 SSH 的远端 Engine、rootless 与中断场景共用契约；对比端口、多网络、卷、不可变 ID、健康状态和逐项回执。 |
| `infrastructure/ai-provider` | 模型协议、流式解析、推理循环留在 TypeScript Agent。Go 平台提供鉴权、受控工具接口及业务动作执行。 | Agent 超时或升级时继续提供运维功能；断开生成请求可释放模型流，确认过的动作可按请求 ID 查询执行结果。 |

现状中 `PipelinesModule` 同时装配构建、产物、发布和 Registry，`ExecutionGraphsModule` 又装配镜像重建。Go 装配清单应逐项对应实际 controller、任务 handler 和 pump。一个 TypeScript 目录可能有多个入口，也可能仅有历史代码。代码基准可从 [应用模块](../apps/api/src/app.module.ts)、[HTTP 启动](../apps/api/src/bootstrap.ts)、[独立 worker](../apps/api/src/worker.ts)、[任务执行器](../apps/api/src/modules/tasks/task-worker.service.ts)、[数据库实现](../apps/api/src/core/database/database.service.ts)核对。

### 身份、主机与项目资源

| 源模块 | 目标包与能力 | 主要数据、依赖及实施顺序 | 可验收的结果 |
|---|---|---|---|
| `auth` | `identity`。用户、会话、角色、默认管理员、改密与撤销。 | 基础阶段，接管 `users`、`auth_sessions` 的写入。保留 scrypt 的盐字符串编码、派生长度、Cookie 与 token 摘要格式。 | 用旧账户在 Go 登录，用现有 Cookie 调用 Go，改密/禁用后两种实现都拒绝旧会话；保留访客、操作员、管理员的当前访问边界。 [#77](https://github.com/Yui100901/veyops/issues/77) |
| `audit` | `audit`。记录操作者、动作、资源及请求关联，支持域服务传入同一个事务。 | 基础阶段，`audit_logs`；为所有写业务提供窄接口。 | 业务事务回滚同时撤销其审计记录；成功记录可定位到真实操作者，敏感值不进入详情。 [#77](https://github.com/Yui100901/veyops/issues/77) |
| `credentials` | `credentials`。加密存储、轮换、检查、引用反查和停用影响。 | 基础阶段。先实现解密兼容与最小授权接口，再接管写入和引用查询。引用跨 SSH、项目仓库、Git 来源、Registry、变量及图等域。 | 导入历史密文后完成一次真实连接；轮换后旧版本检查和来源摘要失效，凭据页保留历史引用，通用列表仅返回脱敏信息。 [#78](https://github.com/Yui100901/veyops/issues/78) |
| `system` | `settings`、`platformbackup`。设置、健康/版本、平台自身备份与下载验证。 | 基础及离线运维阶段，`system_settings`、数据目录、备份 manifest 与数据库专用工具；与业务服务数据库备份分开。 | 在新的数据目录还原已存在的 SQLite/PostgreSQL 备份，以原账户登录并读取旧业务记录，拒绝校验失败的包。 [#79](https://github.com/Yui100901/veyops/issues/79) |
| `servers` | `hosts`、`hostbaseline`。主机、组、SSH 身份与自动执行授权、配置采集、基线、对比和定时检查。 | 资源阶段。主机/组、指纹、`configuration_*`。先静态资源和身份，后接 SSH、预算、采集租约和调度。 | 整组和手选多机均可对比；单机超时保留其他结果，凭据或主机身份变更后停止沿用旧自动执行许可。 [#80](https://github.com/Yui100901/veyops/issues/80)、[#88](https://github.com/Yui100901/veyops/issues/88) |
| `projects` | `projects`、`repositories`。项目、服务与命名地址、项目仓库和分支元数据、环境变量集合、项目卡片和删除引用规则。 | 资源阶段。先项目/服务 CRUD，再接 Git 与凭据、变量和图；项目内添加/归档与引用检查在一致事务中进行。 | 一次项目列表请求不会逐个加载完整执行图；源码多行引用同一项目仓库 ID；使用中的资源不能因并发编辑被误归档。 [#81](https://github.com/Yui100901/veyops/issues/81)、[#82](https://github.com/Yui100901/veyops/issues/82) |
| `git-sources` | `gitsources`。适配 Gitea、GitLab、GitHub 列表，维护完整快照；项目加入复用 `repositories`；图只接收项目仓库 ID。 | 资源阶段。维护 `git_sources`、`git_source_repos` 与项目关联；按实例/远端 ID 去重，发现凭据、检出凭据分开。 | 用 #62 的同名/空仓库、缓存失效、分页中断、批量冲突回滚、源码行回填夹具验收；浏览缓存不发逐仓拉取请求。 [#82](https://github.com/Yui100901/veyops/issues/82) |
| `deployment-targets` | `targets`。部署目标及其服务器成员、目标解析。 | 资源阶段。读取历史 `deployment_targets`、`deployment_target_servers` 和资源引用。主机分组与常用目标仍可编辑。 | 存量执行配置仍能解析历史目标的有序成员。涉及可编辑分组的预览与执行冻结在 #86、#99、#102 核验。 [#81](https://github.com/Yui100901/veyops/issues/81) |
| `service-configs` | `serviceconfig`。服务/环境配置、变量覆盖关系、检出仓库关系、Compose 模板及修订。 | 资源阶段迁移项目变量、变量集合与服务的仓库关联。读取历史服务环境配置、变量覆盖和 Compose 版本，执行按保存的修订引用。 | 用现有项目、环境、服务三级数据验证覆盖顺序、显式 reveal、Compose 修订引用与变更检查；同一配置在预览与执行得到一致结果。 [#81](https://github.com/Yui100901/veyops/issues/81) |
| `portal` | `portal`。项目目录、服务门户、服务交付状态与个人收藏。 | 查询阶段，读取项目、服务地址、健康及最近交付投影，只写 `service_portal_favorites`。 | 两个用户的收藏互相独立；项目、服务、地址和查询条件组合与旧版一致，大项目列表保留分页/聚合性能。 [#76](https://github.com/Yui100901/veyops/issues/76)、[#81](https://github.com/Yui100901/veyops/issues/81) |
| `search` | `search`。跨资源搜索及镜像库存搜索。 | 查询阶段。按现有可见范围直接读分域查询和缓存，限制返回量，保留跳转所需 ID。 | 相同关键字在不同权限下返回同一组可见实体；搜索现存库存不会触发全网 Docker 刷新。 [#76](https://github.com/Yui100901/veyops/issues/76) |

### 任务、日常运维、可观测性

| 源模块 | 目标包与能力 | 主要数据、依赖及实施顺序 | 可验收的结果 |
|---|---|---|---|
| `tasks` | `tasks`、`scheduler`、`tasklog`。持久任务/目标/步骤、领取与续租、按服务器准入、日志偏移、取消、部分失败及人工核查状态。 | 执行基础阶段。核心写入为 `tasks`、`task_targets`、`task_steps`；任务完成还会通知图、部署和通知系统。执行图和普通操作共享主机容量，领取方式需与存储方言匹配。 | 双库测试用两个所有者竞争同一任务，只产生一个有效租约；超时/断连后旧 owner 不能覆盖新结果；取消不会误报已执行目标；UTF-8 日志按字节偏移续读，超限清理可恢复。 [#83](https://github.com/Yui100901/veyops/issues/83)、[#84](https://github.com/Yui100901/veyops/issues/84)、[#85](https://github.com/Yui100901/veyops/issues/85) |
| `command-center` | `commands`。命令模板、用户输入和目标解析、保存常用目标、批量异常与目标重试。 | 执行基础之后。读主机/组、写任务；保留 `saved_targets` 和命令模板的版本。 | 多机同时入队，在已有容量约束下独立运行；慢主机不阻挡其他主机启动；成功、失败、超时和未知按目标显示，定向重试只创建对应工作。 [#85](https://github.com/Yui100901/veyops/issues/85) |
| `operation-plans` | `operationplan`。日常运维命令链、条件、计划版本和预览。 | 运维执行阶段。`operation_plans`、`operation_plan_versions`，依赖命令、任务、主机事实。保留该类图的单开始节点规则，与项目 CI/CD 图分开。 | 版本变化后旧预览不能提交；按 OS/包管理器选分支，运行中编辑不改变已冻结版本；同目标步骤顺序和失败策略一致。 [#86](https://github.com/Yui100901/veyops/issues/86) |
| `operation-schedules` | `operationschedule`。一次性、间隔和 Cron 计划、目标批准、确认窗口、漏跑记录。 | 调度阶段。`operation_schedules`、`operation_schedule_runs`，绑定源版本、时间带、目标快照和执行权限。 | 同一计划时隙只生成一条记录；覆盖时区、跨日和夏令时、worker 重启、批准后目标改变的暂停/确认路径。 [#87](https://github.com/Yui100901/veyops/issues/87) |
| `config-files` | `configfiles`。分发前差异预览、按主机写入、备份/恢复和失败项重试。 | 运维执行阶段。`config_file_previews`、`config_file_changes`，复用 SSH/SFTP、任务与临时文件存储。 | 预览后文件被修改时需重新确认；多主机某台断连可追踪；恢复前验证目标身份/文件内容；超时清理不删进行中的备份。 [#86](https://github.com/Yui100901/veyops/issues/86) |
| `external-jobs` | `externaljobs`。外部定时作业回执、周期、漏跑/迟到、订阅和人工归属。 | 调度阶段。`external_jobs`、`external_cycles`、`external_receipts`，外部回执不依赖内部命令执行器。 | 相同上报重放不会产生两个告警；停用、过期 token、跨周期迟报和恢复后补算的结果与旧系统一致。 [#87](https://github.com/Yui100901/veyops/issues/87) |
| `monitoring` | `hostmetrics`、`capacity`、`snapshot`。主机趋势、挂载盘容量归因及 CPU/内存/端口现场快照。 | 观测阶段。`monitor_hosts`、`monitor_samples`、`mount_capacity_*`、`incident_snapshots`。按主机分担采样，短时快照和大目录扫描分别限流。 | 有不可读设备时保留其余样本；PID 复用不会串联进程 CPU；过期采集权不得覆盖新样本；验证趋势窗口与保留期。 [#89](https://github.com/Yui100901/veyops/issues/89) |
| `service-logs` | `servicelogs`、`runtimes`、`incidents`。共享主机日志源/SSE、运行服务发现与操作、挂载盘点、服务监控、告警认领交接、维护窗口、影响预览和附近变更。 | 观测阶段先切只读查询，随后逐个移交 collector、SSE、告警写入和运行操作；覆盖 `service_log_*`、`service_monitor_*`、`service_runtime_discovery`、`runtime_operations`、`incident_*`、维护窗口等。 | 多位用户查看同一来源只采集一次；慢订阅者不会阻塞采集。重叠维护窗口、同机故障合并、认领冲突、交接时间线、重启前影响预览均有回归。 [#90](https://github.com/Yui100901/veyops/issues/90)、[#91](https://github.com/Yui100901/veyops/issues/91) |
| `address-probes` | `addressprobe`。服务地址周期探测与从多台主机诊断同一 URL。 | 观测阶段。`address_probes`、`address_probe_slots`、样本与诊断行；区分管理端探测和目标主机发起。 | 不同网络视角分别返回 DNS/连接/TLS/HTTP 证据；一个探测点失败不抹去其余结果；改地址后旧采样不可写回新 revision。 [#88](https://github.com/Yui100901/veyops/issues/88) |
| `notifications` | `notifications`。站内事件、已读、订阅、邮件偏好与投递、探测/监控告警对接。 | 观测阶段。业务事务记录待通知事件，后台分发；`notification_events`、`user_notifications`、`notification_mail` 保留防重键、租约与退避。 | 相同事件只生成一次用户通知；发件进程退出能接续待投递记录；SMTP 已接受但回执丢失时保留不确定性，不承诺端到端恰好一次。 [#92](https://github.com/Yui100901/veyops/issues/92) |
| `service-protection` | `serviceprotection`。项目业务 PostgreSQL 的异机备份、隔离恢复验证、保留清理和周期调度。 | 运维写入后期。`service_protection_configs`、`service_protection_copies`、`service_protection_jobs`；依赖 SSH、身份核查、任务及 `pg_dump/pg_restore`。 | 独立核对源、备份和验证目标身份；真实 PostgreSQL 导出并在隔离目标恢复，生产库不被写入；验证校验和、失败清理和保留策略。 [#98](https://github.com/Yui100901/veyops/issues/98) |

### 镜像、容器、构建发布与 Agent

| 源模块 | 目标包与能力 | 主要数据、依赖及实施顺序 | 可验收的结果 |
|---|---|---|---|
| `registries` | `registries`。Registry 连接、鉴权、分页浏览库/标签、推送 digest 证据。 | Docker 读取阶段。`registries`、`registry_repositories`、`registry_tags`，分离 Registry HTTP 与 Engine 两个客户端。 | 自建仓库、私有仓库、凭据轮换、分页和权限失败回归；清除过期缓存且不向其他主体暴露私有标签。 [#94](https://github.com/Yui100901/veyops/issues/94) |
| `images` | `images`、`containers`。镜像库存/详情和操作、离线导入导出、容器创建、按项诊断及目标删除前检查。 | Docker 阶段。先库存、镜像 inspect 与引用查询，再切写操作和归档流；依赖 `server_image_inventories`、任务回执及清理保护。 | 对真实 Engine 验证镜像 ID 与可变 tag 分离、tar 校验与流式导入导出、断开的主机按项展示，删除前引用变化会阻止执行。 [#93](https://github.com/Yui100901/veyops/issues/93)、[#94](https://github.com/Yui100901/veyops/issues/94)、[#95](https://github.com/Yui100901/veyops/issues/95) |
| `docker-fleet` | `dockerfleet`。多机镜像同步、清理、导出、保护与证据，按项预览/确认/重试。 | Docker 写入阶段。`docker_fleet_batches/items/pins` 三组表、任务、Registry、运行时引用及其他进行中的 Docker 操作。 | 选择一部分条目确认只执行勾选项；并发重试不重复写；发现新引用或受保护项跳过并给出原因；一个目标失败保留其他项回执。 [#95](https://github.com/Yui100901/veyops/issues/95) |
| `container-recreations` | `containerrecreate`。按原配置或指定不可变镜像执行替换，失败后恢复。 | Docker 恢复阶段。`container_recreations`；当前按预览和独占回执直接驱动重建/恢复，切换到持久作业时保留现有响应、状态与确认语义。 | 停止态/运行态、匿名卷、网络、端口和启动策略均保留；在创建已生效但响应丢失处中断，依资源 ID 恢复，拒绝碰触同名无关容器。 [#96](https://github.com/Yui100901/veyops/issues/96) |
| `app-transfers` | `apptransfer`。容器应用包、镜像和卷导出、Compose 导出、跨主机恢复映射。 | Docker 恢复阶段。`docker_app_packages`、`docker_app_transfers`、逐项回执和磁盘包；拆开包读写、Engine 捕获、恢复计划与任务。 | 真实两端 Engine 验证在线/离线包、volume 和 bind 映射、冲突预览及中断恢复；归档截断、越界路径、非空目的卷受控失败。 [#97](https://github.com/Yui100901/veyops/issues/97) |
| `artifacts` | `artifacts`。产物定义、来源、可用性、工作区/镜像引用、物理删除、保留策略和历史复用。 | 发布基础阶段。`artifacts`、`artifact_sources`、定义及 `artifact_cleanup_*`；将引用关系和远端物理事务分开，清理按对象身份记录意图。 | 手动删远端目录后正确提示失效；工作区作为整体登记，镜像以不可变身份核查；多个引用共享实物时，清理不会删除仍受保护的数据。 [#100](https://github.com/Yui100901/veyops/issues/100) |
| `image-rebuilds` | `imagerebuild`。从固定 commit 或历史工作区重新构建，关联新旧镜像与历史参数。 | 发布基础和 Docker 构建适配完成后。`image_rebuild_previews`、图/产物来源和 `IMAGE_REBUILD` 任务。完整移植 #53 的非敏感外部构建参数引用、来源变更再确认、执行前复核与历史证据。 | 同一预览被重复提交只建一个任务。验证旧格式记录、分支推进、工作区丢失、凭据失效、参数变化或转敏感；真实 Engine 验证新镜像实际使用确认参数且旧标签及原容器可继续使用。 [#101](https://github.com/Yui100901/veyops/issues/101) |
| `builds` | `builds`。工作区准备、固定 SHA 检出、构建命令与 Docker 构建执行、凭据传递及日志。 | 发布执行阶段。依赖主机、Git、任务、工作区、Registry、产物；平台发起的 Docker 操作走 Docker 适配，用户 Shell 的解释语义保留。 | 多仓在所选远端执行目录下按仓库名检出；保留目录边界、真正执行位置、自动执行隔离能力检查；历史构建凭据不出现在命令回显。 [#100](https://github.com/Yui100901/veyops/issues/100) |
| `deployments` | `deployments`。部署记录、发布请求、策略、源码审核、运行版本核验及证据。 | 发布执行阶段。维护 `deployment_records`、`repository_source_reviews`、`service_version_*`；图运行、产物、目标和远端 scope/path 锁参与同一业务动作。 | 权限或目标身份变更后预览失效；并发发布同范围/目录无法交错；失败不会把旧运行容器显示为新版本；存储声明版本和现场观察证据可分别核对。 [#102](https://github.com/Yui100901/veyops/issues/102) |
| `pipelines` | `deliveryexec`。保留当前图依赖的快照/执行 profile、构建或发布任务、Compose 和健康检查；单独登记旧 controller 的实际使用情况。 | 发布执行阶段。`pipeline_runs`、任务和关联版本仍可能被图使用。`PipelinesModule` 注册共享服务以及其他领域的 controller，源码中的 `PipelinesController` 没有被该模块注册。 | 用现有 graph 生成的 PIPELINE 负载、存量任务和工件验证执行结果；比较线上路由清单，避免新增历史公共端点。 [#102](https://github.com/Yui100901/veyops/issues/102) |
| `execution-graphs` | `flows/definition`、`flows/runner`、`flows/triggers`。草稿/发布/模板、入口和结束、节点调度、目标预览、工作区、自动发布及三类触发。 | 发布编排阶段按“定义与查询→预览→发布版本→图推进→真实触发”分切。涉及 `execution_graphs/versions`、`execution_flow_runs`、`execution_node_runs`、触发时隙、上游事件及发布批次。 | 使用同一发布版本验证最小/完整模板、多开始、分支并行、汇合/多结束、失败/取消、历史产物及仅部署；重复 Webhook、轮询同 SHA、上游完成重放只形成一次有效运行。 [#99](https://github.com/Yui100901/veyops/issues/99)、[#103](https://github.com/Yui100901/veyops/issues/103)、[#104](https://github.com/Yui100901/veyops/issues/104) |
| `pipeline-hooks` | `deliveryhistory` 内保留必要资料读取，清点旧 Webhook 标识与迁移工具。 | 兼容清理阶段。`PipelineHooksModule` 及旧控制器存在于源码，当前启动模块未装配；现行图 Webhook 由 `execution-graphs` 提供。 | 用历史数据库和当前路由清单核查旧表引用，记录迁移/保留/淘汰决定，验证切换前后对外可触发的端点集合相同。 [#104](https://github.com/Yui100901/veyops/issues/104) |
| `pipeline-triggers` | `deliveryhistory`。清点旧定时/轮询记录和历史查询消费者，现行调度由 `flows/triggers` 独占。 | 兼容清理阶段。`pipeline_triggers`、`pipeline_trigger_history`；原 TaskWorker 可选注入旧服务，当前装配注册图 trigger pump。 | 含历史记录的备份仍可还原；同一时隙不会被两个执行器重复消耗；有证据表明仍使用的历史只读数据先转成兼容查询。 [#104](https://github.com/Yui100901/veyops/issues/104) |
| `ai` | TS Agent 保留模型调用、上下文、对话和建议生成。Go 的 `agentgateway` 承接操作者身份、策略核验、确认、审计、批准后动作的幂等提交与查询。 | 在执行域前先定义工具和身份契约，最后切换现存 `AiToolsService`、图提案、失败诊断和自动维修等调用。明确 `ai_*` 各表的唯一写入方，运行中 AI 不直接改 Go 任务/项目表。 | 真实发起任务必须在 Go 再次检查权限、确认、资源 revision 和幂等键；复现只读、确认、完全控制三种模式；Agent 重启后按动作 ID 对账，停用 Agent 后人工运维仍可用。 [#105](https://github.com/Yui100901/veyops/issues/105) |

### 从模块表落到首个可审查 PR

1. 在 TS 基线生成实际路由、装配的任务 handler、所有周期任务与写表清单。对查询、流式读取、命令提交/确认、后台补偿四类入口分别记录当前 owner。给 `pipeline-hooks` 等仅有源码的入口单独标记。
2. 首条贯穿 React、API 和数据库的切片为项目门户与搜索 [#76](https://github.com/Yui100901/veyops/issues/76)，从已认证的同源入口比较状态码、可见性、排序、游标和查询数。第 2 批由 [#82](https://github.com/Yui100901/veyops/issues/82) 单独接管仓库目录和加入事务，使用旧版 #62 的同名、重名关联、私有仓库及凭据轮换样例验收。
3. 选一条可观测的多机写任务作为首个 worker 切片。提交前冻结目标，各目标独立计时并按主机容量入场，保存回执、日志和终态。至少在“领取后尚未发送”“远端返回前”“远端完成尚未入库”三个位置主动终止 worker 并验证恢复结果。
4. 对每个模块保存验收证据：双数据库契约、现有 React 入口回归、取消及重启用例、影子比对结果、切换的 owner、回退方法。对 Docker/SSH/Git 的远端写入使用测试主机或隔离 Engine；生产影子运行仅生成计划或读取证据。

## 6. 并发模型与执行语义

### 从当前调度器迁移时要保住什么

| 现有入口（相对 `apps/api/src`） | 已有行为 | Go 接手时的验收 |
|---|---|---|
| `worker.ts`、`modules/tasks/task-worker.service.ts`、`task-lease.ts` | 独立 Worker 可启动多个调度器。任务轮询间隔 1 秒，每轮最多领取 50 项；任务租约 60 秒，SQLite Worker 所有权租约 45 秒。超时后把结果不明的执行记入 `NEEDS_ATTENTION`。 | 维持现有状态名及恢复语义；独立配置认领批量、实际执行并发和心跳间隔。这三个值的作用不同。 |
| `modules/tasks/server-execution-queue.ts`、`infrastructure/ssh/multi-target.executor.ts` | 同一主机上，执行流与运维目标共享 FIFO 槽位；目标开工前再次判断容量。批量操作逐目标记录状态、退出码及失败阶段。 | 加入一批主机时一次创建全部目标记录，空闲主机同时开始。一台失败继续收集其他主机的结果；显式选择顺序或停止策略的任务按保存的策略运行。 |
| `modules/execution-graphs/graph-runner.service.ts` 中 `settle`、`advance` 与工作区复核，`graph-run-lifecycle.ts` 中 `flowSelection` | 按开始入口、条件和已选入边决定就绪节点。简化流程对同一工作区有并发限制，编译器能识别的互不包含构建目录可并行。 | 对同一已发布图版本和输入，TS/Go 的入选节点、判定边、跳过原因、任务数、结束状态逐条一致。不得由普通分叉直接推导所有相邻 Shell 可同时写盘。 |
| `modules/execution-graphs/target-batch-preview.ts`、`graph-triggers.service.ts`、`modules/service-logs/service-sample-queue.ts` | 多目标预览现为 4 路并发，按输入顺序返回逐台错误；触发器保存事件键；采样队列合并重复需求并管理活动主机。 | 预览保留进度与全部错误。重启、重复 webhook、同一时间槽的调度竞争各只生成一次逻辑运行。手动刷新能和同目标已在途的读取合并。 |
| `modules/tasks/tasks.controller.ts`、`task-log.service.ts`、`modules/service-logs/service-logs.service.ts` | 任务日志以 UTF-8 安全的字节偏移续读，SSE 使用 `Last-Event-ID`。服务日志从已采集记录读窗口，数据变化通知加 15 秒轮询能看见其他进程写入，订阅更新时复核权限。 | 保持两种流各自的 HTTP 事件、ID、分页和终止条件。增加观察者只增加分发成本，用户刷新页面不会让每个连接重新 SSH 扫描。 |

### 首版内嵌 Worker 的宿主边界

以“对 10 台服务器执行命令”为例，HTTP 在一个短事务内创建任务和目标快照，提交后返回任务 ID。内嵌执行器从数据库领取该任务，为可用主机并发打开有界 SSH 会话，按目标保存状态、日志与回执，最后汇总部分成功或失败。浏览器关闭后的状态可从任务页重新读取。内嵌只决定进程部署，目标并发度和每主机容量分别配置。

| 实现界面 | 首个开发切片的交付和验收 |
|---|---|
| 宿主与执行器 | `internal/worker` 的执行器暴露 `Run(ctx context.Context) error`，由 `serve` 在进程根生命周期中运行。配置、时钟、存储和任务 handler 通过构造函数注入。handler 接受带截止时间的作业 context、不可变的任务输入及可记录进度的接口。验收时用测试宿主直接运行同一执行器，业务包不读取 HTTP 请求、监听端口或自行开启定时器。 |
| 任务交接 | API 写入任务、目标和幂等键，事务提交成功才返回。进程内唤醒信号可以缩短起跑延迟；即使丢掉该信号，后续数据库扫描仍可领取任务。持久化接口至少覆盖带任务类型范围的 `Claim`、`Renew`、`Complete` 与过期任务核查；所有运行中写入带任务 ID、owner 和 attempt。两侧使用同一数据库、日志存储布局与凭据访问规则。 |
| 启动与可用性 | 启动时验证 schema、配置、存储及 handler，完成 HTTP 端口绑定并取得相应的后台所有权后，启动一次领取循环和各调度器，随后报告就绪。初始化失败收回已创建的监听器、连接与租约。仅用于只读比对的迁移实例显式关闭后台领取、回收和所有定时副作用。 |
| 停机与故障可见性 | 宿主进入排空时先关闭就绪状态、停止新领取和新调度，同步结束 HTTP 写入的受理。在限定时长内给存量工作续租并等待处理；到期后中断可取消的操作，记录未确认的远端结果，最后关闭 SSH、Engine 和 DB。在健康状态中暴露最后一次成功扫描时间及最老待办时长；Worker 主循环不可恢复地退出时，宿主退出就绪并执行受控关闭，以免长期受理无人处理的任务。 |

**将来拆分的判据。** 在调整连接额度、查询索引和执行并发后，仍反复出现发布时排空耗时超过维护窗口、重任务挤压 HTTP 的 p95，或 API 与执行器确需独立资源和升级周期，再实施独立进程。先增加一个调用同一 `Run` 的 `veyops worker` 入口和显式关闭 serve 内嵌执行器的部署配置，交接调度所有权，验证共享日志和回执、单独重启与优雅排空。SQLite 继续保持一个有效执行器；PostgreSQL 多 Worker 扩容单独验收队列公平、租约接管、主机槽位与调度去重。首版交付物为内嵌运行、独立包和下述契约测试。

### 生命周期、并发额度和调度队列

1. **区分请求、作业和主机连接的生命周期。** API 的只读预览继承 `r.Context()`，取消即停止申请新目标、关闭 SSH 会话或 Docker 响应流。写请求验证后将业务意图、幂等记录和可领取工作在短事务提交，再返回现有协议要求的资源 ID。持久任务的根 context 由 Worker 创建，绑定进程关闭、用户取消、失租和作业总时限。关闭浏览器不应取消已入队的构建。每次拨号、握手、请求、流复制分别有期限和资源释放路径。
2. **一组独立的调度循环。** 任务领取、图推进、触发、轮询仓库、采样、外部作业漏跑、通知和清理分别有固定 goroutine 上限、时钟和积压指标。一次检测未结束时合并后续 tick，阻止重复扫描。大量 SSH 目标不能占用心跳或事件确认所需的连接配额。为采集、控制请求和长传输设置分开的可配置额度；默认值从 TS 基准复制，再按压测调节。
3. **限流与公平。** 单次批量使用固定数量的 worker 消费目标 ID，或使用可取消的 `semaphore.Weighted.Acquire`。全局连接预算由进程管理，跨进程每主机业务并发由数据库里的槽位/领取记录管理。若未来要求集群级总连接上限，再实施跨副本额度。单个占满的主机不阻塞其他主机的发放；多资源作业以稳定键顺序预约，任何一步失败都在短事务内释放并退避，避免持有上一个闸门排队等待下一个。检查失败、不可达、超时、取消分列并按选择顺序展示。
4. **按失败语义选择原语。** 需要共同结果的读取子任务可用 `errgroup.WithContext`，首个致命基础设施错误取消同组工作。批量命令中 SSH 连接失败或远端非零退出属于该目标的业务结果，写入该目标槽位后继续；统一由任务聚合器计算部分失败。只有显式停止策略、用户取消、所有权丢失等情况中止对应范围。单个 goroutine 独占一次 SSH session 或 SSE writer。共享缓存用锁保护或通过一个协调器维护；局部只读请求合并可用 `singleflight`，跨进程幂等另由数据库保证。
5. **停机顺序。** 就绪探针先切为排空，拒领新任务及调度时间槽；继续给正在退出的执行续租，停止已确认可中断的子操作并等待其返回。按部署配置给出排空截止，超时记录未确定的远端动作，移交后续核查。最后释放本进程持有的租约、关闭 SSE/SSH/Docker 流、数据库连接池。任何仍可能执行的远端副作用均需有可追溯的操作记录。[Go Context](https://go.dev/blog/context) · [errgroup](https://pkg.go.dev/golang.org/x/sync/errgroup) · [semaphore](https://pkg.go.dev/golang.org/x/sync/semaphore) · [singleflight](https://pkg.go.dev/golang.org/x/sync/singleflight)

### 任务状态、租约和外部副作用

| 时点 | 数据库及远端约束 | 崩溃、竞争、重试时的处理 |
|---|---|---|
| 接收 | 在业务作用域内为幂等键建唯一索引，并保存规范化请求摘要和原资源 ID。执行计划固定图版本、项目仓库、Git SHA、镜像 ID、凭据引用及获准的资源范围。 | 同键同请求返回原资源；同键异内容返回冲突。暂时没有持久任务的写接口逐一决定是否需要意图/回执，避免只在 HTTP 层去重。 |
| 认领与续租 | 将 owner、租约到期、attempt 写入一次条件更新。Go 端将每次认领的 attempt/fence 纳入心跳、运行状态、目标/步骤、回执与最终结果的条件。服务端或数据库主时钟决定到期，同一比较使用同一时间源。 | 心跳更新 0 行后立即停止发起新的远端动作，回收本地执行。旧 attempt 的迟到完成不得覆盖新状态。SQLite 保留单 Worker 所有权租约。PostgreSQL 首版同样只运行一个内嵌执行器，存储契约保留未来拆分所需的原子领取与回写保护。 |
| 执行与核对 | 事务中记录操作 ID、资源身份、期望的原状态、准备执行的阶段，提交后完成远端 I/O，另一短事务写回证据。Docker 替换按旧容器 ID、候选 ID、镜像 ID、卷/网络和已完成阶段核实；跨主机传输按操作 ID、目标位置、校验和及阶段核实。 | DB fencing 只能拒绝过期写库，不能阻止已发送的 SSH 命令。协议支持时用远端所有者令牌、阶段标记或受管容器身份核验。已发命令但连接断开，任意 Shell 默认转 `NEEDS_ATTENTION`；可凭远端证据恢复的专用流程才继续。禁止根据名称猜测同名容器、重跑未知脚本或清除他人锁。 |
| 完结、补偿 | 核验 owner + attempt、目标和阶段，将任务/目标/节点的最终元数据、审计、通知或后继任务的持久化意图在事务内写齐。用唯一事件键去重下游。 | 区分远端明确失败、取消已确认、结果未知及补偿失败。日志落盘失败要标示证据不完整；补偿保留原对象、失败原因与人工处理入口。新尝试引用此前回执。 |

同源发现、主机只读探测、缓存刷新等可安全重试。重试使用有界指数退避、抖动、截止时间和限次，在适当层合并，避免 HTTP、Worker、SDK 同时反复重试。权限撤销、配置变化和失效的预览需要重新检查。当前远程锁及回执的事实入口包括 `infrastructure/ssh/operation-lock.ts`、`modules/deployments/deployment-lock.ts`、`modules/container-recreations/recreations.service.ts` 和 `modules/app-transfers/transfers.service.ts`。显式持久化的 attempt/fence 是 Go 端拟加强的约束。

### 执行图、触发器与 AI 工具边界

- **图推进。** 把图编译/可达性/失败策略提取成纯函数，输入版本化图、选定开始入口、运行快照和已落库事件，输出待变化节点及顺序。推进器锁定一条运行记录，重新判断已选分支和已终结的有效入边，事务内写入就绪动作或幂等任务。识别同目录、父子目录、工作区根及共享部署目标冲突后等待。运行器消费任务并回写，完成事件再唤醒推进器。条件未选分支记 `SKIPPED`，不能让它永久阻塞汇合。进程重启从持久状态推进，审批/等待节点不挂常驻 goroutine。不同开始入口和结束节点的可达性以发布版编译出的所选 flow 为准。
- **取消、失败与保留产物。** 取消先记 `CANCEL_REQUESTED`，原子阻止再派发，对已发任务传播取消。并行分支各自落状态，按现有“允许失败后继续”、部署部分成功分支和未知结果保护规则收尾。所有相关节点终结后仅一次汇总本次 flow，核对其指定结束节点及产物策略；源码、镜像登记、快照、清理顺序与历史运行继续可解释。
- **Cron、轮询、Webhook、关联触发。** 使用五段表达式和已存时区，生成以绝对时刻表示的触发槽并持久化下一次应触发时间。逐条复现原有漏触发/追赶策略；对夏令时重复及缺失时刻、系统时钟回拨做 golden test。Webhook 先按协议对原始请求验签/校验 token，再处理 provider delivery ID、请求摘要和重复回执。轮询在事务外查 ref，回到事务复核规则版本和旧游标，再提交新 SHA 与触发事件。关联触发以规则 ID、上游运行和已允许的终态去重，继续检查图上的循环。当前规则用 `(trigger_id,event_key)` 唯一约束，已有稳定键值需留在升级数据中，避免切换当天重复触发。
- **TS Agent。** 一次工具调用携带用户身份、授权项目/目标、会话与 tool-call ID、截止时间及幂等键。Go 在提交点重新验证实时权限、预览版本和已有提案审批，以受约束的受理接口写入持久任务。TS Agent 把崩溃前悬而未决的写工具调用按同一键向 Go 查询回执。只读工具允许有限并行；涉及相同主机或资源的写入走同一服务器队列。凭据由运行连接的服务解析，仅向 Agent 返回已脱敏的有限结果。对话取消、用户取消作业、工具调用超时三种动作分别定义。对照 `modules/ai/ai.service.ts`、`ai-proposals.service.ts` 与 `ai-graph-actions.service.ts` 的现有审批和审计行为。

### 采集、流式日志和背压

| 流程 | 生产端 | 慢消费者与断线 |
|---|---|---|
| 主机探测、服务日志与容器清单 | 每种集合明确采样键，至少含主机、来源或筛选范围；在信息跨用户可见时纳入权限/凭据版本。一个采集持有者读取一份远端记录，按现有唯一键去重，条目和游标同一事务提交。内存通知仅用于唤醒。 | 先从已授权存储返回窗口，变化/周期性检查时复核权限。有界订阅信箱只合并“有更新”的提示。落后的浏览器按已有分页补历史；服务日志保留当前窗口/心跳协议。 |
| 任务日志与构建输出 | 每个日志流一个顺序写者。跨分块脱敏，按字节偏移写文件。磁盘、远端读取或持久化失败要让任务状态和日志证据反映失败。 | SSE 每条连接由一个写者设置写超时与心跳，慢连接及时断开。任务日志可按已有 `Last-Event-ID` 从持久字节位置续读，在 UTF-8 边界切块；完成前先读尽剩余日志。 |
| 大镜像、导出、备份与文件传输 | 按固定缓冲流式输入输出，限制同时打开的流和临时磁盘配额。把 Docker/SSH 读取、临时文件校验和、落盘、清理串成可取消的管道。 | 读取速度服从下游带宽；超时传播给上下游并关闭 response body、SSH/SFTP 会话和文件，记录可恢复阶段。切换副本时继续使用持久回执，临时文件按所有权与保留期清理。 |

### 双数据库、迁移账本与切流

| 面向 | SQLite 默认部署 | PostgreSQL 可选部署 |
|---|---|---|
| 连接和写入 | 沿用 WAL、外键开启、busy timeout 5 秒等初始基线。按连接设置外键和超时，启动时验证实际值。本地文件模式使用一个写连接或串行写队列，读池受控，长读按游标分页、尽快结束。内存测试须保证各连接看到同一库。 | 使用有界连接池，为 API、Worker 和迁移合计预留服务上限，观察池等待和锁等待再扩大；每个集成用例用独立 schema。 |
| 事务与锁 | 短的写事务，迁移在同一专用连接以 `BEGIN IMMEDIATE` 获取写锁。事务内仅用传入的 tx/conn 执行查询，防止单连接写池自锁。忙时有限退避或返回可重试错误；WAL 模式仍允许单一写者。 | 队列可在短事务中 `FOR UPDATE SKIP LOCKED` 选择候选并更新所有权。严格 FIFO 的主机槽仍按 server 锁和排队序号复核。先锁对象再计算配额，稳定顺序锁多个对象。仅重试可重做的数据库事务，不能在事务重试中调用远端。 |
| 数据兼容 | 检查整数毫秒时间、实际保存的布尔值、UUID 文本、JSON、空值、索引、触发器、外键及 SQLite 特有表重建。在线备份使用数据库快照能力并校验 manifest、文件哈希、任务日志恢复；运行中单独复制主数据库文件可能缺失 WAL 内事务。 | 保留已有 search_path 行为、版本化唯一约束、部分索引及 `BIGINT` 语义；对外 JSON 遵守现有 TS/浏览器整数精度，超范围处理显式约定。备份/恢复保留与源 PostgreSQL 兼容的 pg_dump/pg_restore，包括现有 manifest 对数据库类型和 schema 的校验。 |
| 历史迁移与回退 | 先固定切换基线，读取 `kysely_migration` 的精确迁移集合并比对 schema，然后在独立 Go 账本登记已验证基线。新空库走同一经验证的基线建库脚本。旧库存在未执行的历史迁移时，先由固定版本迁移器升至基线再接管。 | 同样最先确认当前 schema 与账本，备份测试使用单独 schema/数据库恢复。两种数据库都需跑“旧备份 → 原版本启动 → 扩表 → Go 主动写入 → 回退受支持版本”演练，不可把新账本划掉当成回滚。 |

当前 `core/database/database.service.ts` 在 SQLite 启动阶段锁迁移，在 PostgreSQL 按 `current_schema()` 放迁移表；`core/database/backup*.ts` 是已有备份格式、校验、恢复要求的契约。Go 切换采用扩表 → 可共读 → 回填/核对 → 指定唯一写入方 → 观察 → 删除旧结构。兼容窗口只允许一个迁移程序执行 DDL；SQLite 与 PostgreSQL 按第 8.1 节分别移交领取、回收与调度权。SQL 字段兼容不等于运行时兼容，回退前先处理尚未结束的远端动作。[SQLite WAL](https://www.sqlite.org/wal.html) · [PostgreSQL 行锁](https://www.postgresql.org/docs/current/sql-select.html#SQL-FOR-UPDATE-SHARE) · [Go 连接池](https://go.dev/doc/database/manage-connections)

### 并发验收、性能指标和回退门槛

| 测试族 | 可复现的测试输入 | 必须满足的结果 |
|---|---|---|
| 竞争认领与失租 | 双库分别建立两个独立数据库连接，模拟不同 owner 竞争同一行和旧 attempt 迟到写入。另在真实 serve 进程领取后、远端确认前、落终态前注入暂停或进程退出。 | 每个逻辑命令只受理一次。过期 attempt 的状态更新为 0 行。可能已产生副作用的命令进入核查或按证据恢复，无自动重复执行；子步骤没有孤立的 RUNNING。 |
| 批量与图 | 同主机多种任务竞争、不同主机高速/慢速混合，分叉汇合、未命中条件、同目录与独立目录、等待审批、多个入口、取消与最终产物登记。 | 验证主机上限、FIFO、跨主机无队头阻塞、预览错误集合及顺序、合法独立分支并发、冲突写互斥；两条入边同时完成只派发一次。恢复后工作区和镜像登记可追溯。 |
| 调度与权限 | 重放签名 webhook，重复触发相同时间槽，轮询时凭据轮换，关联上游重复完成，Agent 提交超时后再查同键，预览后目标被移除。 | 入站事件、下游运行、提案、审计可以关联；凭据和授权变化阻止原计划执行，失效缓存不会再向无权用户返回私有数据。 |
| 慢流与退出 | 快慢 SSE 读者并存、半个 UTF-8 字符/敏感词跨段、断线续读、长传输中断、盘满、连接被收回、内嵌 Worker 所在的 serve 收到 SIGTERM。 | 多人观看不重复扫描；快读者独立，慢读者能恢复。内存、goroutine、SSH 会话和数据库连接在重复运行后回到稳定范围，租约和文件回收符合时限。 |
| 真实服务与负载 | 可控 SSH 服务和真实 Docker Engine 验证重建、健康失败后恢复与跨主机传输。CI 双库加 `go test -race`，fake clock 控制时钟边界；首版用真实数据库的两个独立客户端验证抢占边界，启动真实 serve 测崩溃恢复。未来开放独立或多 Worker 部署时再增加多进程集成矩阵。 | 断言业务不变量及恢复证据。race detector 只能发现实际执行路径上的内存竞态，测试仍要覆盖数据库隔离、迟到回包和远端重复执行。[Go race detector](https://go.dev/doc/articles/race_detector) |

上线前以固定数据集分别记录 TS 基线和 Go 结果，分别运行 SQLite、PostgreSQL 两种单个内嵌 Worker 配置。若未来启用多 Worker，再单独对比横向扩容结果。建议覆盖 1/10/50 台主机、同一服务 1/20/100 个日志读者、混合短命令与长镜像任务，所有数字作为验收测试参数。测 API p50/p95/p99、可领取到开工的 p95、最老待办年龄、每小时主机采样次数、SQL 池等待/锁等待、租约续期失败、重复抑制、核查态、活跃 SSH/Docker 会话、内存峰值、goroutine 和日志续传量。采用有限枚举的指标标签，任务/服务器 ID 放追踪和审计。建议切流门槛为重复远端写入及失租后错误回写均为 0、既有测试契约全部通过、相同负载 p95 相比 TS 基线回退不超过 10%，资源曲线在稳态负载期间无持续增长；记录三次独立采样的离散度，对超阈值查明原因。已有参考用例包括 `tests/task-engine.test.ts`、`graph-source-triggers.test.ts`、`graph-upstream-fanout.test.ts`、`target-batch-preview.test.ts`、`service-logs.test.ts`、`service-configs-concurrency.test.ts` 和 `docker-recreation-requests.test.ts`。

## 7. Docker 引擎与 docker-manager 的 Go 代码复用

### 已核对的源码与版本

本次核查看的是 `Yui100901/docker-manager` 的 `main@0eab55e3dfd3c168d3c79c78f260f7af1c3c94d4`。该提交的 `go.mod` 声明 `module docker-manager` 和 Go 1.27.0，锁定 `github.com/moby/moby/client v0.5.1`、`github.com/moby/moby/api v1.55.0`、`github.com/distribution/reference v0.6.0`。这些版本适合作为首个移植分支的可复现起点。先在同一版本组合下运行回归，升级 SDK 单独提 PR。SDK 的模块版本、客户端支持的协议区间和远端 daemon 实际支持的协议区间要分别记录。[上游 go.mod](https://github.com/Yui100901/docker-manager/blob/0eab55e3dfd3c168d3c79c78f260f7af1c3c94d4/go.mod) · [Docker 官方 Go SDK](https://docs.docker.com/reference/api/engine/sdk/) · [Engine API 版本表](https://docs.docker.com/reference/api/engine/)

现有公共能力主要位于上游的 `internal`。本次把复用路线定为**先在 docker-manager 抽取可导入的共享库，再由 CLI 和维序共同消费**。抽取时连同依赖闭包、相应用例及 MIT 许可一并迁移，在同一 PR 记下源文件、上游提交和行为差异。第三方依赖按实际依赖图登记。[上游许可证](https://github.com/Yui100901/docker-manager/blob/0eab55e3dfd3c168d3c79c78f260f7af1c3c94d4/LICENSE) · [Go internal 包规则](https://go.dev/doc/go1.4#internalpackages)

### 7.1 共享 Go 库与两个产品入口

建议继续维护两个仓库、两个可单独安装的产品。在 docker-manager 仓库内发布公共子模块 `github.com/Yui100901/docker-manager/sdk`（拟定路径）。现有 `dm` 二进制继续由 docker-manager 发布。维序在自己的 Go 后端里按版本导入 SDK，管理端内嵌 Worker 用它执行任务。用户只装 `dm` 就能按本地 profile 连接 Docker 或 Registry，只装维序也可以通过页面管理多台服务器。两边都直接调用 Go 库。后续拆出的独立 Worker 会沿用同一个平台适配器。

```mermaid
flowchart TD
    U["终端用户"] --> C["dm CLI"]
    W["React 工作台"] --> A["维序 API"]
    A --> Q["任务与审计数据库"]
    Q --> E["内嵌 Worker"]
    A --> R["授权只读查询"]
    C --> S["docker-manager/sdk"]
    E --> S
    R --> S
    S --> D["Docker Engine"]
    S --> G["Registry"]
```

| 归属 | 负责的代码和状态 | 接口约束 |
|---|---|---|
| 公共 SDK | inspect 归一化、结构化差异、reverse、诊断 findings、镜像和归档流、资源身份与指纹、重建/恢复的单步操作 | 显式传入 context、端点 client、所需凭据提供器和读写流。返回结构化结果、错误类别、已知/未知的资源 ID、进度或阶段证据。SDK 不读终端、不退出进程、不打开平台数据库，终端输出、日志策略和凭据归调用方。 |
| 独立 CLI | Cobra 命令与快捷名、本地 profile/凭据来源、输出文件、文本/JSON/SARIF、确认参数、退出码及本地审计 | 沿用已有命令与脚本契约。用户在终端确认后执行；本机测试只提供 daemon 或 registry 及所需凭据，平台服务关闭时仍能完成相同操作。 |
| 维序 | 用户身份、服务器选择、主机指纹、项目凭据、资源保护、权限、预览审批、任务租约、逐主机日志与回执、结果归档 | UI 传平台资源 ID。API 校验授权并生成计划；耗时或有副作用的操作入队。Worker 复核端点、资源身份和计划版本后调用 SDK。浏览列表走受限只读查询。平台任务持续时间与网页请求相互独立。 |

先发布一个可消费的小切片。将 inspect → reverse/diff 用到的实现和样例一起移入 `sdk/`；SDK 自有私有实现放在 `sdk/internal/`。CLI 切到 SDK 并跑原黄金用例，随后在维序交付容器详情中的“导出配置”和“比较配置”。两端用同一份 inspect 比对结构化结果。CLI 可以按自己的选项渲染；平台始终按当前用户权限脱敏。首版就用两个不同端点并发读取同名容器验证隔离，替换上游进程全局 client 的依赖。

SDK 按子模块标签发布，例如 `sdk/v0.1.0`；CLI 二进制与维序分别发布、分别固定依赖。跨仓开发可使用本地 `go.work`。发布验收在干净目录以 `GOWORK=off` 构建，校验两个消费方均能从发布标签取得 SDK；涉及破坏性语义变化时先发布新版本和变更说明，保留上一版本的回归样例。SDK 内保留上游 MIT 许可和来源记录。[Go 子模块版本规则](https://go.dev/ref/mod#vcs-version)

### 7.2 CLI 能力如何落到平台

以下是目标能力与开发顺序。按主要用户动作映射页面，快捷命令共用同一能力。阶段 A 为只读垂直切片及资源盘点，B 为诊断和镜像流转，C 为对运行资源有影响的操作及离线迁移。[上游命令注册](https://github.com/Yui100901/docker-manager/blob/0eab55e3dfd3c168d3c79c78f260f7af1c3c94d4/internal/cli/root.go#L573) · [上游使用手册](https://github.com/Yui100901/docker-manager/blob/0eab55e3dfd3c168d3c79c78f260f7af1c3c94d4/docs/USER_GUIDE.md)

| CLI 能力 | 平台位置与可操作结果 | 阶段与验收重点 |
|---|---|---|
| `reverse`、`diff`、`image tree` | 容器详情导出 docker run/Compose 参考稿、比较两台主机的容器配置；镜像详情查看层历史、大小和本机引用 | A。多网络、同名资源、默认命令、环境变量脱敏和缺失字段都显示正确；导出和比较不改变容器。 |
| `health`、`network`、`logs`、`volumes` | 在服务器或容器详情查看健康、重启、端口/IPAM、日志关键字、卷与挂载引用 | A/B。复用采集和日志游标；一次请求能看到部分失败。卷大小需要临时辅助容器时，单独发起测量任务。 |
| `report all`、`registry`、`doctor` | 批量生成诊断报告，展示每台服务器的 findings、阈值结果、未检查原因，提供报告导出；标明 registry 连通性/认证是在哪个端点验证 | B。结构化结果可用于现有任务和告警；正常、部分失败、超过阈值分别测试。CLI 本机工具链、代理和配置文件检查留在 `dm doctor`，平台展示自己实际检查到的管理端/目标端信息。 |
| `image pull`、`save`、`load`（含顶级快捷名） | 镜像页选择 registry、平台架构和服务器，发起拉取、归档、加载、批量同步或重新推送 | B。覆盖 registry → 文件的无 daemon 路径与 registry → Engine 的导入路径，比较 digest、压缩、断点和逐目标回执。推送沿用现有接入点，平台审核目的仓库和凭据范围。 |
| `rerun`、`prune` | 容器页预览和确认重建；资源清理页展示候选及引用，按选择清理 | C。两端复用候选身份和健康复核。平台对受管工作区/镜像保留保护，执行前复查；遇到同名替换、共享卷、非原子删除或恢复失败，给出逐项证据和处置入口。 |
| `backup`、`restore` | 迁移任务选择来源和目标，预检端口、名称、网络和卷，查看包清单与恢复计划后再确认 | C。分别验证合并包、校验、加密、签名、分卷及旧格式。当前 dm 包保存卷元数据；平台将“创建卷”与“恢复卷内容”分列，内容需有实际数据备份并通过完整性验证。两种现有包先标明格式与支持范围，只有通过互操作测试的组合才开放导入。 |
| `config validate/profiles/show`、`completion`、`version`、`help` | CLI 保留本地配置、Shell 补全、帮助、版本和退出码。平台用已有的服务器、凭据和版本信息入口表达相应配置 | CLI 每次 SDK 升级继续跑命令名、flag、退出码、输出和独立安装回归。平台不读取操作者本机的配置文件。 |

签收以一个完整操作为单位。例如重建容器时，SDK 根据旧 ID 准备候选，记录旧名和运行状态，提供就绪核对与按身份回滚；CLI 按 `dm rerun --confirm` 的现有行为调用。平台先保存计划和旧 ID，用户确认才入队，Worker 每个外部动作前登记意图、动作后保存证据。模拟在“旧容器已改名、候选已创建、回执尚未写回”时终止管理进程，重启后用操作标记和 Engine 实际 ID 核对。成功时旧标签和卷符合预期，失败时原容器可恢复；身份无法确认时留给用户核查。双端共用底层步骤，各自验收 CLI 退出码和平台恢复记录。

### 7.3 共享库的源码抽取清单

下表中，上游路径相对 docker-manager，维序模块路径相对 `apps/api/src`。下列“移植”“拆出”均指将共用实现移入上游 SDK，平台专属能力则实现于维序。每一行的验收都应入口到结果贯通。相同 JSON 结构要同时检查副作用、错误分类和清理行为。

| 能力与维序入口 | docker-manager 中的来源 | Go 迁移动作和验收重点 |
|---|---|---|
| 镜像、容器与网络盘点；`infrastructure/docker/{images,containers,resources}.ts`，`modules/images` | `internal/docker/{image,container}.go` 中的带 context 方法及 API 测试 | 移植 list、inspect、tag、stop、start 等调用，改为构造时注入单一端点 client。保留维序 ID、平台、标签、容器引用及未知状态。相同短名称在两台 daemon 上应返回各自实例。 |
| 镜像导入、导出、拉取和推送；`modules/images`、`registries`、`docker-fleet` | `internal/docker/image.go` 的复制、身份编码和推送流解析，`internal/commands/pull` 的策略与测试 | 移植流式处理和流内错误检查，把本地文件参数改为 `io.Reader`/`io.Writer`。归档大小预算、Docker-save 元数据和 digest 校验沿用维序。Registry 的目录、manifest、认证挑战通过 Registry HTTP 接口处理；daemon 的 pull/push 通过 Engine SDK。凭据由平台按目标仓库提供。 |
| reverse、Compose 参考稿及配置差异；`modules/service-logs/container-config.ts` | `internal/runconfig/{parser,compose,sensitive}.go`、`internal/commands/reverse/result_compose.go`、`internal/commands/diagnostics/inspect_diff.go` | 优先移植纯解析和格式化函数及其测试，再抽出差异算法。对多容器网络与共享卷、端口、entrypoint 与默认命令组合做黄金样例比对；导出时运行维序脱敏，无法还原的字段返回原因，命令文本只供用户审阅。 |
| 诊断、多机日志、卷与挂载盘点；`infrastructure/docker/fleet-*.ts`、`modules/{service-logs,monitoring,docker-fleet}` | `internal/commands/diagnostics/{volume_service,network_service,logs_scan,health_service}.go` | 拆出盘点和归一化，挂载容量区分已知、未知和无法读取；单主机部分失败应保留其他资源的结果。维序共享采集、日志游标、限流与授权继续由应用层执行。上游卷测量会创建辅助容器，常规浏览只读盘点，任何额外测量走现有显式操作与归属清理流程。 |
| 重建容器与失败恢复（`modules/container-recreations`） | [CLI 实际调用的 safelyRerunContainer](https://github.com/Yui100901/docker-manager/blob/0eab55e3dfd3c168d3c79c78f260f7af1c3c94d4/internal/commands/reverse/rerun.go#L225)、`rerun_p1_test.go`、`internal/docker/container.go` | 抽取实际 rerun 的暂存旧容器、候选所有权、就绪核验与回滚步骤。底层另一个同名用途的便捷方法 `RecreateContainerContext` 会先删除旧容器，应排除在这一路径外。平台在这些步骤上增加跨进程阶段回执、卷/网络复核和异常后恢复；CLI 保留原有确认与输出。 |
| Dockerfile 构建、按历史来源重建和 Compose 发布；`infrastructure/docker/{prepare-build,build-context,build-image,compose-plan,compose-release}.ts`、`modules/image-rebuilds` | 上游镜像管理封装可复用，所查提交的生产源码没有对应的 Dockerfile `ImageBuild` 工作流 | 用 SDK 发送经 `.dockerignore` 筛选的本地/SFTP 流式 tar。迁移上下文指纹、固定 SHA、#53 参数来源核对与重放、日志流内错误、独立标签及 inspect 完成证据。Compose 保留已支持字段和健康依赖的发布顺序，失败时逆序恢复。构建结果核对不可变 ID，推送结果核对 Registry digest。 |
| 迁移、应用包、离线恢复；`infrastructure/docker/app-transfer/`、`modules/app-transfers` | `internal/commands/backup/{backup_resources,restore_preflight,restore_plan_compare,checksum}.go` 及资源指纹/失败测试 | 复用网络与卷比较、校验、恢复前检查算法。保留维序加密包格式、密钥归属、命名卷停写核对、重新检查源/目标身份、任务拥有者标记、逐资源收据、失败清理与手动映射。用当前版本生成的包在 Go 上恢复验证，再验证源数据及人工建立的同名资源保持原状。 |
| 闲置资源回收；`modules/docker-fleet/{fleet.service,protection,evidence}.ts` | `internal/commands/diagnostics/{prune_scope,prune_values,prune_nonatomic_test}.go` | 移植筛选与反例，维序自身查询产物、迁移、容器重建、人工保护及停止容器的引用。执行前再检查归属，只操作用户选中的精确身份。断线后先查询实际资源，再记录成功、失败或待核对；禁止后台整机 prune 代替逐项确认。 |

上游的 `cli`、`commandflags`、终端格式、进程级 `Configure`、本地配置文件、凭据 helper 和 JSONL 审计属于 CLI 运行环境；平台分别使用 HTTP DTO、数据库凭据、结构化日志和审计表。共用文件如引用这些包，先将其依赖收窄为参数、接口或流。同类型转换辅助 `internal/docker/compat.go` 会做 JSON 序列化往返，高频 list/inspect 优先使用显式字段映射并测量分配量。[上游 Docker 客户端实现](https://github.com/Yui100901/docker-manager/tree/0eab55e3dfd3c168d3c79c78f260f7af1c3c94d4/internal/docker) · [上游业务代码](https://github.com/Yui100901/docker-manager/tree/0eab55e3dfd3c168d3c79c78f260f7af1c3c94d4/internal/commands)

### 7.4 引擎边界、连接与并发

1. 在 Go 二进制的组合入口装配 Docker 客户端工厂和 SSH 提供方。容器、镜像、构建和迁移用例只依赖消费方定义的小接口。建议从 `Inventory.ListContainers(ctx,target,filter)`、`ImageStore.Save(ctx,target,refs,writer)`、`Builder.Build(ctx,target,request,progress)` 和 `ContainerRuntime.Inspect/Create/Rename/Start` 起步，签名均携带取消上下文。DTO 使用领域自有类型；原始 inspect 与 Registry 授权头停留在适配层。预览/执行、RBAC、数据库锁和动作审计归用例层。
2. 上游 `internal/docker/client.go` 的 `Configure` 会关闭进程共享的 client，支持 unix/npipe/tcp。维序应保留本机 Unix socket、rootless 独立 socket，以及已核验主机指纹的 SSH streamlocal 转发。给 Moby 提供显式的拨号函数。服务器、地址、端口、登录用户、指纹、凭据 ID 与轮换版本、远端 socket 均进入连接池键；轮换后，新请求进入新池，旧连接按限时策略退役。操作取消只关闭所属通道/流，释放会话预算。[固定版本 Moby WithDialContext](https://pkg.go.dev/github.com/moby/moby/client@v0.5.1#WithDialContext) · [Go SSH Client](https://pkg.go.dev/golang.org/x/crypto/ssh#Client.DialContext)
3. 首先按现有 `engine.ts` 协议范围 1.41–1.47 和 daemon 公布的最低版本测兼容性。Moby 自动协商后的版本、所用字段和方法均须由端点能力检查确认。集成原型必须测试两端边界、低于支持下限、daemon 最低版本高于已验收上限。若 SDK 某项能力无法覆盖既有端点，该能力继续由旧适配器承接，记录支持矩阵后再切换。Compose 多网络等有独立最低协议要求。
4. 复现当前 `session-limits.ts` 的每进程全局 24、每主机 4 作为首轮基准；跨机迁移一次性预留源端和目标端名额，排队时响应取消。下载、推送和打包按字节向前传递，读取方或任务停止时关闭整个流。只读请求可在尚未向调用者交付任何字节时按明确条件重试一次。create、push、rename、delete 发出后若丢失响应，以请求收据、预期资源标记及 inspect 结果恢复；无法区分时进入待核对状态。
5. 自定义 Shell 节点仍然可以执行用户命令。平台内置 Docker 操作统一经过上述 API；Registry 分发协议、SSH 文件访问、Docker Engine API 分别提供自己的适配器和错误模型。用 Go 依赖测试检查 Moby 只被共享 SDK 的引擎适配和维序确有需要的引擎扩展导入，禁止业务包重新引入 Docker CLI/Python 的调用路径。[维序现有引擎交付约束](./docker-engine-delivery.md)

### 7.5 Docker 分阶段验收

| 切换点 | 必跑用例和通过条件 |
|---|---|
| D0 公共库首次发布 | 在 docker-manager 提交 SDK 与 `dm reverse` 适配，验证原 CLI 命令、参数、输出、退出码及独立二进制；发布 SDK 标签。维序消费该标签，在不安装 `dm` 的环境中，经本地和 SSH Engine 生成同一例的脱敏配置。两仓分别在干净环境构建；保留标签、fixture 和验收结果的对应关系。 |
| D1 只读能力 | 用模拟 Engine HTTP 记录请求方法、路径、版本和次数；两主机同名资源、权限拒绝、认证轮换、半途断流、未知字段与脱敏逐一对照。允许 TS/Go 对相同请求做只读对照，公开 DTO 差异须逐项解释或修复。 |
| D2 单资源写入 | 在隔离 daemon 运行 create/tag/pull/push/重建；覆盖 HTTP 成功但流内失败、取消、网络中断后的未知结果、停机实例和健康检查失败。真实验收核对旧容器 ID/卷数据、旧标签、运行状态及资源归属。单次请求只由一种后端执行。 |
| D3 构建、发布和迁移 | 跑当前 `docker-engine-delivery`、`docker-engine-image-rebuild`、`docker-engine-app-transfer`、`docker-engine-fleet` 的等价套件。rootful/rootless、仅有 SFTP 和 socket 转发的 SSH 用户、双 daemon、可用/拒绝访问的 Registry 分组验证。加入上传半程中断、重建参数变更、Compose 多服务健康失败、加密历史包和卷内容核对。 |
| D4 移交所有者 | 对一次迁移或重建进行 worker 中断、重新领取和重复确认测试。只保留当前租约持有者的持久化更新，后到的执行者能从已有收据核对现场。对比并发连接峰值、队列等待、归档峰值内存以及日志丢弃数，并以相同主机样本的 TS 基线验收。 |

复用现有引擎工作流对真实 daemon 的覆盖，保留独立的模拟响应测试，分别报告通过和因环境缺失而跳过的用例；切换高风险写入能力前，真实 Engine 用例必须实际执行。[维序 Engine CI](../.github/workflows/docker-engine-smoke.yml) · [现有跨机迁移合同](./docker-app-transfers.md) · [现有多机维护合同](./docker-fleet.md)

## 8. 分批开发、切流与退出条件

每批按可以单独审查、部署、观察和回退的功能切片交付。表中“接管”指同时移交 API 入口、关联写表与后台副作用的执行权。数据库仍在原实例内，迁移期只有一个生产写入所有者负责同类命令。次序中的依赖优先于人员安排。

| 批次 | 实施与依赖 | 完成判据、切换与回退 |
|---|---|---|
| 0　冻结和取证 | 从迁移前标签建立验收分支；导出启用路由/任务/调度器清单，列出消费者、凭据和审计边界。为 SQLite、PostgreSQL 保存脱敏基线样例及 REST/SSE/备份回放。记录 API、Worker、DB、SSH 与 Engine 各自耗时。 | 两种数据库能从备份启动基线版本；按项目发布、命令、日志、凭据、Git、Docker、Agent 场景建立有实际断言的参考运行。关停新代码即可回到原有行为。 |
| 1　骨架和只读切片 | 接入单一 Go module、配置、chi、OpenAPI、双库查询、日志、健康、优雅退出和 CI。首条只读切片采用项目门户与搜索的投影查询，只对已认证请求做旁路对照。静态文件和原路由保持同源。 | 导航、资源排序、访问地址、空项目和权限过滤在 React 上一致。比对规范化 JSON、游标与查询数。以单一只读路由开关切换，失败可立即转 TS。 |
| 2　身份、凭据和资源目录 | 先完成 TS/Go 同密钥解密、密码/会话与撤销向量，切换认证和资源访问。再接服务器/分组、项目与环境变量、仓库目录与发现，验证平台自身备份与恢复。主机配置基线的采集和对比在第 4 批接入。 | 身份/凭据轮换、越权拒绝、已归档资源、#62 全过程在双数据库通过。转移一个写域前先停止该域旧入口和后台写。回退保留当前数据库，校验旧侧可读所有新数据。 |
| 3　可靠任务内核和多机命令 | 完成任务/目标状态、租约、回执、主机 FIFO 槽和日志游标；实现 SSH 连接、取消、超时、交互输入和审计；先接只读诊断，再将明确的一类手动批量命令完整路由给 Go。 | 同一命令立即入多目标队列，慢机不阻塞其他目标。拔网线、重启 serve、重复提交、SSE 断线均有可验证终态。隔离实例先验证一个 handler，生产移交遵循第 8.1 节的双库约束；切回前排空在途任务或核对不确定任务。 |
| 4　观测、告警与运维调度 | 依赖任务内核，迁移监控/容量/挂载、服务日志、探测、通知、维护窗口/归并、告警交接、外部作业和定时计划。先镜像已采集数据再移交采集与通知发送权。 | 同一服务器多订阅者共享采集；对故障、慢消费者、告警认领、维护截止和通知重放做演练。生产人工作业或通知不参与双执行对照。 |
| 5　Docker 与传输 | 上游 SDK 可从第 0 批同步开发。首个标签发布后平台可接入 inspect/reverse，按端点盘点通过验收后交付容器详情；随后交付第 7.2 节 A/B 阶段的盘点、诊断与镜像流转，再做 C 阶段的重建恢复、显式清理和迁移包，最后接跨机资源与 PostgreSQL 服务保护。逐组执行第 7 节真实 daemon 验收。 | 目标 Engine 版本和本地/SSH 模式都达标。旧容器、卷、网络、原标签、镜像 ID 和恢复记录可定位。中断恢复经真实资源核对后转移处理权。 |
| 6　项目发布、图与历史 | 先迁移草稿/模板/发布和图编译，后迁移 checkout/环境、构建与工作区登记，再迁移部署、运行状态/服务关联与三类触发器。参数引用、固定 commit、多仓/多开始和分支回归使用冻结样例。 | 影子编译比较节点、边、工作目录、目标、产物与计划摘要；手工开始的小范围项目先启用 Go Runner。之后按触发器槽切换生产者。版本错位、重复 Webhook、历史仅部署、重建及失败恢复全链通过。 |
| 7　Agent 分离与最终接管 | Agent RPC 和工具契约从第 1 批就定义；业务能力就绪后搬迁实际对话、审批、执行和回调。终止 TS 核心路由和定时器，保留 TS Agent。将管理备份、CLI 和安装包切换到新产品布局。 | 无 Agent 可启动运维、Agent 宕机可恢复、模型中断不重复执行工具；旧会话、草稿、日志/备份和已排队任务有迁移记录。双库切换演练、恢复演练和性能对比通过后单独打 Go 首版标签。 |

### 8.1 所有权切换手册

**SQLite 默认按实例交接。** 历史 TS 执行器先取得全库 `worker:sqlite-owner` 租约。Go 在备份还原的隔离副本上完成分域开发和回放，并使副本中的远程动作仅指向测试目标。生产交接时，冻结新任务、停止现有 TS API 中的后台循环及已部署的 split-worker，排空或核查在途任务并交还租约，随后让 Go serve 的内嵌 Worker 启动。交接前要么全部启用的任务/调度种类已有 Go handler，要么未移交种类已暂停受理且各项待办已妥善处置。

**PostgreSQL 首选同一套实例级切换手册。** 如果确需在同一生产库按任务种类渐进切流，先让 TS 和 Go 两端的领取、失租回收、图推进、触发、通知及周期扫描均遵守同一份所有权边界。基线 TS 的 `recoverExpired` 会扫描所有逾期运行任务并联动通知和图推进；单在新侧筛选领取类型仍会冲突。双边改造和故障演练通过后才按域开放写入。

1. 为每个能力登记 active backend、可影子读的路由、所属表/读模型、任务类型、触发源和最旧可回退版本。迁移期间在入口/调度端共用能力配置和 generation。集成测试从状态表断言任何时刻同一资源只有一个执行者。
2. 先部署只读程序，关闭新侧启动 seed、自动迁移、cron、轮询、清理和通知发送。旁路采样去除纯时间字段，比较剩余结构、权限结果、排序、返回数量和错误码。带副作用的样本只对隔离环境或已录制应答执行。
3. 切写前备份并验证恢复。冻结该域的新生产，等待旧执行完成，记录未完成任务及远端资源、队列水位、最后事件/cursor、持锁者和 schema 版本。必要时将状态标记“待核查”。完成数据库移交后开启新侧 claim；最后恢复流量和调度。
4. 回退时先停止新 claim 和触发，再逐个核对尚未确认的副作用，最后切换入口。可加字段优先，混合窗口保留两端读取能力；需要收缩字段或改幂等规则时先完成备份恢复演练、缩短写入停顿并明确不可在线降级的版本。恢复数据库前核对外部资源和切换后新增记录，避免把远端已执行的任务重新下发。
5. 观察通过后删除旧 handler 注册、双读开关和临时代理，并检查后台定时器数、重复消费和索引查询。每个 PR 都要标出用户入口、数据归属、取消方式、出错时实际回退动作和已运行的验收。

### 8.2 工程测试与性能验收

| 层级 | 固定场景 | 通过条件 |
|---|---|---|
| 契约和数据 | TS 生成脱敏请求/响应/数据库 fixture，Go 读取并回放；Go 写入后 TS 读取；SQLite 文件和受限 search_path 的 PostgreSQL 各跑一遍。 | 管理员、运维、只读三角色，unknown fields、历史 JSON 字段缺失、null 与空、毫秒时间、错误细节均符合契约。旧 schema/新 schema 的升级、备份、失败恢复必须实际运行。 |
| 外部协议 | 一台 SSH 真机或容器化 sshd、两个独立 Docker daemon、私有 registry、带子路径的 Gitea/GitLab 与 GitHub 契约夹具。 | 列表分页不漏、私有不可见、并发重复添加幂等；Docker 镜像/容器身份、SSH 指纹、pin 的 Git SHA 可复核；控制面日志无测试密钥。核心场景须能从设施缺失 skip 的常规 CI 与强制验收 job 结果中区分。 |
| 恢复与浏览器 | 分别对 serve 整进程、独立 TS Agent、连接和数据库注入中断，重启后在 React 重连。覆盖预览后参数/凭据漂移、图分支、历史工作区、重新部署、实际容器重建和恢复。 | 对每个目标产生唯一可解释的回执；不可确认的 SSH 命令有“待核查”入口，后续无静默重放。保留任务日志游标、草稿版本、服务链接和原资源证据。 |
| 性能和资源 | 对同一数据快照、主机数、DB 缓存状态和网络条件，分别测试 1/10/50 台及逐步增大的并发；对日志同时开 1/20/100 个读者；注入慢 SSH、限速/限流 registry 和慢浏览器。 | 分别公布吞吐、成功率、排队/执行 p50/p95/p99、峰值 RSS、协程/FD/连接数、SQLite busy 重试或 PG 锁等待。初始门槛见并发专章；测试时间窗、负载和归一化方法写入仓库。若优化集中在远端，报告控制面与远端耗时的各自变化。 |
| 发布 | 从同一 Git SHA 构建 Go 核心、TS Agent 和静态前端；验证同一 serve 内嵌 Worker 在默认 SQLite、外部 PostgreSQL 和禁用 AI 时的安装与运行。独立 Worker 发布矩阵留给拆分阶段。 | 安装/升级/恢复脚本报告实际组件版本，镜像包含需要的工具和证书；记录发布物校验值及数据库备份版本。连续两轮重启后运行、触发器、凭据与终端访问仍可用。 |

### 8.3 第一个开发周期

1. **同时开两项。** 维序先做 TS 契约、双库样本和性能基线 [#73](https://github.com/Yui100901/veyops/issues/73)。docker-manager 同时做可导入的 SDK、独立 CLI 和首个子模块标签 [docker-manager#1](https://github.com/Yui100901/docker-manager/issues/1)。这两项分别在各自仓库验收。
2. **打通一个真实页面。** 基线冻结后依次交付 Go 宿主与 CI [#74](https://github.com/Yui100901/veyops/issues/74)、双库和迁移账本 [#75](https://github.com/Yui100901/veyops/issues/75)、只读门户与搜索 [#76](https://github.com/Yui100901/veyops/issues/76)。从浏览器核对权限、链接、分页与回退，保留旧登录态；写入收藏在第 2 批移交。
3. **准备两条并行开发线。** 页面契约就绪后，平台推进身份、凭据与项目资源。任务内核 [#83](https://github.com/Yui100901/veyops/issues/83) 在 Go 宿主、双库、身份审计通过后可先开发，接远端的 [#84](https://github.com/Yui100901/veyops/issues/84) 还依赖主机和 SSH 身份 [#80](https://github.com/Yui100901/veyops/issues/80)。上游在首个 SDK 标签之后可并行开发盘点诊断 [docker-manager#2](https://github.com/Yui100901/docker-manager/issues/2)、镜像传输 [docker-manager#3](https://github.com/Yui100901/docker-manager/issues/3)、容器重建 [docker-manager#4](https://github.com/Yui100901/docker-manager/issues/4)。
4. **先验证恢复，再开放真实批量命令。** 用两个竞争者验证原子领取；在远端动作前后终止进程，比较实际资源和数据库回执。内核和主机配额通过后，以多机命令 [#85](https://github.com/Yui100901/veyops/issues/85) 验证慢目标、取消、异常汇总及日志续读。

迁移签收逐行核对第 5 节的模块。已移交的业务须有生产入口、双库结果、并发与恢复证据及回退路径。最终产品中保留 React、TS Agent、契约工具和明确标注的历史迁移工具。

<a id="migration-issue-register"></a>

## 9. 迁移工单与开发批次

截至 2026-12-10，维序建立 36 项，其中 35 项进入 Go 首版，另 1 项用于首版上线后评估独立 Worker。docker-manager 建立 6 项共享 SDK 工单，分别交付可独立使用的 CLI 能力和平台可消费的版本。**合计 42 项，首版签收 41 项。** 建立台账时 42 项均为 Open；之后以各工单的实时状态、关联 PR 和验收记录为准。[维序工单](https://github.com/Yui100901/veyops/issues?q=is%3Aissue+is%3Aopen) · [docker-manager 工单](https://github.com/Yui100901/docker-manager/issues?q=is%3Aissue+is%3Aopen)

### 9.1 批次交付与启动条件

| 批次 | 交付范围 | 进入下一阶段前核对的结果 |
|---|---|---|
| 0 · 基线 | 维序冻结当前入口、数据和性能。上游 SDK 可以同步开工。 | 从迁移前标签恢复 SQLite 与 PostgreSQL 脱敏数据，重放当前请求、任务和副作用；记录机器、数据量和基线命令。 |
| 1 · 骨架与首屏 | Go 宿主、CI、双库、项目门户与搜索。提前冻结可选 TS Agent 的协议。 | 纯 Go 构建打开 SQLite，两种数据库运行同一套契约；现有 React 登录态、可见性、地址和游标一致，读入口可切回。 |
| 2 · 身份与资源 | 身份、审计、凭据、系统备份、主机、项目服务、多仓目录。 | 旧会话、历史密文和备份可用；轮换后引用可查；项目多选加入幂等，图中每一行回填到正确的仓库。 |
| 3 · 任务与命令 | 内嵌 Worker、SSH/SFTP 和主机并发额度、多机命令、运维计划与配置分发。 | 一个 `serve` 完成领取、执行、排空和恢复；一台主机失败时其他主机继续，未知远端结果进入人工核查。 |
| 4 · 日常运维 | 调度和漏跑、基线与探测、监控与快照、共享日志、告警协作、通知。 | 多人看日志共用采集；整组与手选主机对比均可用；漏跑、维护窗口、告警认领与通知重试能在记录中核查。 |
| 5 · Docker 与数据保护 | 上游 6 项 SDK 交付，平台 6 项负责接入 Engine、Registry、诊断清理、重建、迁移和业务 PostgreSQL 保护。 | 独立 `dm` 和平台按发布标签运行；真实双 Engine、Registry、重建中断和跨机恢复得到逐目标回执；另做业务数据库隔离还原。 |
| 6 · 构建与项目发布 | 两种图模板、真实检出与工作区、构建、镜像重建、部署、图运行和触发器。 | 从浏览器分别走构建并部署、仅构建、历史产物仅部署；核对并行汇合、结束产物、固定 SHA、三类触发去重。 |
| 7 · 签收与切换 | 可选 TS Agent 实际分离、全模块回归和压测、安装升级/回退与合并评审。 | 双库及真实服务强制用例通过，交出对照数据和回退演练记录；再开 `migration/go-core → main` 评审。 |
| 首版后 · 按条件启动 | 依据尾延迟、积压、资源隔离或发布排空记录，评估独立 Worker [#108](https://github.com/Yui100901/veyops/issues/108)。 | 若测量支持拆分，沿用相同执行器，验证单独重启、竞争领取和切回内嵌；沿用内嵌即可满足负载时，记录结论并保留原部署方式。 |

批次决定集成与签收顺序。开发可在直接依赖满足时提前开始。平台功能 PR 的目标分支为 `migration/go-core`。SDK 功能 PR 进入 docker-manager，平台通过发布的 `sdk/v0.x.y` 标签消费；每次升级记录实际标签、提交和所覆盖的 Engine 版本。上游 CLI 可独立安装、连接和升级。

### 9.2 维序工单顺序

每项工单内列出工程入口、修改范围和可执行的验收条件。下表仅列直接依赖。平台工单使用本仓库编号，跨仓依赖带仓库名。

| 批次 | 工单 | 交付内容 | 直接前置 |
|---|---|---|---|
| 0 | [#73](https://github.com/Yui100901/veyops/issues/73) | 冻结 TS 运行契约、数据样本与性能基线 | 可直接开始 |
| 1 | [#74](https://github.com/Yui100901/veyops/issues/74) | 建立 Go 宿主、同源 HTTP 契约和双语言 CI | [#73](https://github.com/Yui100901/veyops/issues/73) |
| 1 | [#75](https://github.com/Yui100901/veyops/issues/75) | 建立纯 Go SQLite、PostgreSQL 和迁移账本 | [#73](https://github.com/Yui100901/veyops/issues/73)、[#74](https://github.com/Yui100901/veyops/issues/74) |
| 1 | [#76](https://github.com/Yui100901/veyops/issues/76) | 接通首个只读页面：项目门户、服务目录和资源搜索 | [#74](https://github.com/Yui100901/veyops/issues/74)、[#75](https://github.com/Yui100901/veyops/issues/75) |
| 2 | [#77](https://github.com/Yui100901/veyops/issues/77) | 接管身份、会话、角色和事务审计 | [#74](https://github.com/Yui100901/veyops/issues/74)、[#75](https://github.com/Yui100901/veyops/issues/75) |
| 2 | [#78](https://github.com/Yui100901/veyops/issues/78) | 迁移凭据加解密、轮换和跨模块引用反查 | [#75](https://github.com/Yui100901/veyops/issues/75)、[#77](https://github.com/Yui100901/veyops/issues/77) |
| 2 | [#79](https://github.com/Yui100901/veyops/issues/79) | 迁移系统设置和平台数据库备份、恢复 CLI | [#75](https://github.com/Yui100901/veyops/issues/75)、[#77](https://github.com/Yui100901/veyops/issues/77)、[#78](https://github.com/Yui100901/veyops/issues/78) |
| 2 | [#80](https://github.com/Yui100901/veyops/issues/80) | 迁移服务器、主机组、SSH 身份及自动执行授权 | [#77](https://github.com/Yui100901/veyops/issues/77)、[#78](https://github.com/Yui100901/veyops/issues/78) |
| 2 | [#81](https://github.com/Yui100901/veyops/issues/81) | 迁移可编辑项目资源，保留历史部署目标和 Compose 版本读取及执行引用 | [#76](https://github.com/Yui100901/veyops/issues/76)、[#77](https://github.com/Yui100901/veyops/issues/77)、[#78](https://github.com/Yui100901/veyops/issues/78)、[#80](https://github.com/Yui100901/veyops/issues/80) |
| 2 | [#82](https://github.com/Yui100901/veyops/issues/82) | 迁移 Git 仓库来源、摘要缓存、项目选仓和源码行回填 | [#78](https://github.com/Yui100901/veyops/issues/78)、[#81](https://github.com/Yui100901/veyops/issues/81) |
| 3 | [#83](https://github.com/Yui100901/veyops/issues/83) | 实现单进程内嵌 Worker、任务领取与失租恢复 | [#74](https://github.com/Yui100901/veyops/issues/74)、[#75](https://github.com/Yui100901/veyops/issues/75)、[#77](https://github.com/Yui100901/veyops/issues/77) |
| 3 | [#84](https://github.com/Yui100901/veyops/issues/84) | 实现 SSH、SFTP、本地脚本与跨任务主机并发槽 | [#80](https://github.com/Yui100901/veyops/issues/80)、[#83](https://github.com/Yui100901/veyops/issues/83) |
| 3 | [#85](https://github.com/Yui100901/veyops/issues/85) | 迁移命令中心、多机异常汇总和任务日志续读 | [#84](https://github.com/Yui100901/veyops/issues/84) |
| 3 | [#86](https://github.com/Yui100901/veyops/issues/86) | 迁移运维计划执行和配置文件分发与恢复 | [#85](https://github.com/Yui100901/veyops/issues/85)、[#81](https://github.com/Yui100901/veyops/issues/81) |
| 4 | [#87](https://github.com/Yui100901/veyops/issues/87) | 迁移运维调度、外部作业回执和漏跑识别 | [#83](https://github.com/Yui100901/veyops/issues/83)、[#85](https://github.com/Yui100901/veyops/issues/85) |
| 4 | [#88](https://github.com/Yui100901/veyops/issues/88) | 迁移服务器配置基线、组内对比与多视角地址诊断 | [#84](https://github.com/Yui100901/veyops/issues/84)、[#87](https://github.com/Yui100901/veyops/issues/87) |
| 4 | [#89](https://github.com/Yui100901/veyops/issues/89) | 迁移主机监控、CPU/内存/端口快照和挂载容量归因 | [#84](https://github.com/Yui100901/veyops/issues/84) |
| 4 | [#90](https://github.com/Yui100901/veyops/issues/90) | 迁移共享服务日志、运行时发现和下线前影响预览 | [#89](https://github.com/Yui100901/veyops/issues/89)、[#81](https://github.com/Yui100901/veyops/issues/81) |
| 4 | [#91](https://github.com/Yui100901/veyops/issues/91) | 迁移维护窗口、同机告警归并、认领交接和变更时间线 | [#90](https://github.com/Yui100901/veyops/issues/90)、[#88](https://github.com/Yui100901/veyops/issues/88) |
| 4 | [#92](https://github.com/Yui100901/veyops/issues/92) | 迁移站内通知、邮件投递与事务事件去重 | [#91](https://github.com/Yui100901/veyops/issues/91) |
| 5 | [#93](https://github.com/Yui100901/veyops/issues/93) | 接入共享 Docker SDK，交付按端点隔离的镜像和容器盘点 | [docker-manager#1](https://github.com/Yui100901/docker-manager/issues/1)、[docker-manager#2](https://github.com/Yui100901/docker-manager/issues/2)、[#80](https://github.com/Yui100901/veyops/issues/80)、[#83](https://github.com/Yui100901/veyops/issues/83) |
| 5 | [#94](https://github.com/Yui100901/veyops/issues/94) | 迁移 Registry 浏览和镜像拉取、导入导出与推送 | [docker-manager#3](https://github.com/Yui100901/docker-manager/issues/3)、[#93](https://github.com/Yui100901/veyops/issues/93) |
| 5 | [#95](https://github.com/Yui100901/veyops/issues/95) | 迁移多服务器 Docker 诊断、批量同步与受保护资源清理 | [docker-manager#2](https://github.com/Yui100901/docker-manager/issues/2)、[docker-manager#5](https://github.com/Yui100901/docker-manager/issues/5)、[#94](https://github.com/Yui100901/veyops/issues/94)、[#89](https://github.com/Yui100901/veyops/issues/89) |
| 5 | [#96](https://github.com/Yui100901/veyops/issues/96) | 迁移容器重建、候选切换和中断恢复 | [docker-manager#4](https://github.com/Yui100901/docker-manager/issues/4)、[#93](https://github.com/Yui100901/veyops/issues/93)、[#83](https://github.com/Yui100901/veyops/issues/83) |
| 5 | [#97](https://github.com/Yui100901/veyops/issues/97) | 迁移容器应用离线包、跨服务器映射与数据恢复 | [docker-manager#6](https://github.com/Yui100901/docker-manager/issues/6)、[#94](https://github.com/Yui100901/veyops/issues/94)、[#96](https://github.com/Yui100901/veyops/issues/96) |
| 5 | [#98](https://github.com/Yui100901/veyops/issues/98) | 迁移业务 PostgreSQL 异机备份、隔离恢复验证与保留调度 | [#80](https://github.com/Yui100901/veyops/issues/80)、[#83](https://github.com/Yui100901/veyops/issues/83)、[#87](https://github.com/Yui100901/veyops/issues/87) |
| 6 | [#99](https://github.com/Yui100901/veyops/issues/99) | 迁移执行图草稿、两个模板、入口选择与多目标预览 | [#81](https://github.com/Yui100901/veyops/issues/81)、[#82](https://github.com/Yui100901/veyops/issues/82)、[#83](https://github.com/Yui100901/veyops/issues/83) |
| 6 | [#100](https://github.com/Yui100901/veyops/issues/100) | 迁移多仓检出、真实构建工作区与产物引用生命周期 | [#82](https://github.com/Yui100901/veyops/issues/82)、[#83](https://github.com/Yui100901/veyops/issues/83)、[#94](https://github.com/Yui100901/veyops/issues/94) |
| 6 | [#101](https://github.com/Yui100901/veyops/issues/101) | 迁移历史镜像来源重建与构建参数重放（#53） | [#100](https://github.com/Yui100901/veyops/issues/100) |
| 6 | [#102](https://github.com/Yui100901/veyops/issues/102) | 迁移发布执行、源码审核、版本核验与共享流水线处理器 | [#99](https://github.com/Yui100901/veyops/issues/99)、[#100](https://github.com/Yui100901/veyops/issues/100)、[#93](https://github.com/Yui100901/veyops/issues/93) |
| 6 | [#103](https://github.com/Yui100901/veyops/issues/103) | 迁移执行图运行、分支汇合、取消与结束产物核对 | [#102](https://github.com/Yui100901/veyops/issues/102) |
| 6 | [#104](https://github.com/Yui100901/veyops/issues/104) | 迁移图触发器并核对旧 hooks/triggers 的历史数据 | [#103](https://github.com/Yui100901/veyops/issues/103)、[#87](https://github.com/Yui100901/veyops/issues/87) |
| 7 | [#105](https://github.com/Yui100901/veyops/issues/105) | 拆出可选 TypeScript Agent，并让 Go 接管权限、提案和工具回执 | [#74](https://github.com/Yui100901/veyops/issues/74)、[#77](https://github.com/Yui100901/veyops/issues/77)、[#78](https://github.com/Yui100901/veyops/issues/78)、[#85](https://github.com/Yui100901/veyops/issues/85)、[#103](https://github.com/Yui100901/veyops/issues/103) |
| 7 | [#106](https://github.com/Yui100901/veyops/issues/106) | 完成全模块双库兼容、故障注入和性能对照验收 | [#79](https://github.com/Yui100901/veyops/issues/79)、[#86](https://github.com/Yui100901/veyops/issues/86)、[#92](https://github.com/Yui100901/veyops/issues/92)、[#95](https://github.com/Yui100901/veyops/issues/95)、[#96](https://github.com/Yui100901/veyops/issues/96)、[#97](https://github.com/Yui100901/veyops/issues/97)、[#98](https://github.com/Yui100901/veyops/issues/98)、[#101](https://github.com/Yui100901/veyops/issues/101)、[#104](https://github.com/Yui100901/veyops/issues/104)、[#105](https://github.com/Yui100901/veyops/issues/105) |
| 7 | [#107](https://github.com/Yui100901/veyops/issues/107) | 演练分批切换与回退，交付安装包并评审迁移分支合并 | [#106](https://github.com/Yui100901/veyops/issues/106) |
| 后续 | [#108](https://github.com/Yui100901/veyops/issues/108) | 按实际负载评估并单独交付独立 Worker 运行模式 | [#107](https://github.com/Yui100901/veyops/issues/107) |

第六批执行图 Worker 将 `VEYOPS_GRAPH_GO_BINARY` 指向同版本的 `veyops` 后，由 Go 按已发布版本和选定入口计算可达节点、条件分支和入边汇合，推进至配对终点。节点运行与任务沿用阶段幂等键，结束时核对工作区、镜像与逐目标交付记录。迟到回执按已保存的任务编号匹配。

执行图触发器使用同一开关切换调度实现。每轮调度领取数据库租约，定时扫描、仓库轮询和上游完成扫描共用该租约。事件键和时隙检查点持久化；提交运行、节点和事件回执共用一个事务。切换时新实例可在原实例释放租约或租约过期后接手，旧实例恢复后须重新领取。Webhook 入口的原始请求校验独立配置 `VEYOPS_GRAPH_WEBHOOK_GO_BINARY`。

第六、七批的取消与拒绝操作可在 API 进程设置 `VEYOPS_DECISION_GO_BINARY`（同版本 `veyops` 的绝对路径）后启用。Go 与 API 共用 SQLite 文件或 PostgreSQL 库。Go 在同一事务锁定操作人和资源，登记父子运行取消请求或拒绝本人提案，并提交审计。重复请求可取回状态，过期提案写为 `EXPIRED`。执行图 Worker 继续推进已登记的取消，API 按当前会话权限返回提案详情。

第七批可以独立启用 `GO_CONTROL_MODULES=agent-policies`。Go 接管 `GET/PATCH /api/v1/ai/policies` 和 `DELETE /api/v1/ai/policies/projects/{project}`。登录用户可查看策略，管理员可保存策略或让项目恢复继承。策略修改与操作审计在同一事务提交。Agent 仍使用已保存的策略计算会话有效权限，工具执行与提案回执的迁移由 #105 继续跟踪。

启用 `GO_CONTROL_MODULES=agent-providers` 后，Go 提供模型供应商的列表、新增、修改、删除和连接测试。Go 保存加密凭据并访问配置的模型地址。连接测试调用可选的 Node 进程，使用固定的无工具请求，默认入口为 `apps/agent/dist/worker.js`，可用 `VEYOPS_AI_AGENT_ENTRY` 修改。停用 Agent 时仍可管理供应商，连接测试返回 HTTP 503。

设置 API 的 `VEYOPS_AGENT_GO_BINARY` 为同版 `veyops` 的绝对路径，可启用 Go 工具回执。一次聊天轮次使用已持久化的用户消息 ID，工具回调使用模型提供的调用 ID。Go 在同一会话内先登记请求摘要，再允许一次执行，完成后将脱敏结果写回原消息。同一标识携带不同参数会被拒绝。重复请求只读取回执，权限或会话范围改变时禁止重放。进程中断时，已落库的提案及其任务可从历史回执核对；尚无业务回执的调用保留待核对状态。网页在同一待发送请求重试时复用本轮标识。


### 9.3 docker-manager 工单顺序与平台接入点

上游工单按能力发布，右列列出直接消费该能力的维序工单。先固定第一个可外部导入的模块版本，再并行抽取后续能力。每次均回归原有 CLI 的输出、退出码和交互语义。

| 上游工单 | SDK 与 CLI 交付 | 直接前置 | 维序直接消费方 |
|---|---|---|---|
| [docker-manager#1](https://github.com/Yui100901/docker-manager/issues/1) | 发布可独立导入的 Docker SDK，接通 inspect、reverse 与 diff | 可直接开始 | [veyops#93](https://github.com/Yui100901/veyops/issues/93) |
| [docker-manager#2](https://github.com/Yui100901/docker-manager/issues/2) | 提供按端点隔离的 Engine 连接、资源盘点与结构化诊断报告 | [docker-manager#1](https://github.com/Yui100901/docker-manager/issues/1) | [veyops#93](https://github.com/Yui100901/veyops/issues/93)、[veyops#95](https://github.com/Yui100901/veyops/issues/95) |
| [docker-manager#3](https://github.com/Yui100901/docker-manager/issues/3) | 共享镜像拉取、归档、加载、重推与 image tree | [docker-manager#1](https://github.com/Yui100901/docker-manager/issues/1) | [veyops#94](https://github.com/Yui100901/veyops/issues/94) |
| [docker-manager#4](https://github.com/Yui100901/docker-manager/issues/4) | 抽取 dm rerun 的容器暂存、候选健康检查和按身份回滚步骤 | [docker-manager#1](https://github.com/Yui100901/docker-manager/issues/1) | [veyops#96](https://github.com/Yui100901/veyops/issues/96) |
| [docker-manager#5](https://github.com/Yui100901/docker-manager/issues/5) | 抽取 prune 预检、保护规则与精确删除 | [docker-manager#1](https://github.com/Yui100901/docker-manager/issues/1)、[docker-manager#2](https://github.com/Yui100901/docker-manager/issues/2) | [veyops#95](https://github.com/Yui100901/veyops/issues/95) |
| [docker-manager#6](https://github.com/Yui100901/docker-manager/issues/6) | 共享 backup/restore 离线包、签名分卷和恢复计划 | [docker-manager#1](https://github.com/Yui100901/docker-manager/issues/1)、[docker-manager#3](https://github.com/Yui100901/docker-manager/issues/3) | [veyops#97](https://github.com/Yui100901/veyops/issues/97) |

### 9.4 工单签收与合并

- 平台 PR 写明对应工单、变更入口、写入或调度所有者、已跑命令和回退步骤。迁移分支为非默认分支，功能 PR 合入后在工单回填证据并核实关闭状态。只完成接口或只合入设计文档时，实施工单继续保持开放。
- SDK 工单验收要同时给出独立 CLI 的回归和外部 Go 模块的消费记录。平台工单由真实接入、权限/脱敏、数据库回执及中断恢复来验收。上游能力发布后，平台端仍单独签收。
- 备份有三种不同恢复目标。[#79](https://github.com/Yui100901/veyops/issues/79) 恢复维序自己的数据库和数据目录；[#98](https://github.com/Yui100901/veyops/issues/98) 验证被管业务 PostgreSQL 的异机备份；[docker-manager#6](https://github.com/Yui100901/docker-manager/issues/6) 与 [#97](https://github.com/Yui100901/veyops/issues/97) 负责容器应用包及跨主机恢复。每类都有独立演练结果。

业务 PostgreSQL 保护可以分两步切换。Go 网关的 `service-protection-jobs` 模块接手手工备份、隔离恢复验证、到期清理入队和副本固定。Go 网关和 Nest Worker 同时配置 `GO_CONTROL_MODULES=service-protection-jobs,service-protection-scheduler`（追加到已启用模块），并启用 Worker 后，由 Go 按服务修订号推进备份与保留时间。混合部署保留 Nest Worker 作为 `SERVICE_PROTECTION` 的唯一消费者。切回时从两端移除相应模块，在途任务和副本沿用同一记录。

切换到 `veyops serve --standalone` 时，先排空旧 Worker 并停用旧调度器。内嵌 Go Worker 接管备份、恢复演练和保留清理，对所有目标同时申请执行名额，复核凭据版本和主机指纹后执行固定的远端 Python 脚本。归档经 SFTP 流式传输，按大小和 SHA-256 校验。任务中断且远端结果不明时，按[业务 PostgreSQL 备份说明](BACKUP.md)核查实物和登记信息。

在 Linux 非 root 环境将同一版本的 `initdb`、`pg_ctl`、`psql`、`pg_dump`、`pg_restore` 以及 Python 3 加入 PATH。设置 `VEYOPS_TEST_POSTGRES_URL` 指向测试用控制面数据库，运行 `go test -count=1 -v ./internal/control ./internal/pgarchive -run 'TestProtectionWorker|TestProtectionScheduleRestart|TestRemoteHelperParity'`。确认 `TestProtectionWorker` 在 SQLite 与 PostgreSQL 上均已运行。它通过本机回环 SSH/SFTP 端点和不同的测试主机标识，使用两个真实的临时 PostgreSQL 集群验证备份、隔离恢复、校验失败和到期清理。

- [#106](https://github.com/Yui100901/veyops/issues/106) 收齐首版各域的双库、远端和负载证据，[#107](https://github.com/Yui100901/veyops/issues/107) 负责可安装版本和所有权交接演练。两项均通过后再评审主线合并和 Go 首版标签。[#108](https://github.com/Yui100901/veyops/issues/108) 在首版后的测量记录充分时启动。

第一批的启动参数、数据库接管步骤、逐路回退和双库对照测试见[第一批 Go 核心迁移](go-core-wave1.md)。

第二批的原生入口、双库验收记录和备份恢复步骤见[第二批控制面迁移](go-core-wave2.md)。

第三批的任务所有权、执行和文件恢复边界、启用与回切步骤见[第三批内嵌 Worker 与运维任务迁移](go-core-wave3.md)。

<a id="post-wave3-order"></a>

### 9.5 第三批合入后的开发顺序（2026-12-10）

[PR #113](https://github.com/Yui100901/veyops/pull/113) 已合入迁移分支，合并提交为 [`7f6ae06`](https://github.com/Yui100901/veyops/commit/7f6ae061519ec9363ab720a6de854771230ce0f1)。最终代码通过两种数据库、OpenSSH 和 Chromium 的[迁移 CI](https://github.com/Yui100901/veyops/actions/runs/48477989452)。第 0、1 批 #73–#76 已关闭。第 2、3 批 #77–#86 已有可运行交付，仍有未覆盖的入口或验收场景。第 4 批从 #87 开始。

#115 已合入迁移分支，包含可编辑项目资源、SSH 与凭据检查、Git 元数据和平台备份收尾。本轮接通 Go 的凭据与主机引用反查、主机及分组详情、命令提交和失败重试、运维方案版本以及文件分发/恢复的提交入口。启用开关与 Nest 共用引擎的边界见[第三批交付与回切说明](go-core-wave3.md)。下表前 3 项保留原计划作为核对依据。第 4 批可复用上述入口，#99 接手画布编译与执行时归属复核，#100 接手真实工作区检出。

| 优先顺序 | 工单与实施内容 | 完成标志与可并行工作 |
| --- | --- | --- |
| 1 · 目标与身份 | #77、#78、#80 的相关余项支撑 #85。提取同一目标解析入口，统一手选、分组、常用目标与资源归属检查，冻结主机 ID、指纹和凭据修订。 | 两库各验证操作者越权、组成员变化、归档和轮换。凭据页全量反查、旧检查迟到回写等余项在 #78 单独跟踪。 |
| 2 · 命令与故障恢复 | #85 接管剩余预览、提交、模板及失败项重试入口。#83、#84 并行补 Worker 和 SSH 的剩余故障演练。 | #113 已验证命令发送后真实强杀；再分别在领取后、最终回执前真实终止进程。验证交互断线不重复投递、同机满载时其他主机能启动、重复取消后资源释放、慢日志订阅者隔离。已合入的执行器、SFTP 和日志接口继续复用。 |
| 3 · 运维方案与配置文件 | #81 先交付 #86 需要的变量、目标修订和归属；#86 接管方案版本编辑、预览、确认、重试和恢复申请。 | 修改方案后旧预览被拒；运行使用已提交版本。文件恢复前人工改动触发冲突；清理与传输重叠时保留在用备份。现有逐机执行、审计和恢复协议已有浏览器回归。 |
| 伴随 1–3 · 第二批收尾 | #79 补平台备份的磁盘耗尽、进程中断、原账户恢复与剩余配置兼容；#81 补当前项目资源编辑、命名链接和资源归档保护；已取消的独立 Compose/部署目标编辑维持只读和执行时引用；#82 补 Git 历史提交等元数据入口。 | #79 可独立做恢复演练。#82 已有双库选仓、幂等加入和源码行回填回归，项目仓库绑定稳定后即可收尾。#81 服务关联需在 #90 前交付，#81、#82 完整签收用于第 6 批执行图与检出。 |
| 4 · 调度与观测 | #87 已接入普通方案到期入队、外部作业回执和漏跑检测。#88 支持基线、盘点历史和多机地址诊断。#89 支持主机采样、趋势、现场快照、挂载容量预测及登记目录归因。#90 支持日志采集、查询与 SSE、下线影响预览，以及成功部署后的 Docker 和 systemd 实例发现。见[第四批接入说明](go-core-wave4.md)。 | 共享日志查询已覆盖 1、10 和 50 个读者。剩余联合验收包括重扫描期间的任务心跳与轻量采样、完整挂载盘点，以及真实主机上实例替换后的影响预览。 |
| 5 · 告警与通知 | #91 可启用维护窗口、故障认领、交接和恢复复核。#92 可启用五类通知的已读状态及 SMTP 投递。具体开关见[第四批接入说明](go-core-wave4.md)。 | 已覆盖双人并发认领、邮件临时拒绝、最终回执丢失和 Worker 失联。附近变更时间线区分服务与主机范围，审计证据只提供给管理员。事件生产及邮件配置仍由原处理器提供。 |
| 6 · Docker 与业务数据保护 | #93 已接入 Docker SDK。#95 支持逐机诊断、按选中项确认批量同步、导出及受保护清理。#98 支持业务 PostgreSQL 保护配置、作业和副本查询，以及异机备份、隔离恢复和到期清理的入队、调度与独立模式执行。见[Docker 只读盘点](go-docker-inventory.md)。 | 真实双 Engine 的部分失败与定向重试、删除回执丢失，以及三台独立主机上的 PostgreSQL 恢复演练仍需验收。 |
| 7 · 构建与发布 | #99 已接入图草稿、双模板、普通版本发布与恢复、多目标预览。含触发器的发布事务和运行时工作区解析仍由原服务承担。见[执行图草稿、模板与预览](go-graph-drafts.md)。 | #100 的检出与工作区依赖 #94。#100 完成后可做 #101，#99、#100、#93 就绪后做 #102，再接 #103 和 #104。真实构建、历史产物部署及触发去重留待验收。 |
| 8 · 首版切换 | #105 对接可选 TS Agent；#106 汇总全模块双库、故障及性能对照；#107 演练安装升级、排空和回退，再评审迁移分支合入 main。 | 默认部署继续使用内嵌 Worker。首版后仅在积压、尾延迟或排空测量支持拆分时启动 #108。 |

以上顺序按可交付的功能排列。工单可先交付下游需要的部分，其余验收保留在原工单；关闭时逐项回填通过的测试和合并提交。各项完整前置关系沿用 §9.2。

#### Engine 镜像下载任务（#94）

启用 `TASK_EXECUTOR=go` 与 `GO_CONTROL_MODULES=image-downloads` 后，现有镜像页创建的“导出 → 下载”任务由内嵌 Worker 认领。Worker 核对服务器、SSH 凭据版本、daemon ID 和镜像 ID，在选定平台按不可变 ID 调用 Engine SDK。归档通过 SSH socket 流式写入平台任务目录，核对配置摘要、镜像层和归档边界，压缩文件上限 1 GiB。发布前再次验证任务租约与来源身份，步骤及目标回执均记录 SHA-256、字节数、平台和镜像身份。已有任务下载地址与授权规则继续使用。导出到目标服务器、导入、迁移和远端镜像修改动作需要相应的执行器。

### 应用离线包预检（#97）

在 Go 网关的 `GO_CONTROL_MODULES` 加入 `application-packages`。管理员在容器应用迁移的「离线包」页选择 dm 单包，或同时选择首卷、后续分卷及 .parts.json。支持历史单容器清单和多容器清单，均要求完整校验和。信任策略复用 VEYOPS_APP_TRUSTED_KEY 和 VEYOPS_APP_REQUIRE_SIGNATURE。分卷、解密、签名、校验和和清单由 SDK 验证。离线预检在临时文件系统保留 64 MiB，按两个并发槽平分剩余空间。上传文件、分卷拼接、解密副本和展开内容共用本次预算。单包与展开内容各自上限为 4 GiB。目标映射供离线核对，实际目标端冲突仍需在线预检。dm v1 仅含卷元数据。已通过预检的 .veyapp 备份和跨机恢复计划由同一 Go 模块确认入队。确认会核对预检人、有效期和 SSH 连接快照；重复确认返回原任务。任务列表和逐资源回执也可通过 Go 查询。原 .veyapp 包继续使用恢复密钥导入，可独立识别包含实际卷备份的条目。
