# VeyOps API

前缀 `/api/v1`。成功：`{"data": ...}`；错误：`{"error":{"code":"HTTP_400","message":"..."}}`。SSE 使用标准事件格式。时间为 UTC 毫秒；ID 为 UUID。所有资源默认需要登录，同团队可读；写接口限定 ADMIN/OPERATOR，凭据管理仅 ADMIN。Cookie `veyops_session` 为 HttpOnly、SameSite=Strict，会话 12 小时；浏览器请求必须同源。生产无匿名 Swagger。

## 认证

| 方法 | 路径                            | 请求 / 说明                                                                                   |
| ---- | ------------------------------- | --------------------------------------------------------------------------------------------- |
| GET  | /health                         | 匿名服务健康状态                                                                              |
| GET  | /auth/status                    | 匿名 `{initialized:boolean}`                                                                  |
| POST | /auth/login                     | `{username,password}`，返回当前用户，设置 Cookie                                              |
| GET  | /auth/me                        | 当前用户 `{id,username,role,mustChangePassword,passwordChangeRecommended}`                    |
| POST | /auth/dismiss-password-reminder | 跳过当前账号的可选改密提醒，保留密码和会话                                                    |
| POST | /auth/change-password           | `{currentPassword,newPassword}`；新密码 12–256 位且不同于原密码。成功后撤销账号会话，重新登录 |
| POST | /auth/logout                    | 撤销当前会话                                                                                  |

角色为 ADMIN、OPERATOR、VIEWER。空库启动时创建 `root`，使用 `ADMIN_PASSWORD` 或控制台中的随机初始密码。`passwordChangeRecommended` 提示空库管理员修改初始密码，可跳过并继续访问业务接口。用管理员发放或重置的临时密码登录时，`mustChangePassword` 为 `true`，会话只可读取 `/auth/me`、改密或退出。登录入口按 IP 限速。

## 用户管理

下列接口要求已完成首次改密的管理员会话。用户信息包含 `id`、`username`、`role`、`status`、`mustChangePassword`、`createdAt` 和 `updatedAt`。

| 方法  | 路径                      | 请求 / 说明                                            |
| ----- | ------------------------- | ------------------------------------------------------ |
| GET   | /users                    | 列出包括停用状态在内的账号                             |
| POST  | /users                    | `{username,role,password}`，创建启用账号并要求首次改密 |
| PATCH | /users/:id                | `{role?,status?}`，更新角色或启停状态                  |
| POST  | /users/:id/reset-password | `{password}`，设置临时密码并要求下次登录改密           |

用户名区分大小写，长度为 2–64，首字符为英文字母或数字，其余字符还可使用点、下划线和短横线。创建后用户名固定。临时密码须为 12–256 个字符，仅通过请求提交。状态为 `ACTIVE` 或 `DISABLED`。

修改角色、启停状态或重置密码时，服务撤销该账号的会话并记录审计，响应和审计均不包含密码或密码哈希。管理员通过 `/auth/change-password` 修改自己的密码。停用账号保留已有操作及资源归属记录。

## 资源

`GET /search?q=<关键词>&kind=<可选资源类型>` 提供已登录工作台的全局资源搜索。响应为 `{items,hasMore}`，每项包含 `kind`、`id`、`name`、`identifier`，项目内资源另含 `projectId` 和 `projectName`。当 `hasMore` 为真时，可进一步限定类型或补充关键词。

支持的类型为 `SERVER`、`SERVER_GROUP`、`DOCKER_IMAGE`、`PROJECT`、`SERVICE`、`REPOSITORY`、`ENVIRONMENT_SET`、`ARTIFACT_DEFINITION`、`ARTIFACT_VERSION` 和 `OPERATION_PLAN`。

`DOCKER_IMAGE` 查询本地保存的服务器盘点和 Registry 浏览记录。服务器结果携带 `serverId`、完整 `imageId`，可按仓库名、标签、镜像 ID 或已盘点的摘要匹配。Registry 结果携带 `registryId`、`repository`，命中具体标签时还可包含 `tag` 和所在页的游标 `after`。

`GET /projects/:projectId/resource-references` 返回 `{servers, references}`。服务器按 ID 合并，列表保留直接选择、分组成员、旧部署目标及执行图等来源。每条引用包含 `resourceType`、`resourceId`、`sourceKind`、`sourceId`、`state`，并按来源附带服务、环境、图版本、节点、触发器、运行、任务或分组 ID。`CONFIGURED` 表示配置中使用，`DRAFT` 表示草稿引用，`RUNNABLE` 表示可运行版本或已启用规则，`PENDING` 表示尚未完成的运行或任务，`HISTORY` 表示冻结的历史来源。`RUN` 来源包含该次确认的计划和候选目标，逐目标结果以任务或部署记录为准。仅在某次运行选中的主机通过运行或任务来源追溯。两项目共享同一主机时，各自返回本项目的来源。

项目仓库、服务和环境移除后归档并退出新选择，历史数据继续使用原 ID。仍有可运行、已配置或待执行引用时返回 409，`error.references` 提供需先调整的来源。草稿保持可编辑，发布时重新校验归属和可用状态。

### 执行配置归属

执行预览按下列规则解析配置并返回生效来源，资源查询以已保存配置和执行快照为准。

| 字段                                     | 所属配置与顺序                                                                                                                     |
| ---------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------- |
| 执行服务器、并发、工作区根目录、日志保留 | 开始节点固定服务器或在启动时选择。每台服务器独立运行整条流，构建与部署命令共用单机任务上限。工作区使用生效的系统及项目设置，日志随运行记录保留。 |
| 代码与构建产物                           | 开始节点选择仓库、版本与输入产物，预览固定实际 SHA 和历史产物版本。结束节点选择要登记的产物定义。                                  |
| 环境文件和变量                           | 简化执行流继承项目公共变量，再按开始节点的条目顺序加载项目变量集合、仓库文件或单个变量。同名键以后加载的条目为准。                 |
| 部署命令与服务                           | 开始节点可关联项目服务。执行命令节点的脚本负责使用输入产物、启停服务与检查结果。                                                   |

| 方法                 | 路径                                                                   | 请求 / 说明                                                                                                                                 |
| -------------------- | ---------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------- |
| GET / POST           | /credentials                                                           | 列表 / `{name,type,secret,metadata?}`                                                                                                       |
| PATCH                | /credentials/:id                                                       | `{name?,secret?,status?:'ACTIVE'\|'DISABLED'}`                                                                                              |
| DELETE               | /credentials/:id                                                       | 引用检查后删除                                                                                                                              |
| GET / POST           | /servers                                                               | 列表 / 创建时提交 `{name,host,port?:22,username,credentialId,hostKeyAcceptanceToken,tags?,description?}`                                    |
| POST                 | /servers/host-key/probe                                                | 提交 `{host,port?,serverId?}`，握手读取公钥并返回算法、指纹、一次性接受令牌及有效期                                                         |
| POST                 | /servers/:id/host-key/accept                                           | 对已有服务器提交 `{hostKeyAcceptanceToken}`，确认探测到的新指纹                                                                             |
| GET / PATCH          | /servers/:id                                                           | 详情含 `active`、分组、项目引用、探测及执行历史，停用服务器仍可查看历史 / 完整服务器配置                                                    |
| DELETE               | /servers/:id                                                           | 软移除，不删除历史                                                                                                                          |
| POST                 | /servers/:id/test                                                      | 只读连接检查，返回 `{success,server,result:{exitCode,output}}`                                                                              |
| GET / POST           | /server-groups                                                         | 列表 / `{name,description?,serverIds:[]}`                                                                                                   |
| GET / PATCH / DELETE | /server-groups/:id                                                     | 详情含有序的启用成员 `serverIds` 和项目引用 `projects` / 更新分组和成员 / 删除分组                                                          |
| GET                  | /servers/:id/project-references、/server-groups/:id/project-references | 查询该全局目标被项目使用的来源                                                                                                              |
| GET / POST           | /projects                                                              | 列表支持 `?include=addresses`，追加按服务和服务内顺序排列的地址，含 `serviceId`、`serviceName`。创建可提交初始资源 |
| GET / PATCH / DELETE | /projects/:id                                                          | 详情 / 完整基本配置 / 软删除                                                                                                                |
| POST                 | /projects/:id/repositories                                             | `{name,cloneUrl,defaultBranch?,credentialId?}`                                                                                              |
| GET / POST           | /projects/:id/services                                                 | 读取项目的可用服务 / 创建服务及有序地址                                                                                                     |
| GET / PATCH / DELETE | /projects/:id/services/:serviceId                                      | 读取服务及地址 / 按共同修订保存 / 归档服务                                                                                                  |
| GET / POST           | /projects/:id/environment-sets                                         | 查询或创建可由开始节点引用的项目变量集合                                                                                                    |
| GET                  | /dashboard                                                             | 服务器、项目、服务和任务统计，最近部署、最近任务及失败任务                                                                                  |
| GET                  | /audit                                                                 | 最近200条非敏感操作审计                                                                                                                     |
| GET                  | /audit/records                                                         | 在全部审计记录中组合筛选，以游标分页返回列表字段                                                                                             |
| GET / PATCH          | /system                                                                | 查看版本、数据库和当前 API 进程的 Worker / 管理员更新执行默认值                                                                 |

所有登录角色可访问 `GET /audit/records`。可用 `action`、`resourceType`、`resourceId`、`actor` 组合筛选，支持不区分大小写的字面子串，每项最多 160 字符。`actor` 匹配用户名或用户 ID，`actorType=USER|SYSTEM` 区分用户与系统。`from` 与 `to` 为 Unix 毫秒时间戳，包含起点、排除终点。结果按发生时间及记录 ID 倒序排列。响应数据为 `{items,nextCursor}`，每项包含 `id,action,resourceType,resourceId,actorType,actorId,actorName,createdAt`。`limit` 默认 50，范围 1–200。查询下一页时保留筛选条件，并将 `nextCursor` 传入 `cursor`；`null` 表示已到末页。

凭据 `type` 包括 SSH_PASSWORD、SSH_KEY、GIT_TOKEN、GIT_PASSWORD、API_KEY、API_SECRET、DOCKER_REGISTRY、USERNAME_PASSWORD、CUSTOM_SECRET。SSH_PASSWORD 使用 `secret:{password}`；SSH_KEY 使用 `{privateKey,passphrase?}`；GIT_TOKEN 使用 `{token}`；API_KEY 使用 `{apiKey}`。GET 永不返回 secret、ciphertext、nonce、auth_tag。

仓库可通过 `PATCH /projects/:id/repositories/:resourceId` 更新，或通过同路径的 `DELETE` 归档。仓库凭据传 `null` 可解除关联。有效配置、可运行版本或在途任务仍引用资源时返回 409。只有已完成历史引用的资源可归档，历史继续使用原 ID 和快照。

`POST /projects` 接收 `{name,slug,description?,tags?,repositories?,services?,artifactDefinitions?,environmentSets?}`。初始资源与项目一并提交。产物定义可用 `serviceSlugs` 关联同批创建的服务。分支探测在提交成功后进行。

项目详情在 `services` 中返回服务及地址，并包含仓库、环境、`deploymentTargets` 和 `recentDeployments`。管理员可以通过 `DELETE /projects/:id` 软删除项目。项目、服务、产物的标识格式和脚本变量见 [标识符与环境变量](标识符与环境变量.md)。

### 首页服务门户

| 接口 | 用途 |
| --- | --- |
| `GET /service-portal` | 登录用户分页读取可见服务。支持 `page`、`pageSize`（最多 50）、`projectId`、`tag`、`q` 和 `favorites=true`。响应为 `{items,page,pageSize,total}`。每项含项目信息、收藏状态和按配置排序的地址，已启用探测的地址附带最近的 `probe` 摘要。 |
| `GET /service-portal/options` | 传入 `kind=projects` 或 `kind=tags`，可用 `q` 和 `page` 查找筛选项，每页最多 30 项。 |
| `PUT /service-portal/favorites/:serviceId`、`DELETE /service-portal/favorites/:serviceId` | 为当前登录用户收藏或取消收藏，支持重复操作。收藏使用服务 ID，与地址的 URL 和排序独立。 |

### 地址可用性探测

| 接口 | 用途 |
| --- | --- |
| `GET /service-addresses/:id/probe` | 查看已登记地址的当前配置及探测摘要。未配置时修订为 0，默认为关闭。 |
| `PATCH /service-addresses/:id/probe` | 管理员或运维员提交 `expectedRevision`、`enabled`、`serverId`（管理端传 null）、`intervalSeconds`（30–86400）、`failureThreshold`（1–20）和 `certificateWarningDays`（1–365）。并发修改时返回 409。 |
| `GET /service-addresses/:id/probe/history?page=1` | 分页查看最近 30 天的后台探测记录，历史保留采样当时的地址、修订和位置。 |

摘要包含 `status`（PENDING / UP / DOWN / UNKNOWN）、`category`、`httpStatus`、`latencyMs`、`checkedAt`、`lastSuccessAt`、`failureSince` 和 `certExpiresAt`。探测器读取登记地址的原始响应头，200–399 计为入口可用（含登录重定向），4xx、5xx 计为 HTTP 异常；不会跟随跳转。HTTP 地址的证书字段为 null。探测端无法连接、授权失效与入口自身的网络或 TLS 错误分别记录。

管理端和可选的 SSH 探测位置共享 Worker 额度。维护窗口按探测位置匹配；持续故障、恢复和证书临期事件写入站内通知。服务卡片、首页和历史接口只读已保存结果。

### 服务与访问地址

创建服务提交 `{name,slug,serviceType?,description?,addresses?}`。`serviceType` 默认为 `WEB`，也可选 `API`、`WORKER`、`SCHEDULED_JOB`、`STATIC_SITE`、`DOCKER_SERVICE` 或 `CUSTOM`。服务响应包含 `projectId`、`revision` 与有序的 `addresses:[{id,name,url}]`。创建后 `revision` 为 1。所有登录角色可读取，管理员和操作员可保存及归档。

更新时传入 `expectedRevision` 和需要修改的字段。省略 `addresses` 时保留地址，传空列表时清空，传非空列表时按所给顺序完整保存。已有行携带所属服务的地址 ID，新行省略 ID。每次可保存最多 100 条地址，链接使用不含凭据的绝对 HTTP(S) URL。服务、地址和审计在同一事务内更新，每次保存成功递增一次修订。

地址校验失败返回 400，`error.details.fieldErrors` 包含 `{path,code,message}`，例如第二条地址的 URL 路径为 `['addresses',1,'url']`。修订冲突返回 409 及 `error.details.currentRevision`，可重新读取服务后核对草稿。归档前检查仍生效的引用，冲突响应使用 `error.references`。

`GET /projects/:id/services/:serviceId/recent-deployments` 返回该服务最近五条逐目标部署记录。传入 `environmentId` 时先按环境过滤。服务和环境须为该项目的可用资源。

### 节点、设备上报与控制

独立 Go 服务提供[节点 API 和接入示例](node-api.md)。管理员通过 `/node-categories`、`/node-types`、`/node-capabilities` 定义分类、类型及能力。`/nodes`、`/node-groups` 管理实际对象与完整有序的成员关系。`/node-gateways` 登记 HTTPS 网关。上报和回执各用单独的设备令牌。

控制先 POST `/node-actions/preview`，再用预览编号和确认编号 POST `/node-actions/execute`。整组只提交组 ID，服务端核对完整名单、类型、共同动作、参数交集与授权。确认超时可用 `/node-actions/confirmation` 查询原任务。任务中心通过 `/tasks/{id}` 读取逐节点结果。

### 全局服务器与分组

原 `/server-groups` 接口只供服务器场景使用。设备及混合组请使用 `/node-groups`。命令、项目、镜像、维护和配置基线等入口不会从混合组抽取服务器子集。

服务器和分组列表供各项目选择同一全局资源 ID。服务器详情和分组详情中的 `projects`，以及独立的 `project-references` 接口，使用 `{id,name,slug,references}` 对应引用该目标的项目。每条引用可定位配置、图版本、运行、任务或用于选择该服务器的组。管理员管理服务器登记、连接配置、指纹、停用和分组。管理员和操作员可发起连接检查与配置对比。

### 环境变量集合

以下接口位于 `/projects/:projectId/environment-sets`。

| 方法及路径                           | 请求和结果                                                                                 |
| ------------------------------------ | ------------------------------------------------------------------------------------------ |
| `GET /`、`GET /:setId`               | 列出可用集合或读取包含变量项的详情。集合响应含 `id`、`name`、`description` 和 `revision`。 |
| `POST /`                             | 创建集合，提交 `{name,description?,variables?}`。                                          |
| `PATCH /:setId`                      | 提交 `{expectedRevision,name?,description?,variables?}`。省略变量数组时保留，空数组清空。  |
| `DELETE /:setId`                     | 提交 `{expectedRevision}`，归档集合。                                                      |
| `POST /:setId/variables/:key/reveal` | 管理员临时读取该敏感值，写入查看审计。                                                     |

每个变量提交 `key`、可选 `description` 和普通 `value`。敏感项使用 `isSecret:true`，同时提交一个新 `value`、管理员绑定的 `credentialId` 或 `keepSecret:true`。集合详情与导出默认掩码。写入校验失败返回 `error.details.fieldErrors`，修订冲突返回 `error.details.currentRevision`。归档集合从新计划选择中退出，已确认的运行及历史继续读取其快照。

### 受保护环境的审批交接

`GET /access/approvals` 按当前账号返回申请、可审待办和本人处理记录，管理员可审计全部记录。`handledByMe` 仅说明曾经处理，按钮分别读取 `canReview`、`canExecute`、`canWithdraw`。换人后历史可读范围仍须覆盖项目、环境、入口和服务器。查看关联运行使用 `GET /access/history/:id`，不会获得该入口其他运行的查看权。

管理员调用 `GET /access/protections` 可查看每项策略中无合格人选的 `blockedServerIds`。申请人调用 `POST /access/preview` 时会额外排除本人，若无独立审批人则返回 `approvalBlockedReason`，新申请返回 409。原待审申请临时显示 `BLOCKED` 和 `blockedReason`，允许申请人撤回。已有策略版本、部署基线或授权失效时显示 `STALE`，改派不会复活旧单。

### 项目内交付

项目交付页使用 `GET /projects/:id/delivery-context` 加载项目、服务、仓库和环境。已删除项目仍可查看历史，返回 `archived: true`。`archivedServices`、`archivedEnvironments` 和 `archivedRepositories` 供历史筛选核对归属。以下列表在数据库内先应用筛选，再返回最近的记录。

| 请求                                     | 项目内筛选与追溯                                                                                                                                                                                                                              |
| ---------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `GET /projects/:id/execution-graph/runs` | 读取执行流运行记录，通过运行详情获取关联任务和日志。                                                                                                                                                                                          |
| `GET /artifacts`、`GET /deployments`     | 支持 `projectId`、上述三个条件及 `taskId`、`recordId`。有执行图来源时返回 `graphRunId`、`graphVersion`、`graphFlowName` 和 `graphNodeName`。逐服务器发布还返回当次的 `serverName`、`serverHost`、`serverPort` 快照和实际使用的 `artifactId`。 |
| `GET /deployments/approvals`             | 管理员可查询历史受管交付的待审批记录。                                                                                                                                                                                                        |

产物和部署列表可附加 `repositoryId`。同时传入提交前缀 `commit` 时，两个条件匹配同一项产物来源。产物的 `sources` 列出实际绑定并供构建使用的源码工作区及额外文件来源，包含 `repositoryId`、`commitSha`、可用的 `ref`、提交说明 `subject`、相对路径 `path` 和 `workspace` 节点引用。空列表表示当前产物缺少可核实来源，旧记录可以省略该字段。触发事件另由 `sourceEvent` 返回。镜像档案可返回 `imageOrigin` 及归档内的 `composeTemplate` 路径与摘要。登记现有镜像时，`sourceImageReference` 记录登记来源，Git 来源列表为空。

### 历史服务环境 Compose 模板

- `GET /services/:serviceId/environments/:environmentId/compose-templates` 返回 `revision` 和最近 100 个 `versions` 的元数据。修订号 0 表示默认使用产物归档。
- `GET /services/:serviceId/environments/:environmentId/compose-templates/:id` 供管理员和操作员读取指定历史版本的内容，读取记入审计。新流程通过文件产物和执行命令使用 Compose 配置。

历史受管发布记录可返回 `composeRelease`，包括校验过的 `template`、实际使用的 `imageReference` 和 `imageId`。

### 首页汇总

`GET /dashboard` 返回 `servers`、`projects`、`services`、`totalTasks`、`activeTasks`、`recentDeployments`、`recentTasks` 和 `recentFailedTasks`。

- `services` 包含 `total`、`running` 和 `abnormal`。统计未删除项目，每个服务只计一次。按服务、环境和启用服务器分别取最新部署记录。任一记录显示部署失败、部分失败、超时、需要检查或健康失败、未知时，服务计为异常。没有异常且至少一个目标的部署成功并通过健康检查时，服务计为运行中。未部署和未验证的服务只计入总数。
- `recentDeployments` 最多六条逐服务器发布记录，含项目、服务、环境、服务器、对应任务、发布版本、执行和健康状态。按开始时间降序，未记录开始时间时使用交付任务的创建时间。已停用服务器的历史发布仍可查看。
- `recentTasks` 和 `recentFailedTasks` 分别最多六条。后者独立查询 `FAILED`、`PARTIAL_FAILED`、`TIMED_OUT` 和 `NEEDS_ATTENTION`，较旧的失败任务不会被新的成功任务挤出。

### 备份

以下接口仅管理员可用。返回的备份元数据含 `id`、`createdAt`、`databaseClient` 和 `fileCount`，其中 `fileCount` 包含数据库快照和托管文件。

| 方法 | 路径                  | 说明                                                        |
| ---- | --------------------- | ----------------------------------------------------------- |
| GET  | /backups              | 列出本实例备份目录中具有有效认证清单的备份                  |
| POST | /backups              | 创建在线备份，完成后返回元数据和状态码 201                  |
| POST | /backups/:id/verify   | 校验清单和文件 SHA-256，成功返回元数据                      |
| GET  | /backups/:id/download | 返回校验后的 `.tar.gz` 流，禁止缓存，解压目录可用于离线恢复 |

备份目录固定为 `DATA_DIR/backups`。在线备份先生成数据库快照，再复制托管文件。需要数据库和文件位于同一维护窗口时，使用停机备份。恢复步骤见 [数据备份与恢复](BACKUP.md)。

## 项目工作台地址

| 入口     | 页面地址                                                                                                                                                    |
| -------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 执行图   | `#/projects/:id/execution-graph`，也是项目默认入口。使用 `start`、`run`、`pane`、`version`、`node` 和 `flow` 定位。服务详情打开开始节点时带入 `serviceId`。 |
| 服务     | `#/projects/:id/services`。`serviceId` 定位服务及其产物关联。                                                                                               |
| 产物     | `#/projects/:id/artifacts`。`artifactDefinitionId` 定位产物定义，`artifactId` 定位版本。部署、回滚和待审批事项从执行图运行详情查看。                        |
| 仓库     | `#/projects/:id/repositories`。`repositoryId` 定位仓库。                                                                                                    |
| 变量集合 | `#/projects/:id/environment-sets`。`environmentSetId` 定位集合。                                                                                            |
| 项目配置 | `#/projects/:id/configuration`。同页维护基本信息、执行默认值、项目公共变量和 AI 策略。                                                                      |

`view` 和 `viewSearch` 保留返回的项目视图及筛选。平台服务器通过 `#/servers?serverId=:serverId` 或 `#/servers?groupId=:groupId` 打开详情。项目来的链接可附 `projectId` 和该项目的 `returnPath`。服务链接按照已发布开始节点配置的服务筛选执行流。

## 项目执行图

以下路径使用前缀 `/projects/:projectId/execution-graph`。登录用户可查询。管理员和操作员可保存、发布和运行简化执行图 `FLOW_V2`。

| 方法与相对路径                                                      | 请求与结果                                                                                                                                                                                                                          |
| ------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `GET /`                                                             | 查询项目图、草稿修订号和当前发布版本。                                                                                                                                                                                              |
| `GET /catalog`                                                      | 返回 `flowTemplates[]`，各项含 `id`、`name`、`steps` 和 `artifactTypes`。现存版本的模块与端口元数据也通过此接口读取。                                                                                                               |
| `POST /draft/templates/expand`                                      | 接收 `{templateId,artifactType?,artifactDefinitionId?,model?}`，返回 `{canvas,startId}`。产物类型可选 `FILE`、`DIRECTORY` 或 `DOCKER_IMAGE`，默认为 `DIRECTORY`。选填的定义须属于同一项目且类型相符。                               |
| `GET /draft/templates/catalog` | 查询[可配置内置模板](builtin-execution-templates.md)的用途、入口、参数、默认值、产物类型与互斥选项。 |
| `POST /draft/templates/preview` | 提交 `{templateId,expectedRevision,parameters}`，返回 `{canvas,startId,triggers?,previewKey}`。只读核对当前项目绑定，不执行命令。 |
| `POST /draft/templates/append` | 在预览请求中加上 `previewKey`，返回新的 `revision`、`startId` 和可选的暂停规则。需要管理员权限才能添加带触发器的模板。草稿修订、选择或资源变化时重新预览。 |
| `POST /validate`                                                    | 提交 `{definition}`。响应的 `issues` 用 `flowId`、`nodeId`、`fieldId` 和 `message` 定位发布问题。图结构检查通过后，汇总各流的绑定问题。已知问题分支可附 `branchId` 和 `edge:{from,to,when?}`。                                      |
| `PUT /draft`                                                        | 提交 `{expectedRevision,definition:{canvas:{model:"FLOW_V2",nodes,edges,endpoints,templates:[]}}}`。可保存未配齐的定义。                                                                                                            |
| `POST /publish`                                                     | 提交 `{expectedRevision}`，校验并固定已保存的图版本。                                                                                                                                                                               |
| `GET /versions`、`GET /versions/:version`                           | 查询发布历史和具体发布版本。                                                                                                                                                                                                        |
| `POST /versions/:version/retire`                                    | 管理员或操作员停用旧发布版。先发布替代版本，再停用绑定该旧版的启用触发器。返回 `{version,retiredAt}`。停用版保留定义和运行历史，在途计划继续保护其资源。                                                                            |
| `POST /versions/:version/restore`                                   | 提交 `{expectedRevision}`，将发布版本载入草稿。                                                                                                                                                                                     |
| `POST /flows/:flowId/preview`                                       | 提交 `{version,inputs:{parameters}}`。返回 `configurationHash`、`planSections`、参数和来源、`environmentSet`、`checkouts`、`deliveries`、图内审核及保护节点 `gates` 与节点端口证据。                                                |
| `POST /flows/:flowId/run-defaults`                                  | 提交 `{version,idempotencyKey}`。按最新发布版的默认值生成并确认计划，返回 `{outcome:"STARTED",runId,version}`。审批、回滚或源码审核要求显式确认时返回 `NEEDS_CONFIRMATION`。                                                        |
| `POST /publication-impact`                                          | 提交 `{expectedRevision}`，返回准备发布的版本，以及新增、修改、移除的执行流和相关触发规则。                                                                                                                                         |
| `POST /flows/:flowId/run`                                           | 提交同样的版本和输入，附 `expectedConfigurationHash` 和 `idempotencyKey`。可原样传回 `planSections` 为 `expectedPlanSections`。配置变更返回 409，`error.changes` 给出失效字段或计划段落，重新预览后方可确认。相同确认可取回原运行。 |
| `GET /runs`、`GET /runs/:runId`                                     | 查询运行、任务和结束节点的 `outputs`。节点详情含 `inputs`、`environment`、`output`、逐目标状态和可定位的 `issue`。                                                                                                                  |
| `DELETE /runs/:runId`                                              | 管理员或发起运行的操作员删除已结束的主运行记录，子运行和关联的节点、任务及逐目标日志一并清理。保留产物、发布和审计所需的来源引用。 |
| `GET /runs/:runId/nodes/:nodeId/logs?offset=0`                      | 从字节偏移读取该节点日志，返回来源、摘要、状态、时间和下一偏移。                                                                                                                                                                    |
| `POST /runs/:runId/cancel`                                          | 取消运行及尚未完成的节点和子流。                                                                                                                                                                                                    |
| `POST /runs/:runId/nodes/:nodeId/decision`                          | 管理员提交 `{decision:"APPROVE"\|"REJECT",expectedScopeHash?}`。源码审核与绑定发布的审批必须传回等待节点 `output.scopeHash`。响应保留实际范围、决定、操作者及时间。                                                                 |
| `POST /runs/:runId/nodes/:nodeId/targets/:serverId/inspect-release` | 管理员或原发起操作员核查已结束的失败或待核查目标。返回 `CURRENT`、`PREVIOUS`、`NO_ACTIVE_RELEASE` 或 `UNKNOWN`，附时间及可确认的发布和锁信息。仅执行远端读取并写审计；运行详情的逐目标 `inspection` 返回最近一次核查。              |

`PUT /draft` 可选传入 `applyPositionOnly: true`。草稿与当前发布版本仅有节点坐标差异时，在同一事务内同步当前发布版坐标和草稿修订，响应额外返回 `layoutUpdatedVersion`。涉及其他字段的变更时，仍需经 `POST /publish` 发布。提交与已存草稿相同且无需同步时，沿用草稿修订号。

内置模板 ID 为 `MINIMAL_CI_CD`、`COMPLETE_CI_CD`。两套模板各生成三个端点，`startId` 指向「构建并部署」入口。最小模板生成 9 个节点和 8 条线，完整模板生成 11 个节点和 10 条线。三个入口各有自己的结束节点。新项目以最小目录产物模板保存修订 `1`。预览响应的 `routing` 区分已纳入、待分支决定、本次跳过和流外连线。条件分支 `branch.cases` 使用 `{id,value,label?}`，连线按 `CASE:<id>` 或 `DEFAULT` 识别。

服务卡片通过 `GET /projects/:id/recent-service-graph-runs` 读取最近的相关图运行。可对单个服务请求 `GET /projects/:id/services/:serviceId/recent-graph-runs`。关联来自实际任务或仍在等待的已确认交付节点。

预览或确认时发现明确的运行条件问题，可通过 `error.planIssue` 获取 `code`、`message` 和已知的 `flowId`、`flowName`、`nodeId`、`nodeName`、`fieldId`、`fieldName`。绑定到开始参数时可附 `parameterId`，源码审核问题可附 `repositoryId` 与完整的 `commitSha`。`simplified.artifactInputs` 列出每项产物的 `artifactDefinitionId`、`kind`、`name`、`source`、`environmentVariable` 及已固定的 `artifactId`。既有别名配置可另含 `key`。

### 简化执行流 `FLOW_V2`

`canvas.endpoints` 中每条记录保存 `{startId,endId}`。开始节点集中选择资源，结束节点设置产物登记和工作区保留。动作按普通连线共享本次运行的工作区。部署、健康检查和重发使用 `SHELL` 命令节点。

| 位置                             | 字段                                                                                                                                                                       |
| -------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `START.start.sources[]`          | `{id,repositoryId,ref?}`。版本使用 `{kind:"BRANCH"\|"TAG"\|"COMMIT",value}`，留空使用仓库默认分支。预览固定实际 SHA。源码目录为克隆地址末段去掉 `.git`。                   |
| `START.start.execution`          | 固定目标使用 `{serverIds:[...]}`。已有 `{serverId}` 表示固定单台。省略配置时在启动时选择。                                                                                 |
| `START.start.release`            | 可选 `{serviceId}`，把运行关联到一个项目服务。                                                                                                                             |
| `START.start.artifacts[]`        | `{artifactDefinitionId,source?,artifactId?}`。同一开始节点内每个定义引用一次。固定历史版本时提供 `artifactId`。                                                            |
| `START.start.environmentEntries` | 按顺序加载。变量集合为 `{kind:"SET",environmentSetId}`，仓库文件为 `{kind:"FILE",sourceId,path}`，单项为 `{kind:"VARIABLE",key,value?,credentialId?}`。                    |
| 功能节点                         | 代码拉取使用 `checkout.fullClone`。构建使用 `build.repoPath`、`installCommand`、`buildCommand`、`dockerfilePath`。检查和命令使用 `shell.directory`、`command`、`timeout`。 |
| 条件节点                         | 用 `condition.parameterKey`、`branch.parameterKey` 或 `switch.parameterKey` 读取已声明的普通变量。                                                                         |
| `END.finish`                     | `{workspaceRetention?,artifacts?}`。登记项为 `{artifactDefinitionId,buildNodeId?,pushRegistryId?,pushRepository?}`，同一结束节点中每项定义只能登记一次。                   |

产物从以下来源获取，项目服务已限定的定义按服务关联校验。

| `source`        | 取值方式                                                                                           |
| --------------- | -------------------------------------------------------------------------------------------------- |
| `CURRENT`       | 默认值。文件和目录来自本次工作区内定义的相对路径，镜像来自本机本次运行生成的镜像。                 |
| `FIXED`         | 使用配置的 `artifactId`。该版本必须有效且属于所选定义。                                            |
| `UPSTREAM`      | 按定义匹配同项目中触发本次运行的上游成功运行所登记的版本。                                         |
| `RUN_PARAMETER` | 启动时通过 `inputs.parameters["artifact:<产物定义 UUID>"]` 选择版本。各定义分别提交对应的版本 ID。 |

命令从 `environmentVariable` 指定的环境变量读取本次可用的文件或目录路径，或经过核验的本地镜像引用。例如 `web-dist` 对应 `VEYOPS_ARTIFACT_WEB_DIST`。同一开始节点内的产物变量必须唯一，转换规则见 [标识符与环境变量](标识符与环境变量.md)。已保存的旧 `key` 仍可用于脚本及 `artifact:<KEY>` 参数。Compose 配置作为普通文件产物单独登记和选择。跨机使用文件、目录和镜像归档时，平台先尝试加密直传，再尝试通过平台中转，目标端使用前核对归档。配置 Registry 镜像副本时，可在目标端按核验过的固定 Digest 拉取。实际交付方式见节点日志。

结束节点按产物定义的相对路径登记文件和目录。目录取 `.` 时全量归档工作区，包括 Git 元数据、隐藏文件和环境配置。Docker 镜像登记可以指定本流的 Dockerfile 构建节点，也可以在脚本生成 `<产物标识>:<VEYOPS_IMAGE_TAG>`。可选的 `pushRegistryId` 是向 Registry 额外推送的配置，`pushRepository` 可指定仓库路径。镜像在原构建服务器登记并保留版本，推送结果另记录经核验的 Digest。工作区清理和登记版本保留分别管理。

工作区默认在 `~/.veyops/workspace/<项目标识>/<执行 ID>`。保留策略为 `ALWAYS_CLEAN`、`KEEP_ON_FAILURE`、`ALWAYS_KEEP`。新模板默认 `KEEP_ON_FAILURE`，成功或取消后清理。运行详情通过 `simplified.workspaceState` 返回 `PENDING_CLEANUP`、`CLEANED` 或 `RETAINED`。

在 `inputs.serverIds` 提交运行时选择的服务器。`POST /flows/:flowId/preview-targets` 返回逐服务器预览和批次 `configurationHash`。使用该摘要及 `idempotencyKey` 调用 `POST /flows/:flowId/run-targets` 后返回 `{runs:[{serverId,runId}]}`。固定多台时提交全部已固定的服务器，或省略以使用开始节点配置。每台服务器分别运行整条链。

需要逐台进度时，用相同请求体调用 `POST /flows/:flowId/preview-targets/stream`。响应类型为 `application/x-ndjson`，每一行是一个 JSON 对象。开始及每台核验结束时返回 `type: "progress"`、`completed`、`total`。逐台记录带 `serverId`，失败时附 `failure`。最终成功记录为 `{type:"result",data}`，其中 `data` 与普通批量预览相同。开始传输后若核验失败，以 `type: "error"` 结束。只有整体预览成功后才可提交。

每次批量准备最多同时核验 4 台，按已确定的服务器顺序返回结果。预览与确认分别固定本轮的源码和产物选择。确认时可将各目标预览的 `preview.configurationHash` 按服务器 ID 组成 `expectedTargetHashes`，连同批次摘要和幂等键提交。批次摘要决定能否运行，逐台摘要用于指出发生变化的服务器。

项目答疑和执行图草稿通过 `POST /ai/chat` 的会话工具 `advise_project` 和 `draft_execution_graph` 生成。项目草稿结果包含目标项目、画布、建议新增的产物定义及可选的服务。

`POST /projects/:id/execution-graph/ai-draft/apply` 接收 `{expectedRevision,canvas,proposedService?,proposedArtifacts?}`。在一个事务内创建资源、替换画布中引用的临时 ID 并追加执行链，返回 `{revision,startId}`。

### 历史执行图

已有发布定义及运行日志可供追溯。新发布使用 `FLOW_V2`。旧受管发布节点及开始、结束的旧发布字段会在发布检查中报错。可在草稿中清除旧配置，改用产物引用、登记与命令节点。

项目发布工作台通过 `GET /delivery-flows?projectIds=<当前页项目 ID，以逗号分隔>` 批量读取简化执行图的草稿、发布状态、关联服务、触发类型及最近运行。

### 整链执行策略

独立 Go 的 `FLOW_V2` 可在 `start.scheduling` 上附加 `timeoutSeconds`（1–604800）。从每台目标的 `execution_admitted_at` 计时。命令实际超时取步骤上限和整链剩余时间中的较小值。运行详情的 `executionLimit` 返回 `timeoutSeconds`、取得槽位后的 `expiresAt`，发生整链超时时另有 `timedOut` 和 `nodeIds`。远端结果待核实优先显示 `NEEDS_ATTENTION`。

可在 `CHECK.shell` 或普通 `BUILD.build` 中显式声明 `"retry": {"safeToRepeat":true,"count":2,"backoffSeconds":5,"exitCodes":[75]}`。上限为额外重试 1–3 次，首次等待 1–60 秒，逐次加倍。指定 1–8 个不重复的退出码，范围 1–124。仅对已确认的普通非零命令退出生效，不能与失败后继续、Dockerfile 构建或部署写入组合。每次保留独立步骤回执。退避期间仍持有任务租约，重启后未确认的任务进入人工核对。详情和授权团队历史均通过 `stepAttempts` 展示已重试节点的每次状态、时间、退出码和从 1 开始的序号。默认不启用整链超时和自动重试。

### 执行图触发器

路径前缀为 `/projects/:id/execution-graph`。管理员可在草稿的开始节点保存停用的规则。启用时可带可选的 `version` 来确认当前发布版。兼容发布更新启用规则关联的版本，规则 ID 和 Webhook 地址继续有效。

| 方法  | 路径                                 | 作用                                                                                         |
| ----- | ------------------------------------ | -------------------------------------------------------------------------------------------- |
| GET   | `/triggers`                          | 查看规则的启用状态、下次时间、轮询观察以及已解析的仓库和分支                                 |
| POST  | `/triggers`                          | 创建规则，停用草稿可提交 `draftRevision` 检查草稿冲突                                        |
| PATCH | `/triggers/:triggerId`               | 保存并启用、修改或暂停规则                                                                   |
| POST  | `/triggers/preflight`                | 按同样的规则字段预检，编辑时可提交 `triggerId`。返回发版号、可用状态、定位诊断和三次计划时间 |
| GET   | `/triggers/:triggerId/events`        | 查看事件、接受时的版本和规则修订、当前运行结果。重复的源码观察可追到同一运行                 |
| POST  | `/triggers/:triggerId/rotate-secret` | 轮换专用 Webhook 密钥，响应只返回一次新密钥                                                  |
| POST  | `/triggers/:triggerId/invoke`        | 已认证的 API 调用，提交 `{eventId,inputValue?,repositoryId?,ref?,commitSha?}`                |

- `CRON` 接受五段 `cron` 和可选 IANA `timeZone`。默认 `cronMode:"RUN"` 每次到期运行。使用 `cronMode:"POLL"` 检查指定或继承的仓库分支，可设置 `buildOnFirstObservation`。启用轮询与推送时，同一执行流、仓库、分支的同一次观察共用构建。回退到历史 SHA 仍可构成新变化。
- `UPSTREAM` 按 `upstreamFlowId` 关联同项目的执行流，`upstreamStatus` 默认为 `SUCCESS`。下游使用 `source:"UPSTREAM"` 时，按产物定义选取当次上游成功登记的版本。下游入口可固定多台服务器，每台各自收到同一触发事件和对应产物。触发事件的 `runs` 列出逐服务器运行。
- `WEBHOOK` 的 `webhookProtocol:"GITEA"` 核验原始 JSON 的 `X-Gitea-Signature`，使用 `X-Gitea-Event: push` 和 `X-Gitea-Delivery`。`"BEARER"` 使用 `Authorization: Bearer <token>` 提交 `{eventId,ref,commitSha}`。创建时响应给出接收路径和一次性密钥。当前分支变化只固定选中的检出节点，仓库及其凭据由维序配置决定。
- `/api/v1/graph-webhooks/:triggerId/test` 使用与接收端相同的认证和事件校验，记录验证结果。正式投递为 `/api/v1/graph-webhooks/:triggerId`。现有签名模式继续使用 `X-Veyops-Timestamp`、`X-Veyops-Delivery`、`X-Veyops-Signature`。

`parameterMappings` 按开始字段 ID 指定固定值、事件字段或上游输出。启动时选版本的具名产物以 `artifact:<产物定义 UUID>` 为字段 ID，可用固定映射提供该定义的版本 ID。既有配置使用原有的 `artifact:<KEY>`。事件字段按规则类型开放，包括 `repository`、`commit`、`ref`、`eventId`、`scheduledAt`、`upstreamRunId` 和 `upstreamStatus`。

自动执行有外部影响的节点时，入口类型须在 API 和执行器进程的 `VEYOPS_AUTO_DELIVERY_TRIGGERS` 中放行。通过 `PATCH /servers/:id/automatic-execution` 提交 `{enabled:true}` 为已验证 SSH 身份的目标授权。运行使用已确认的资源和私有工作目录。

### Gitea 分支及路径过滤

在已选定源码项的 `WEBHOOK` 规则上可选填 `pushFilter`。仅支持 `webhookProtocol: "GITEA"` 的分支推送，与 `tagPattern`、`ref` 和 `refPrefix` 互斥。例如

```json
{
  "pushFilter": {
    "branches": ["main", "release/*"],
    "excludeBranches": ["release/sandbox"],
    "paths": ["api/**", "shared/schema.json"],
    "excludePaths": ["api/docs/**"]
  }
}
```

每组 1 至 32 项，单项最多 255 字节。分支和路径均按原样区分大小写，仅支持示例中的末尾通配形式。分支排除须同时指定允许分支。省略分支组时只允许开始节点的分支。指定分支组时禁止绑定 `buildGrants`。路径逐项排除后取任意一条包含项，省略包含时选全部，空变更不命中路径组。没有过滤配置时沿用原规则。

正式投递按签名正文的 `before` 和 `after` 查已授权远端，核实实际分支头和执行机看到的 SHA。比较第一父链各次变更并取并集，合并提交按合入该分支的实际内容计算。重命名计算新旧两条路径。新分支按初始树，删除忽略。无需信任事件的文件清单、截断标记或提交总数。仅记录 `pushBase`、`changedPathCount` 和 `pathMatched`，不保存文件名。超出 128 次第一父变更、10000 条不同路径、20 万条树记录、64 层目录、无法证明的强推或缺少起点均拒绝并提示复核（422 `RANGE_UNVERIFIED`）。读取仓库失败返回 503。测试投递只核验来源及引用，不获取文件清单。各次推送范围独立，晚到事件仍由入口的最新或逐次策略处理。

### Gitea 正式投递回执

独立 Go 版在事件、运行和审计事务提交后返回。只有正式 Gitea 地址使用下表。验证地址仍返回 202 和 `TESTED` 或 `IGNORED`，SIGNED、BEARER 与已登录的 API 调用保留原有契约。请求体上限为 1 MiB。

| HTTP | code | 含义 |
| --- | --- | --- |
| 202 | `ACCEPTED` | 已持久入队。运行可能仍会失败 |
| 200 | `IGNORED`、`DUPLICATE` | 不匹配、删除、按策略忽略，或已有运行。本次没有新增运行 |
| 400 / 401 | `INVALID_DELIVERY`、`HTTP_401` | 事件数据无效，或未通过认证。未知规则与签名错误统一提示 |
| 403 | `NOT_AUTHORIZED` | 缺少自动执行授权 |
| 409 / 422 | `RULE_PAUSED`、`RULE_CHANGED`、`DELIVERY_CONFLICT`、`POLICY_REJECTED` | 核对规则、授权、引用或投递编号冲突 |
| 503 | `SOURCE_UNAVAILABLE`、`TARGET_UNAVAILABLE`、`QUEUE_UNAVAILABLE` | 核对来源仓库、执行机或入队服务，再根据重投字段操作 |

成功响应读取 `data`，失败响应读取 `error`。验签通过后可用 `code`、`message`、`deliveryId`（兼容字段 `eventId`）和 `replayed` 定位。已记录事件附 `id`、`status`，首个运行见 `runId`。重复受理沿用原运行状态，按 `code` 区分是否新建。按规则请求 `GET /triggers/:triggerId/events?deliveryId=...` 精确查投递号或事件号，包括最近 100 条之前的记录及多机运行。团队历史的 `q` 也能查已有运行。

错误中的 `retryable` 表示临时故障。`newDeliveryRequired:true` 时原编号已有持久决定或发生冲突，修复后须生成新投递编号。原编号重放会返回同一条拒绝记录，旧数据缺少具体分类时返回 `POLICY_REJECTED`。未确认入队时优先用原编号和原参数安全重试。认证失败不会回显请求信息。

## 项目发布和服务器

`GET /project-catalog` 接受 `q`、`tag`、`projectId`、`serviceId` 和 `abnormal=true`。传入 `page` 和 `pageSize` 可对筛选结果分页，响应中的 `projects` 为本页项目，`total` 为匹配项目数。异常按服务过滤。当前版本和最近一次发布尝试分别返回，例如当前健康与最近发布失败可以同时存在。健康检查失败、待核查和首次发布失败均计入异常。未检测、未发布、执行中或取消独立展示。

`GET /projects?include=addresses` 在每个活动项目中返回服务清单 `services` 和有序访问地址 `addresses`。地址通过 `serviceId` 归属服务，尚未配置地址的服务也包含在清单中。`GET /delivery-flows` 返回按项目分组的草稿及当前已发布执行流，带草稿存在、未发布修改和最近运行信息。项目卡片的快捷运行提交所显示的版本及幂等键。 项目详情可使用 `projectId` 获取单个项目的执行流。项目列表一次传入当前页的 `projectIds`，最多 50 个；空页无需请求执行流。

项目服务的 `addresses` 使用 `{name,url}`，更新已有地址时可传入 `id`。详情、项目卡片和门户均返回完整 `url`，历史服务器绑定仍按保存时的规则解析。

`POST /projects/:id/services/generate-addresses` 接收 `{serverIds,protocol,port}`。服务器可选 1–100 台，`protocol` 为 `http` 或 `https`，`port` 为访问端口，范围为 1–65535。使用已登记服务器的 IP，登记为主机名时先解析 IP。返回 `{addresses:[{serverId,name,url}]}`，由服务保存接口写入选用的地址。

`GET /servers/:id` 和 `GET /server-groups/:id` 的 `deployedServices` 按项目服务、实际服务器和发布范围提供当前版本及最近尝试。分组查询使用当前启用成员。只有失败尝试的服务可从原发布记录或门户异常入口查看。

## 系统运行设置

`GET /system` 返回系统执行默认值。`PATCH /system` 接受 `{defaultBuildLocation?,targetWorkspaceRoot?,defaultMaxParallelTargets?,maxConcurrentFlowsPerServer?,defaultOperationFailurePolicy?,defaultOperationTimeoutSeconds?}`。仅管理员可修改，省略字段保留原值。目标端工作目录默认 `~/.veyops/workspace`，可设为绝对路径或以 `~/` 开头的子目录。`maxConcurrentFlowsPerServer` 的范围为 1–10，默认 10。同一服务器上的执行流和运维命令共用该限额。`defaultMaxParallelTargets` 用于单批运维命令的目标并行数，范围为 1–100，默认 10。运维任务失败策略默认 `CONTINUE`，单目标超时默认 300 秒，可在 1–3600 秒内设置。

`GET /projects/:id/execution-settings` 返回 `{system,overrides,effective}`，分别为系统默认值、项目显式覆盖值和项目生效值。管理员可用 `PATCH` 修改同一路径，字段与系统设置一致。单项传 `null` 恢复继承，省略则保留原值。构建配置继承位置时，预览会解析项目当前的默认构建位置。目标端构建预览会返回 `targetWorkspaceRoot`，该值随运行快照保存。

任务日志随记录保留。管理员或发起任务的操作员可用 `DELETE /tasks/:id` 删除已结束的独立任务及其日志。节点任务随所属执行流运行记录删除。清理未完成时由 Worker 重试。

批量命令和运维方案只选一个项目，或只选该项目下的一个环境时，省略 `maxParallel` 会使用该项目的并发设置。混合选择、跨项目选择或直接选择服务器、分组时，省略并发数会使用系统设置。

## 运维中心与命令

网页入口为 `#/operations`。执行命令、执行任务、运维方案和定时运维分别使用 `#/operations/commands`、`#/operations/tasks`、`#/operations/plans`、`#/operations/schedules`。原有 `#/commands`、`#/plans`、`#/tasks/schedules` 书签仍可打开对应分区。

`POST /commands/preview` 返回 `{count,targets,targetHash}`。目标可通过 `serverIds`、`groupIds`、`tags`、`projectIds`、`environmentIds` 和 `deploymentTargetIds` 选择。项目和环境通过已配置的服务环境部署目标关联服务器。同一标签选择内要求匹配所有标签，各选择的结果合并去重。

也可以单独传 `{savedTargetId}`。常用目标先选中满足全部标签的服务器，加上手动包含的服务器，再移除手动排除的服务器。同一主机计一次。至少要有一个标签或手动包含项。预览返回 `savedTarget`，含 `id`、`name`、`confirmedAt`、`added` 和 `removed`。差异项有 `id`、`name`、`host`。首次确认前 `confirmedAt` 为空。已无匹配成员时可以查看差异，提交执行需要 1 至 100 台有效目标。

| 方法与路径 | 行为 |
| --- | --- |
| `GET /saved-targets` | 管理员和运维员读取共享的常用目标。 |
| `POST /saved-targets` | 提交 `name`、`tags`、`includeServerIds`、`excludeServerIds` 保存规则。 |
| `PATCH /saved-targets/:id` | 创建者或管理员更新规则，并提交当前 `expectedRevision`。 |
| `DELETE /saved-targets/:id` | 创建者或管理员删除规则。已提交任务保留原始目标快照。 |

从已有任务的异常主机发起新命令时，向 `POST /commands/preview` 传入 `sourceTaskId` 和明确选中的 `serverIds`。确认时将同一来源、主机和返回的 `targetHash`（作为 `expectedTargetHash`）传给 `POST /commands/execute`。网页每次预览成功后生成一个 `confirmationId`，提交超时后使用同一编号和参数重试可取回已创建的任务。复用编号时更改命令或目标会返回 HTTP 409。API 调用方可提供 16 至 100 位的确认编号，由英文字母、数字、下划线或短横线组成。

`POST /commands/execute` 示例：

```json
{
  "name": "系统巡检",
  "command": "uname -srm; uptime",
  "serverIds": ["<server UUID>"],
  "confirmed": true
}
```

提交常用目标、分组、标签、项目、环境或部署目标时，将预览返回的 `targetHash` 作为 `expectedTargetHash` 一并提交。目标或 SSH 配置发生变化时重新预览。执行返回排队的 Task，超时单位为秒。`GET /commands/executions` 返回命令历史。

批量命令和普通运维方案默认按 `PARALLEL` 独立执行各台服务器。此时任务的目标失败策略固定为 `CONTINUE`，即使请求传入 `STOP` 或并发上限为 1。要在首台失败后停止派发后续目标，提交 `strategy: "SEQUENTIAL"` 和 `failurePolicy: "STOP"`。顺序执行时省略失败策略会采用生效的运维默认值。方案内各步骤仍使用各自的失败策略。

`POST /commands/:taskId/input` 可向运行中的 SSH 会话发送多行输入。每行上限为 4095 字节，`targetIds` 使用任务内目标 ID。

## 任务与日志

| 方法 | 路径                                       | 说明                                                                                     |
| ---- | ------------------------------------------ | ---------------------------------------------------------------------------------------- |
| GET  | /tasks                                     | 最近100条任务                                                                            |
| GET  | /tasks/:id                                 | `{id,type,name,status,createdBy,createdAt,startedAt,finishedAt,errorSummary,result,...}` |
| GET  | /tasks/:id/targets                         | 每目标名称、Host、状态、退出码、错误摘要及 `canRetry`                                    |
| GET  | /tasks/:id/command-reuse                   | 管理员或原执行者可读取临时命令及上次确认的目标选择，用于重新预览和确认                   |
| GET  | /tasks/:id/steps                           | 每目标步骤记录                                                                           |
| GET  | /tasks/:id/logs?offset=0                   | `{content,nextOffset}`；偏移单位字节，单次最多256 KiB                                    |
| GET  | /tasks/:id/targets/:targetId/logs?offset=0 | 交互命令的单目标输出。`targetId` 为任务内目标 ID，响应仍为 `{content,nextOffset}`。      |
| GET  | /tasks/:id/logs/stream?offset=0            | SSE，事件 `{content,nextOffset,status}`，id为偏移；支持Last-Event-ID                     |
| POST | /tasks/:id/cancel                          | PENDING直接取消；RUNNING请求取消；终态拒绝                                               |

终态为 SUCCESS、FAILED、PARTIAL_FAILED、CANCELLED、TIMED_OUT、NEEDS_ATTENTION。Worker 租约过期进入 NEEDS_ATTENTION，不隐式重试。

任务中心使用 `GET /tasks/center`，按创建时间倒序返回 `{items,nextBefore}`。可传 `status=ALL|ACTIVE|SUCCESS|FAILED`、名称搜索 `q`、每页 `limit` 和上一页的 `nextBefore` 作为 `before`。执行流运行在列表中以 `type: "EXECUTION_FLOW"` 返回一条记录，包含 `projectId`、`flowRunId` 和运行状态。执行流详情沿用项目运行和节点日志接口。

`POST /tasks/:id/targets/:targetId/retry` 接收 `{confirmed:true}`。管理员或提交任务的运维人员可重试明确返回失败退出码的目标，以及执行前已跳过的目标。重试使用原任务的命令或方案版本，生成独立任务并返回 `retryOf`。同一来源目标的重复请求返回同一次重试，下一次重试可从该重试任务发起。

## 定时运维

| 方法          | 路径                                                             | 用途                                                                     |
| ------------- | ---------------------------------------------------------------- | ------------------------------------------------------------------------ |
| GET           | `/operation-schedules`                                           | 列出计划和最近一次执行，管理员可查看所有计划                             |
| GET           | `/operation-schedules/time-zone`                                 | 获取系统默认 IANA 时区                                                   |
| POST          | `/operation-schedules/preview`                                   | 预览版本、参数、目标、命令步骤和之后的触发时间，返回 `configurationHash` |
| POST / PATCH  | `/operation-schedules` 或 `/operation-schedules/:id`             | 创建或编辑，携带预览参数、`enabled` 和 `expectedConfigurationHash`       |
| POST          | `/operation-schedules/:id/enable`                                | 重新预览后携带 `expectedConfigurationHash` 启用                          |
| POST / DELETE | `/operation-schedules/:id/disable` 或 `/operation-schedules/:id` | 停止后续触发或删除计划，已有任务和历史可查                               |
| GET           | `/operation-schedules/:id/runs`                                  | 执行历史及关联任务，可查看跳过、待确认和暂停原因                         |
| POST          | `/operation-schedules/:id/runs/:runId/approve`                   | 提交 `{confirmed:true}` 后复核权限、版本和目标，再入队                   |

预览参数包含 `name`、`kind`（`OPERATION_PLAN`）、`sourceId`、`sourceVersion`、`timing`、`target`。`timing` 使用 `ONCE` 与 `runAt`（Unix 毫秒）、`INTERVAL` 与 `intervalSeconds`，或 `CRON` 与五字段 `cron`。可选 `timeZone` 使用 IANA 名称。`target` 至少选一台 `serverIds` 或一个 `groupIds`，也可单独使用 `target.savedTargetId`。可配置 `parameters`、`strategy`、`maxParallel`、`failurePolicy`、`timeoutSeconds` 和 `requireConfirmation`。逐次确认默认开启。已有计划通过 `POST /operation-schedules/:id/preview` 取得与该计划上次确认名单的差异和新摘要。常用目标成员或 SSH 身份变化时，自动触发和逐次审批都会暂停派发，须重新预览并确认。使用旧命令模板的计划已停用，可编辑为运维方案，原运行记录仍可查。

Worker 为正常轮询保留 5 秒容差。到期超过 5 秒的执行按漏跑保存，周期计划继续等待下一个有效时刻。

## 站内与邮件通知

| 方法      | 路径                                                                           | 用途                                                                      |
| --------- | ------------------------------------------------------------------------------ | ------------------------------------------------------------------------- |
| GET       | `/notifications`                                                               | 返回 `items` 和 `unreadCount`，支持 `projectId`、`level` 和 `unread` 过滤 |
| GET       | `/notifications/unread-count`                                                  | 获取个人未读数                                                            |
| PATCH     | `/notifications/:id/read` 或 `/notifications/read-all`                         | 标记单条或全部已读                                                        |
| GET / PUT | `/notifications/preferences`                                                   | 个人收件邮箱、`emailEnabled`、`minimumLevel` 和邮箱验证时间               |
| POST      | `/notifications/email/verify-request` 或 `/notifications/email/verify-confirm` | 申请六位邮箱验证码，确认时提交 `{code}`                                   |
| GET / PUT | `/notifications/flows` | 站内执行链订阅。GET 返回可见项目、入口与现有订阅。PUT 按当前账号全量保存 `{subscriptions:[{projectId,flowId?,mode}]}` |
| GET / PUT | `/notifications/subscriptions`                                                 | 读取或保存 `{subscriptions:[{projectId,stage}]}`                          |
| GET / PUT | `/notifications/smtp`                                                          | 管理员设置发件地址、平台访问地址、SMTP 和凭据引用                         |
| POST      | `/notifications/smtp/test`                                                     | 管理员验证 SMTP 连接和认证                                                |

独立 Go 版的 `stage: "FLOW"` 以执行链终态为准，复用站内收件箱。默认关闭。每人最多设置 300 项。省略 `flowId` 表示整个项目，具体入口优先。模式 `FAILURE` 只接收失败、部分失败、超时或待核查，`RECOVERY` 再接收恢复，`ALL` 接收全部终态（含取消）。GET 返回的 `since` 是服务端记录的起始时间，保存时不要提交。未变化的订阅保留起始时间。

初始多目标批次或同次触发共用一条通知，人工单机重试独立汇总。构建恢复按实际源码仓库和引用隔离，同分支允许由后续提交恢复。团队历史的 `sources[].triggered` 标出触发来源，多仓通知优先显示该引用及提交。部署恢复以受保护的写入目标为准。响应的 `title`、`message`、`createdAt`、`href` 和 `runs:[{id,name,status}]` 只包含当前成员获准查看的摘要。详情调用 `GET /access/history/:id`。任一原目标不可见时该条汇总整体隐藏，包括已读操作和未读计数。指定范围账号只可查看获授权的执行链通知。此类事件不创建邮件任务。

原有任务的通知阶段为 `BUILD`、`DEPLOY`、`ROLLBACK`，等级依次为 `NORMAL`、`WARNING`、`FAILURE`。邮件阈值包含所选等级，个人站内通知保留全部等级。手动与 AI 提交的任务通知发起人，自动触发的任务通知对应项目与阶段的有效订阅者。SMTP 凭据来自凭据中心，使用用户名及密码的发件配置需选择 TLS 或 STARTTLS。邮件队列对明确的临时失败有限重试，投递结果不明时标记待核查。

## 运维方案

`GET /operation-plans` 查询方案，`POST /operation-plans` 创建，`PATCH /operation-plans/:id` 保存新版本，`DELETE /operation-plans/:id` 归档。`GET /operation-plans/:id/versions` 查询历史版本。运维方案与项目执行图共用 `FLOW_V2` 画布、编译和执行引擎。可选的 `projectId` 为仓库、变量集、服务和产物提供项目上下文。

创建或更新一个独立的检查方案。

```json
{
  "name": "只读检查",
  "description": "检查系统版本",
  "category": "CUSTOM",
  "entryStartId": "start",
  "canvas": {
    "model": "FLOW_V2",
    "nodes": [
      { "id": "start", "type": "START", "name": "检查系统" },
      {
        "id": "inspect",
        "type": "FUNCTION",
        "operation": "SHELL",
        "name": "系统信息",
        "shell": { "command": "uname -srm", "timeout": 30 }
      },
      {
        "id": "end",
        "type": "END",
        "name": "结束",
        "finish": { "workspaceRetention": "KEEP_ON_FAILURE" }
      }
    ],
    "edges": [
      { "from": "start", "to": "inspect" },
      { "from": "inspect", "to": "end" }
    ],
    "endpoints": [{ "startId": "start", "endId": "end" }],
    "templates": []
  }
}
```

每次更新创建新版本。画布有多个开始节点时，`entryStartId` 指定该方案运行的入口。条件节点以 `branch.targetFact` 读取 `PACKAGE_MANAGER` 或 `OS`，用 `branch.cases` 定义匹配值。出线使用 `CASE:<id>` 或 `DEFAULT`。预览为每台目标采集事实，确定分支后随确认计划保存。

旧 `chain` 和 `preChecks`、`steps`、`postChecks` 会在读取时转换为统一画布。已有版本和定时任务仍沿用其已确认的历史执行格式。保存为 `canvas` 后使用公共执行引擎，开始节点允许覆盖的变量通过 `parameters["var:<key>"]` 提交。旧参数在已迁移流程中仍可供原命令读取。

先调用 `POST /commands/preview` 解析目标。用固定版本、运行参数和 `expectedTargetHash` 调用 `POST /operation-plans/:id/preview`，读取 `graph.targets` 和 `graph.configurationHash`。运行时向 `POST /operation-plans/:id/run` 传回同一参数、`confirmed:true`、`expectedConfigurationHash` 和 `idempotencyKey`。响应包含 `kind:"EXECUTION_GRAPH"`、`projectId` 和 `runs:[{runId,serverId}]`。每台服务器生成一条执行流记录。定时运维历史通过 `graphRuns` 返回同一次计划触发关联的执行流。

```json
{
  "version": 1,
  "parameters": {},
  "groupIds": ["<server group UUID>"],
  "expectedTargetHash": "<targetHash from preview>",
  "confirmed": true
}
```

在助手会话中使用 `suggest_operation_plan`，可选填目标服务器。它可以返回已有方案的 ID 和版本，或返回 `{type:"OPERATION_PLAN", definition}` 草稿。用户从工具消息打开画布，核对后使用普通方案创建接口保存。

方案新增版本后，显式选择的旧版本仍可执行。目标成员或 SSH 连接信息与预览不一致时，接口拒绝入队。重新预览并核对目标后可再次提交。管理员和运维人员可执行，只读账号可查看版本。成功入队后从返回的任务 ID 查询 `GET /tasks/:id`、`/tasks/:id/targets` 和 `/tasks/:id/logs?offset=0`。

## 交付记录与保护

执行预览固定开始节点所选服务器、关联服务及配置摘要。每次执行流使用一台服务器。跨服务器交付可在同一项目内拆成两条执行流，通过上游成功事件关联。命令中心及运维方案继续使用各自的批量目标配置。

### 项目产物定义

- `GET /projects/:projectId/artifact-definitions` 列出定义。每项包含 `id`、`name`、`slug`、`kind`、`relativePath`、`description`、`serviceIds` 及时间戳。
- `POST /projects/:projectId/artifact-definitions` 接收 `{name,slug,kind,relativePath?,description?}`。`name` 用于展示，`slug` 在项目内唯一，创建后固定。定义响应的 `environmentVariable` 为按此标识生成的脚本变量名。镜像产物标识使用 Docker 仓库名称。`DIRECTORY` 的 `.` 指整个工作区，`FILE` 的 `./docker-compose.yml` 指工作区下的具体文件，`DOCKER_IMAGE` 省略路径。
- `GET /projects/:projectId/artifact-definitions/:definitionId` 读取单项。`PATCH` 同一路径可修改展示名称、相对路径或说明。
- 新增或编辑服务的接口可传 `artifactDefinitionIds`，在同一事务保存服务配置和产物关联。省略时保留现有关联，传空数组时全部移除。`PUT /projects/:projectId/services/:serviceId/artifact-definitions` 可单独替换关联。定义的 `serviceIds` 为空时，产物由项目共享。
- `GET /artifacts?projectId=:projectId&artifactDefinitionId=:definitionId` 查询产物的版本。`displayName` 和 `slug` 来自产物定义，`name` 是该版本登记时的键。传入 `serviceId` 可限定为该服务允许使用的版本。

| 方法与路径                                                                                                                                                                  | 说明                                                                                                                                                                                        |
| --------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `GET /services/:serviceId/repositories`、`PUT /services/:serviceId/repositories`                                                                                            | 查询或保存服务与仓库关联，传入 `{repositories:[{repositoryId,repoPath,isPrimary}]}`。                                                                                                       |
| `GET /deployment-targets`、`GET /deployment-targets/:id`                                                                                                                    | 查询历史独立部署目标。新执行流在开始节点选择执行服务器。                                                                                                                                    |
| `GET /services/:serviceId/environments/:envId/config`                                                                                                                       | 读取历史服务环境配置。                                                                                                                                                                      |
| `GET /projects/:projectId/variables`、`PUT /projects/:projectId/variables`                                                                                                  | 查询或保存项目公共变量。                                                                                                                                                                    |
| `GET /environments/:envId/variables`                                                                                                                                        | 查询旧环境的本地变量。                                                                                                                                                                      |
| `GET /environments/:envId/variables/inherited`                                                                                                                              | 查询未被该环境覆盖的项目公共变量。                                                                                                                                                          |
| `GET /services/:serviceId/environments/:envId/variables`                                                                                                                    | 查询旧服务环境变量。                                                                                                                                                                        |
| `POST /projects/:projectId/variables/:key/reveal`、`POST /environments/:envId/variables/:key/reveal`、`POST /services/:serviceId/environments/:envId/variables/:key/reveal` | 管理员临时读取敏感值 `{value}`，读取动作记入审计。                                                                                                                                          |
| `GET /artifacts`                                                                                                                                                            | 按项目、服务、变量集合、服务器、类型、源码或验证状态筛选已登记实例。使用 `limit` 和最后一个实例 ID `cursor` 分页。                                                                          |
| `GET /artifacts/:id`                                                                                                                                                        | 通过逻辑或实例 ID 查看 `{artifactId,instances}`、实物状态和生产运行。                                                                                                                       |
| `POST /artifacts/:id/verify`                                                                                                                                                | 管理员、操作员可提交 `{instanceIds?}`，重新核对实物并记录结果和操作者。                                                                                                                     |
| `GET /artifacts/:id/download`                                                                                                                                               | 登录后下载文件或镜像归档，响应头 `X-Artifact-SHA256` 提供校验值。                                                                                                                           |
| `GET /deployments`                                                                                                                                                          | 查询逐服务器发布记录。                                                                                                                                                                      |
| `GET /projects/:projectId/services/:serviceId/delivery-status`                                                                                                              | 按环境、服务器和发布位置返回 `current` 与 `latestAttempt`。最近尝试可独立于激活记录，包含 `taskTargetId`、`releaseTaskId`、`phase`、开始与结束时间、脱敏错误及可选的 `deploymentRecordId`。 |
| `GET /registries`、`POST /registries`                                                                                                                                       | 查询、登记镜像仓库，创建限管理员。                                                                                                                                                          |
| `PATCH /registries/:id`、`POST /registries/:id/test`                                                                                                                        | 管理员编辑、测试 HTTPS Registry V2 连通和认证，`credentialId:null` 解除凭据绑定。                                                                                                           |
| `DELETE /registries/:id`                                                                                                                                                    | 管理员删除未被有效配置或镜像产物引用的镜像仓库，仍有引用时返回 409。                                                                                                                        |

项目公共变量的查询和保存返回 `{revision, variables}`。保存整份变量时提交 `{expectedRevision, variables:[{key,value?,isSecret?,description?,keepSecret?,credentialId?}]}`，其中 `expectedRevision` 取自本次编辑所用的读取结果。作用域已更新时，接口返回 `409`。继承变量的历史查询仍返回变量列表。新变量集合使用项目变量集合接口。

敏感变量以加密凭据引用存储，查询接口隐藏值。`keepSecret: true` 保留当前敏感值，提供新值可替换。执行流按开始节点的环境变量条目顺序覆盖同名值，单个变量在开始节点配置。预览和历史的 `simplified.environmentEntries` 返回按顺序固定的来源摘要。构建和部署会注入项目及已关联服务的标识。目录、文件和镜像交付详见 [执行流交付说明](执行流交付.md)。

管理员和操作员可调用 `/projects/:projectId/repositories/:repositoryId/connection`、`/branches` 和 `/commits` 的 GET 接口检查仓库、读取分支和查询最近提交。`/commits` 接受 `branch` 和 `limit`，默认 20 条，最多 50 条。给仓库绑定凭据需要管理员角色。

新建仓库、修改克隆地址或凭据时，系统探测远端 HEAD、分支及其完整提交 SHA，并记录 Git 标签名。使用 `GET /projects/:projectId/repositories/:repositoryId/branch-cache` 查询快照，使用该路径的 `POST /refresh` 重新探测。状态有 `PENDING`、`CURRENT`、`STALE` 和 `ERROR`。同一仓库探测失败时保留上次成功快照，切换仓库地址或凭据会清除旧快照。项目详情中的仓库包含 `defaultBranch`、`branchNames`、`branchCount`、`tagNames` 和 `tagCount`。尚未同步的名称列表及未知标签数返回 `null`，成功同步的空列表返回 `[]`。

### Git SSH 只读身份

管理员用 `POST /credentials` 创建 `type:"GIT_SSH_KEY"`。加密的 `secret` 包含以下字段，均为字符串。

- `sshUrl` 填 `git@host:team/App.git` 或 `ssh://git@host:2222/team/App.git`。主机、组织、仓库使用 ASCII 字母、数字、点、连字符或下划线，路径段须以字母、数字或下划线开头。只允许账号 `git`，禁用参数、查询、凭据和路径跳转。
- `privateKey` 为单仓只读 Ed25519 私钥，`passphrase` 可省略。`hostKey` 为管理员带外确认的 Git 服务 Ed25519 主机公钥行。`serverIds` 为 1 至 100 个已确认指纹的执行机 UUID，以半角逗号分隔。
- 可选 `hookUrl` 登记同一仓库完整 HTTPS 克隆地址。使用 Gitea 原生事件时必填，签名、协议、主机端口、路径、`full_name`、引用和 SHA 都须通过验证。其他同名仓库的事件被忽略。
- 项目仓库的 `cloneUrl` 必须与登记的 `sshUrl` 完全相同，绑定 `credentialId` 仍需管理员。通过 `PATCH /credentials/:id` 轮换时提交完整 `secret`，原授权版本失效。SSH 地址已保存但尚未绑定专用密钥的旧记录不能发起读取。登录密钥、自动构建脚本授权和仓库密钥各自独立。
- 仅扩展独立 Go 控制面项目仓库和执行流检出路径。管理端直接读取引用与历史，执行机独立读取提交或环境文件。检出会话仅代理已核对目的主机、用户 `git` 的临时登录签名，禁止任意签名与再次转发。托管平台需将该公钥限制为唯一仓库只读，控制面无法代替平台设置此权限。

### 显式检出子模块

单个 `start.sources[]` 可携带 `submodules:[{path:"libs/client",repositoryId:"子仓 UUID"}]`，不填或空数组表示跳过。每个源最多 8 项，路径为仓库内相对目录，支持 16 段以内的 ASCII 字母、数字、下划线、点、短横线，段首为字母、数字或下划线。子仓须在同一项目中单独登记，使用独立读取凭据或匿名访问。SSH 子仓也须授权到本次目标。直接调用、模板重绑和自动触发均校验子仓。

预览时管理端读取父提交的常规 `.gitmodules` 文件（上限 64 KiB）和 gitlink，地址必须与已登记的子仓克隆地址逐字相同。只按 gitlink 检出一级所选项，忽略跟踪分支，不递归，不执行自定义更新命令。执行机另行确认能读取每个固定 SHA。预览和运行的公开源码信息返回 `submodules[].{path,repositoryId,commitSha}`，不返回凭据、内部授权版本或克隆地址。重新运行时需保留该提交和子仓的有效授权。

### Git LFS 大文件

开始节点的 `sources[].lfs:true` 仅作用于该主仓，默认关闭。支持 HTTPS 仓库的 Git LFS v1 标准 SHA-256 指针和 basic 下载。仅回环 IP 允许 HTTP 测试。SSH 仓库需另行使用已授权的 HTTPS 登记。子模块内容不递归处理。启用前需清除自定义 `.lfsconfig`。需要独立 Linux 执行机和 Python 3.8 或以上版本，无需在目标机安装 Git LFS 客户端。

管理端从固定提交读取不超过 1 KiB 的标准指针，核对同一仓库 `/info/lfs/objects/batch` 返回的对象、大小和动作。支持与登记地址严格相同的 `<cloneUrl>/info/lfs/objects/<oid>`，可携带单项临时 `Authorization`。禁用重定向、签名查询、自定义头和其他端点。元数据读取每个 HTTP 响应上限 64 MiB，遍历少于 100,000 个树条目，单个源码项最多 128 个文件，展开后合计不超过 512 MiB，仍受检出步骤时限约束。预览与详情的 `sources[].lfs` 只返回 `files` 和 `bytes`，运行详情另有 `complete`。检出成功前该值为假。下载动作不持久化，执行时重新核实仓库授权并获取。Worker 与执行机分别计算文件摘要，全部核对通过后再替换指针。未完成会阻止后续构建。

### 命令部署和历史发布记录

命令部署的结果可以在执行流运行详情逐目标查询。重发和回滚通过执行同一条部署命令并选择对应的历史产物版本完成。部署切换和健康判断由命令定义。

`GET /projects/:projectId/services/:serviceId/environments/:environmentId/source-reviews` 保留历史审核，可按 `repositoryId` 和 `commitSha` 筛选。`GET /deployments/approvals` 保留管理员可见的旧审批记录。`GET /deployments` 提供 `isCurrent`、`rollbackOfDeploymentId` 和关联任务及图运行 ID。旧环境发布配置、独立部署目标、审批和回滚的写接口已退出正式应用。

### 产物保留

| 方法与路径                                  | 用途                                                                                   |
| ------------------------------------------- | -------------------------------------------------------------------------------------- |
| `GET /artifact-retention/policy`            | 读取有效保留策略和 `inherited` 状态。                                                  |
| `PUT /artifact-retention/policy`            | 保存 `{maxBuilds,maxDays}`，限制分别为 1–1000 批和 1–3650 天。                         |
| `DELETE /artifact-retention/policy`         | 删除指定项目或服务覆盖，恢复上一级策略。                                               |
| `PUT /artifact-retention/artifacts/:id/pin` | 以 `{pinned:true}` 固定产物，以 `{pinned:false}` 解除固定。                            |
| `GET /artifact-retention/preview`           | 查看保留策略的自动清理候选。                                                           |
| `POST /artifact-retention/preview`          | 接受 `{artifacts:[{artifactId,instanceId?}]}`，返回 `planDigest`、实例位置和保护原因。 |
| `POST /artifact-retention/prune`            | 再提交 `artifacts`、`planDigest` 和 `idempotencyKey`，返回持久化任务及实例状态。       |
| `GET /artifact-retention/jobs/:id`          | 查看清理任务、逐实例结果、失败和保留原因。                                             |
| `POST /artifact-retention/jobs/:id/retry`   | 复核当前保护关系后重试未完成实例。                                                     |

这些接口需要管理员权限。策略支持系统、项目和服务逐级继承，查询可使用 `projectId` 或 `serviceId` 指定范围。

默认保留最近 20 批且在 30 天内的构建产物。保留策略和运行结束后的临时产物共用清理任务。当前发布、回滚基线、在途执行计划和人工固定均受保护。Worker 清理前核对实物身份和所有权，外部引用只解除登记，仍有使用者的实物保留。清理前先将实例置为 `CLEANING`，新运行只能使用 `ACTIVE` 实例。历史详情保留生产来源、验证和清理结果。

## AI 接口

| 方法         | 路径                                                                 | 说明                                                                                                                                                           |
| ------------ | -------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| GET/POST     | /ai/providers                                                        | 列表/管理员创建：`{name,baseUrl,model,apiKey?或credentialId?,enabled?,timeoutSeconds?}`                                                                        |
| PUT          | /ai/providers/order                                                  | Go 版管理员设置启用顺序，提交 `{providerIds:string[],expectedOrder:string[]}`                                                                                  |
| PATCH/DELETE | /ai/providers/:id                                                    | 管理员更新/删除                                                                                                                                                |
| POST         | /ai/providers/:id/test                                               | 管理员只测试指定连接，不切换备用，返回安全摘要                                                                                                                 |
| GET/PATCH    | /ai/policies                                                         | 查询/管理员保存系统或项目策略                                                                                                                                  |
| DELETE       | /ai/policies/projects/:projectId                                     | 管理员移除该项目的策略覆盖，立即恢复继承系统默认值                                                                                                             |
| POST         | /ai/chat | 发送 `{message,conversationId?}`。未提供会话时创建只读会话；响应含会话 ID、答复和本轮工具结果 |
| GET          | /ai/services/:serviceId/environments/:environmentId/failure-handling | 返回该服务环境的配置及最近的故障记录。可用 `taskId` 限定到一次失败                                                                                             |
| PATCH        | /ai/services/:serviceId/environments/:environmentId/failure-handling | 管理员设置 `{enabled,component?}`。组件可选 `docker`、`compose`、`node`、`nginx`，省略或传 null 表示仅诊断                                                     |
| GET          | /ai/conversations                                                    | 当前账号的会话，含名称、权限、关注资源和更新时间 |
| POST         | /ai/conversations                                                    | 创建会话，可传 `{title?,mode?,resources?}`。模式默认为 `READ_ONLY`，也可选 `CONFIRM`、`FULL_CONTROL` |
| PATCH        | /ai/conversations/:id                                                | 仅发起者可更新名称、权限或整个关注资源列表。传入 `resources: []` 清空 |
| GET          | /ai/conversations/:id/messages                                       | 仅会话发起者可读                                                                                                                                               |
| GET          | /ai/conversations/:id/proposals                                      | 当前账号在指定会话中的提案与处理状态 |
| GET          | /ai/proposals                                                        | 当前用户的执行提案                                                                                                                                             |
| POST         | /ai/proposals/:id/confirm                                            | 重新校验权限、目标与配置后最多提交一次                                                                                                                         |
| POST         | /ai/proposals/:id/reject                                             | 拒绝提案，不执行                                                                                                                                               |

Go 版 `GET /ai/providers` 对所有启用的连接返回 `enabled:true`，`priority` 从 1 连续递增，1 为主用。禁用的连接返回 `enabled:false`、`priority:0`。创建或更新时传 `enabled:true` 会将新启用的连接追加到末尾。禁用或删除后，其余连接按原顺序递补。

管理员调用 `PUT /ai/providers/order` 时，`expectedOrder` 为上次查询中所有启用连接按 `priority` 升序排列的 ID，`providerIds` 为本次希望启用的完整 ID 顺序。两个数组内的 ID 各自不能重复。未列出的连接会停用，传 `providerIds:[]` 停用全部。成功后返回更新后的连接列表。若原顺序已变更，返回 `409`，需重新查询并核对顺序后再提交。启用前请确认[上下文共享范围](AI工具与权限.md#模型顺序与自动降级)。

旧版 NestJS API 不提供排序接口，创建或更新时传 `enabled:true` 会禁用其他连接。

`PATCH /ai/policies` 支持 `actionRules` 条件写操作规则，每条包含 `action`、`effect`（`DENY` 或 `CONFIRM`），以及可选的 `role`、`serverId`、`minimumTargets`。仓库写操作仅支持角色条件。省略数组保留已有规则，传空数组清除当前策略的条件规则。

API Key 不回显，更新时省略 Key 表示保留。AI 为空或禁用不会影响手工运维。策略与工具限制见 [AI 说明](AI工具与权限.md)。

每个会话可附加最多 20 项关注资源。单项格式为 `{kind,id,projectId?}`。项目、服务器、任务和运维方案分别使用 `PROJECT`、`SERVER`、`TASK`、`OPERATION_PLAN`。项目内的仓库、服务、产物定义和变量集合分别使用 `REPOSITORY`、`SERVICE`、`ARTIFACT_DEFINITION`、`ENVIRONMENT_SET` 并提供所属 `projectId`。资源列表可留空，助手仍可通过工具查找资源。提案确认时重新核对会话权限和资源授权。

仓库分析省略 `commitSha` 时固定远端默认分支的完整提交，返回证据路径、技术栈、服务线索、草稿和缺失字段。巡检通过固定 SSH 查询采集目标环境，诊断只返回结构化故障分类与失败步骤。

备份恢复由[维护命令](BACKUP.md)提供。

## V1.2 服务器资源与配置

以下路径使用统一前缀 `/api/v1`。

| 请求                                              | 权限与结果                                                                                                                                                                  |
| ------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `GET /monitoring/settings`                        | 登录后可读全局开关、采样间隔、保留天数和采集并发。                                                                                                                          |
| `PATCH /monitoring/settings`                      | 管理员可部分更新 `enabled`、`intervalSeconds`（15–3600）、`retentionDays`（1–90）、`concurrency`（1–10）。默认值为关闭、60 秒、7 天、3 路。                                 |
| `GET /monitoring/servers?summary=true`            | 返回各活跃服务器最近的采集状态、时间和指标。列表摘要只传根分区和首选网卡。                                                                                                  |
| `GET /monitoring/servers/:id?hours=24&metric=cpu` | 查看 1 或 24 小时趋势。指标可选 `cpu`、`memory`、`disk`、`rx` 或 `tx`，磁盘和网络使用 `mount`、`interfaceName` 选择。速率单位为字节/秒，缺失样本的值为 null。               |
| `PATCH /monitoring/servers/:id`                   | 管理员或运维员可更新单机 `enabled` 和首选 `interfaceName`，传 null 清除首选网卡。                                                                                           |
| `POST /monitoring/servers/:id/refresh`            | 管理员或运维员刷新单机采样，同一台主机复用进行中的采集。关闭监控或采集并发已满时返回 409。                                                                                  |
| `POST /servers/configuration/compare`             | 管理员或运维员传入不同服务器的 `baselineId` 和 `comparisonId`。每行 `EQUAL` 表示一致，`DIFFERENT` 表示有差异，`UNKNOWN` 表示至少一侧缺少事实。单侧 SSH 失败保留另一侧结果。 |
| `POST /configuration-inspections` | 管理员或运维员盘点。整组传 `groupId`，手动选择传 `serverIds`。可传跟踪字段 `fields` 和参考机 `referenceServerId`。返回本次报告。 |
| `GET /configuration-inspections/baselines` | 返回各组当前已确认的基线、参考值、版本及采集间隔。 |
| `POST /configuration-inspections/baselines/:groupId` | 从该组已完成的报告确认基线。提交 `reportId`、`referenceServerId`、`fields`、`expectedVersion`（首次为 0）、`confirmed: true` 和 `intervalMinutes`（手动采集传 null）。版本冲突返回 409。 |
| `PATCH /configuration-inspections/baselines/:groupId/schedule` | 提交 `expectedVersion`、`expectedIntervalMinutes` 和新的 `intervalMinutes`（暂停传 null）。调整间隔或暂停时保留基线值，主机离线也可操作。 |
| `GET /configuration-inspections` | 分页查阅历史报告，可按 `groupId` 筛选。 |
| `GET /configuration-inspections/:id`、`GET /configuration-inspections/:id/export` | 登录用户查看报告或下载 JSON。返回采样来源、当时的成员和基线版本，以及各主机逐字段的本次、参考与前次成功值。 |

### 指定配置文件的差异与分发

| 请求 | 输入与结果 |
| --- | --- |
| `POST /config-files/previews` | 提交绝对 `path`、`groupId` 或 `serverIds`、`referenceServerId` 或 UTF-8 `content`、`sensitive` 和 `validation`（`NONE`、`JSON`、`INI`）。参考机须在本次范围内，单文件最多 256 KiB。返回 15 分钟有效的预览 ID、参考摘要和每台机器的状态、旧摘要。普通文件的差异行包含新旧行号；敏感文件只展示摘要。 |
| `POST /config-files/previews/:id/confirm` | 提交 `{serverIds, createServerIds}`。后一项逐台确认此前不存在、要新建文件的机器。相同预览与相同名单重复确认会返回同一 `taskId`；名单改变需新预览。 |
| `GET /config-files/tasks/:id` | 查看任务类型、各台机器的结果和可用的重试或恢复操作。 |
| `POST /config-files/tasks/:id/retry-preview` | 指定失败主机的 `serverIds`，重新读取目标、生成新预览。任务结束后的 7 天内可复用加密保存的参考内容。 |
| `POST /config-files/tasks/:id/restore` | 提交 `{serverId}`，为该台创建恢复任务，使用它自己的备份；从缺失状态创建的文件可恢复到缺失状态。 |

预览及写操作限管理员、运维员。写入前再次校验目标文件身份与摘要，校验失败保留原件。成功、冲突、校验失败和结果未知逐机记录。目标 Linux 需有 Python 3 并支持同文件系统原子改名；目标目录下的 `.veyops-config-state` 按任务保存该机恢复所需的数据。7 天期限适用于平台加密保存的重试参考内容，服务器上的恢复备份会保留，需纳入目标磁盘的空间规划。平台日志、审计和通用任务详情均不写入配置正文。

## 项目服务与发布状态

| 接口                                                    | 权限与用途                                                                                                                                                                                                     |
| ------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `GET /project-catalog`                                           | 登录用户可查看活动项目、服务、按配置排序的完整访问地址及发布状态摘要。可传 `q` 搜索项目、服务、地址名称和标签，或传 `tag`、`projectId`、`serviceId` 筛选。摘要包含最近尝试与当前版本的健康状态及已知观察时间。 |
| `GET /projects/:id/services/:serviceId/delivery-status` | 登录用户可查询历史受管发布的逐目标记录，包括已确认激活的版本和待核查结果。命令部署的结果见服务关联的执行流运行。                                                                                               |

## 镜像管理

| 接口 | 行为 |
| --- | --- |
| `GET /images/servers/:id` | 通过 SSH 同步镜像，返回 `observedAt`、`stale`、镜像 ID、标签、Digest 和项目产物关联。 |
| `GET /images/registries/:id`、`GET /images/registries/:id/tags?repository=team/app` | 分页列出镜像库或标签，可用 `after` 续页。目录的 `repositoryArtifacts` 按镜像库路径列出已登记产物版本。标签页返回本库的 `artifacts`，存在候选产物时还返回本页的 `tagDigests`，值为当前 manifest 摘要或表示未核验的 `null`。 |
| `POST /images/operations/delete-preview` | 用 `images` 核对引用、产物保护和镜像身份。返回逐项原因、`canDelete` 和供确认使用的 `review`。 |
| `POST /images/operations` | 管理员或运维员可拉取、迁移、导出、删除、添加或移除本地标签、推送仓库、创建容器。拉取使用 `references`，已有镜像用 `images` 指定来源服务器和完整镜像 ID。迁移可指定多个 `targetServerIds`。删除时用 `deleteReview` 传入预览的 `review` 值。 |
| `GET /images/exports/:taskId/:serverId` | 下载当前用户有权读取的已完成导出。导出到服务器时，创建任务传 `destination: "SERVER_DIRECTORY"`、目标和绝对目录。 |
| `POST /images/servers/:serverId/imports/preview` | 管理员或运维员以 `application/octet-stream` 上传 Docker save 归档。支持 tar 和 gzip，上传上限为 2 GiB，预览有效期为 30 分钟。响应包含临时上传 ID、归档 SHA-256、镜像 ID、标签、平台、目标平台和校验结果。 |
| `POST /images/servers/:serverId/imports/:uploadId/confirm` | 在同一账号、同一目标下复核归档并提交导入任务。重复确认同一次上传返回已有任务。可在任务中心查看结果。 |

### 按环境核对实机版本

基础路径为 `/projects/:projectId/services/:serviceId/version-checks`。

| 请求 | 行为 |
| --- | --- |
| `GET` 基础路径 | 返回可选环境、当前环境的候选服务器和最近的核对报告。可传 `environmentId`。读取页面和历史均不发起 SSH。 |
| `POST` 基础路径 | 管理员或运维员提交 `{environmentId, serverIds?}`。省略名单时核对该环境中的部署目标，手选时仅核对所选服务器，每次最多 100 台。响应含 `id`、起止时间、按主机统计的 `counts` 和逐位置的 `targets`。 |
| `GET` 基础路径下的 `/:reportId` | 读取当次报告，包括各主机的来源发布、预期值、实测值、时间、原因，以及可用的容器副本证据。 |

`MATCH` 表示证据一致，`DRIFT` 表示观察到偏离，`NO_EXPECTED` 表示该处没有已激活的发布，`UNKNOWN` 表示实机或证据无法核实。各部署位置独立取预期记录。SSH 离线时，本次实测为空，先前的有效值与时间单列于 `previous`。核对只产生独立报告。

## 服务管理与运行日志

| 服务器实例接口 | 用途 |
| --- | --- |
| `GET /servers/:id/runtime-services` | 获取该机的容器和 systemd 服务，按 `type=DOCKER` 或 `SYSTEMD` 查询单一运行时。结果包含实例、项目关联、采样时间及运行时错误。 |
| `GET /servers/:id/runtime-services/logs` | 传入实例的 `type` 和 `id` 查看日志尾部，`limit` 默认 50，最大 200。跟随时可带上次响应的 `cursor`。 |
| `GET /servers/:id/runtime-services/container-config` | `ids` 为用逗号分隔的完整容器 ID。返回脱敏的运行参数、`docker run` 文本和 Compose 草稿。带 `binding` 时只接受一个容器。 |
| `POST /servers/:id/runtime-services/actions` | 管理员或运维人员传入 `requestId`（UUID）、`type`、`id` 和 `action`。支持 `START`、`STOP`、`RESTART`。独立容器还支持 `RENAME`（需 `newName`）和 `REMOVE`（需先停止）。 |
| `GET /servers/:id/runtime-services/actions` | 查看最近 20 次操作。路径末尾追加 `/:requestId` 查看指定操作。 |
| `POST /servers/:id/runtime-services/actions/:requestId/check` | 核对实例状态，刷新 `observed` 与 `observed_at`，保留原操作结果。 |

从已登记的服务访问实例时，先按 `monitorId`、`monitorRevision` 和 `locationId` 选择清单中匹配的 `associations` 项，取其 `binding`。每个副本有独立的绑定标识。读取日志或容器配置时将它放入查询参数，启停和重建预览时放入 JSON 请求体。Go 控制面会核对服务器、服务版本、部署位置和实例身份。绑定不符时返回 409，请重新获取清单。该标识不能代替账号授权。

一次人工确认使用一个请求 ID。重试同一请求返回原记录。请求 ID 对应的操作人、服务器、实例、动作或新名称不同，或同实例另有操作正在处理时，返回 409。结果为 `UNCERTAIN` 时先核对，实例当前在运行也无法证明上次重启执行成功。

实例日志返回 `{lines, observedAt, cursor, unchanged}`。首次读取或内容变化时，`lines` 是本次完整尾部，客户端用它替换上一份。尾部相同时返回 `unchanged: true` 和空数组，客户端保留已有行。`observedAt` 为本次使用的采样时间。切换服务器、实例或行数时应清除游标。相同实例、参数、角色和脱敏范围的并发读取可在同一 API 进程共享。Docker 使用完整容器 ID。systemd 活跃单元有 InvocationID 时只读本次启动的日志，停止的单元仍可查看历史尾部。读取期间单元身份变化会返回 409，客户端应清除原日志和游标后重新获取。

`GET /service-monitors` 返回 `{items}`。每个监控包含所属项目、服务及部署位置 `locations`。项目服务沿用服务 ID。独立系统服务的 `projectId` 和 `serviceId` 为空。

| 接口 | 行为 |
| --- | --- |
| `GET /service-monitors/:id` | 返回监控配置和各位置的最近状态、时间及实例。 |
| `POST /service-monitors` | 提交 `name` 和 `locations` 创建监控。接入项目服务时同时提供 `projectId`、`serviceId`。 |
| `PATCH /service-monitors/:id` | 提交 `expectedRevision`，以及需要修改的名称或完整位置列表。版本冲突返回 409。 |
| `DELETE /service-monitors/:id` | 移除监控配置及其采集记录。 |
| `POST /service-monitors/:id/refresh` | 立即采样启用状态监控的位置。 |
| `GET /service-monitors/:id/events` | 列出该服务的状态变化。 |
| `GET /service-monitor-activity` | 返回最近动态 `items`、当前异常位置 `issues`、异常位置总数 `issueCount` 和监控位置数 `monitoredLocations`。 |
| `GET /service-monitor-queues` | 管理员或运维员按需读取全平台的状态检查和历史日志采集队列快照，无需连接目标机。 |

队列快照包含查询时刻 `asOf`、状态检查队列 `state` 和历史日志队列 `logs`。时间戳为 Unix 毫秒。每个队列只统计已启用且所属服务器有效的位置。

| 字段 | 含义 |
| --- | --- |
| `sources`、`unsampledCount` | 启用位置数，以及尚无状态检查结果或成功日志采集记录的位置数。 |
| `dueCount` | 已到期且没有有效采集租约的位置数。 |
| `oldestDueAgeMs`、`dueWithoutTimestamp` | 已知到期时间的位置中最长等待毫秒数，无已知到期记录时为 null。早期尚未首次采样的位置可能缺少到期时间，这部分计入 `dueCount` 并单列数量。 |
| `latestSampleAt` | 队列中最近一次实际状态检查或成功日志采集的时间。尚无记录时为 null。 |
| `ageP50Ms`、`ageP95Ms` | 各位置最后一次状态检查或成功日志采集距 `asOf` 的毫秒数，按最近秩计算 P50、P95。未曾采样的位置不参与统计，全为空时返回 null。 |

每个位置指定 `serverId`、`type`（`DOCKER` 或 `SYSTEMD`）、`selector` 和三个开关 `logsEnabled`、`monitorEnabled`、`alertsEnabled`。启用告警需要同时启用状态监控。匹配方式如下。

| selector.kind | 其他字段 | 含义 |
| --- | --- | --- |
| `COMPOSE_SERVICE` | `project`、`service` | 同时匹配 Compose 的项目和服务标签，支持多个副本。 |
| `CONTAINER_NAME` | `name` | 精确匹配已有容器名。 |
| `SYSTEMD_UNIT` | `unit` | 使用已有 unit 全名，例如 `orders.service`。 |
| `RUNTIME_NAME` | 无 | 使用项目服务固定运行名，部署命令可引用 `VEYOPS_SERVICE_RUNTIME_NAME`。 |

日志接口以 `/service-monitors/:id/logs` 开头，项目服务也可使用既有路径 `/projects/:projectId/services/:serviceId/logs`。

| 接口 | 行为 |
| --- | --- |
| `GET /sources` | 返回各服务器的采集状态、最近成功时间、错误及保留上限。 |
| `POST /refresh` | 管理员或运维员立即采集启用的来源，可传 `sourceIds` 选择部分来源。 |
| `GET /entries` | 按 `serverId`、`sourceId`、`instance`、`q`（日志文本子串）、`from`、`to` 筛选。时间使用毫秒，使用响应中的 `nextCursor` 作为下一页 `before`。 |
| `GET /stream` | 以 SSE 推送已采集的日志，支持按位置和实例筛选。 |

监控事件的站内通知使用 `stage: "SERVICE_MONITOR"`，详情位于 `monitorEvent`。读取通知和更新已读状态沿用 `/notifications` 接口。

管理员和运维员可按服务器或分组管理维护窗口。时间字段使用 Unix 毫秒。

| 接口 | 行为 |
| --- | --- |
| `GET /maintenance-windows` | 列出已安排、生效中的窗口，以及最近结束的 100 个窗口。每项含起止时间、提前结束时间、原因、状态和已确认的服务器。 |
| `POST /maintenance-windows/preview` | 提交 `{scopeType, scopeId}`，其中 `scopeType` 为 `SERVER` 或 `GROUP`。响应中的 `servers` 和 `locations` 用于确认覆盖范围，`revision` 用于创建窗口。 |
| `POST /maintenance-windows` | 提交预览用的范围、`revision`、`startsAt`、`endsAt`、`reason`。覆盖范围已变化时返回 409，客户端应重新预览。服务器名单在确认时固定。 |
| `POST /maintenance-windows/:id/end` | 提前结束当前窗口，也可取消尚未开始的窗口。重复调用返回窗口当前状态。 |

窗口从 `startsAt` 开始生效，到 `endsAt` 或提前结束时刻为止。同一台服务器只要还有一个有效窗口，就继续采样并保留原始事件，同时抑制服务监控通知。窗口内发生并恢复的故障可在监控事件中回看。窗口结束后首次采样确认故障持续时，补发一次通知。

同一台主机的多个监控位置因 SSH 不可达时，共享一条站内故障通知。通知附带 `hostIncident.affectedLocations`，每个成员的 `monitorId`、`locationId` 和 `eventId` 共同定位该位置的原始故障事件。主机连接恢复时，仍异常的服务可继续单独处理。其他主机与单个服务自身的故障独立通知。`GET /service-monitors/:id/events` 仍按位置返回原始事件。

## AI 会话管理

使用 `GET /ai/conversations` 查看自己的会话，`POST /ai/conversations` 创建，`PATCH /ai/conversations/:id` 修改名称、权限或关注资源。使用 `DELETE /ai/conversations/:id` 删除，成功返回 204。其他账号访问该会话返回 404。删除会清除消息并撤销待审批提案，任务执行记录和操作审计独立保存。

## 挂载点容量与占用归因

在服务器详情的「磁盘空间」查看每个挂载点，或从站内低空间通知打开对应主机。页面读取已有 Linux 监控采样。默认使用率达到 90% 且连续 3 次有效观测才提醒，同一挂载点连续 3 次低于阈值后产生一次恢复通知。更改策略作用于该服务器；每个挂载点独立计数。离线时仍可查看最后采样时间和容量。

| 接口 | 范围与行为 |
| --- | --- |
| `GET /monitoring/servers/:id/capacity` | 查看阈值、采样时间和各挂载点的容量、可用量、增长量及预计耗尽时间。 |
| `PATCH /monitoring/servers/:id/capacity` | 管理员或运维员提交 `usedPercent`（1–100）与 `consecutiveSamples`（1–20）。 |
| `POST /monitoring/servers/:id/capacity/attribution` | 管理员或运维员提交当前采样中的 `mount`，例如 `{"mount":"/data"}`。请求发起一次有时限的只读检查。 |

预计耗尽时间根据过去 6 小时内的有效观测计算，至少覆盖 30 分钟并有 3 段持续增长。采样间断、重启、挂载变化或扩容会重建基线；无法辨认设备、增长停止或只读的挂载点也会显示原因。站内预警与恢复使用 `MOUNT_CAPACITY`，按用户分别保存已读状态，尊重服务器维护窗口。

占用归因列出平台已知工作区、已登记产物和可识别的 Docker 镜像层。多个登记可引用同一实体，已归因合计按物理占用去重。共享层、未归因空间及当前能确认的可回收量分别展示。权限不足、超时或存储驱动不提供可核实的数据时，请结合报告的部分结果和采样时间判断。处置从原产物、镜像或任务入口进行。

### Docker 容器重建

管理员和运维角色可在服务器的服务清单中预览、确认及恢复独立容器。接口前缀为 `/api/v1/servers/:serverId/container-recreations`。

| 请求 | 行为 |
| --- | --- |
| `POST /preview` | 传入完整 `containerId`，可选 `image` 为本机镜像 ID 或 digest 引用。已登记服务带 `binding` 预览时省略 `image`，仅允许沿用原镜像 ID。返回十分钟有效的操作 ID、端口、挂载、网络及恢复信息。 |
| `POST /:id/execute` | 使用生成预览的账号确认。重复请求返回同一回执。旧容器按原始 ID 保留，成功后停用其自动重启。 |
| `GET /` | 列出待恢复或执行中的操作，以及最近二十条终态记录。 |
| `POST /:id/recover` | 在回执允许恢复时重新连接原引擎，核对候选与原实例身份，再复原旧名称、重启策略和运行状态。 |

应用层通过 `infrastructure/docker/docker-management.module.ts` 调用预览、切换与恢复，通过 `DockerResources` 及同目录的镜像、归档等专用接口访问 Engine。新增端点的 HTTP 动词、路径、请求体编码和响应读取应放在该目录。业务模块负责权限、资源归属、并发、审计和页面数据。原始 inspect 配置仅在适配器内用于创建容器，回执与审计保存身份及观测结果。用户执行图中的自定义命令按原脚本执行。

### 执行图与历史流水线的触发记录

控制面启用 `execution-graphs` 后，登录用户可通过下列项目级 GET 接口读取最近 100 条事件，按发生时间和记录 ID 倒序排列。

| 接口（相对 `/projects/:projectId/execution-graph`） | 返回的数据 |
| --- | --- |
| `/triggers/:triggerId/events` | 触发的版本、参数、重复事件关联，以及各目标仍可见的运行状态 |
| `/legacy-pipelines/:pipelineId/trigger-history` | 旧流水线事件的原始 ID（含 `legacy:` 前缀）、触发器和任务引用 |

旧表 `pipeline_webhooks`、`pipeline_triggers` 和 `pipeline_trigger_history` 随数据库备份恢复。归档接口只读，生产入口仍由执行图的 Webhook 和调度器负责。

### 运行历史与任务日志保留

独立 Go 控制面 `settings` 模块，仅管理员。使用 `GET /run-retention` 读取 `revision`（首次为空字符串）、`projects`、`standalone` 和 `settings`。策略示例为 `{"automatic":false,"defaults":{"history":{"mode":"DISABLED"},"logs":{"mode":"DAYS","value":30}},"projects":{}}`。每个项目 ID 可单独指定 `history`、`logs`，允许 `INHERIT`。两层都允许 `DISABLED`、`DAYS`（1–3650 天）、`LAST`（1–10000 批）。仅后两者可设 `includeFailures:true`。缺省不清理存量。

1. `POST /run-retention/preview` 提交 `{revision,settings}`。返回全系统 `previewHash,groups,history,logs,estimatedBytes,skipped,batchSize`，不修改数据。
2. `PUT /run-retention` 提交上述请求及 `previewHash`，重新检查并返回新的 `revision,settings`。仅显式开启 `automatic` 后独立 Worker 定期执行。
3. 以已保存策略重新预览后，`POST /run-retention/execute` 只提交 `{revision,previewHash}`。版本或候选变化返回 409。成功返回本批 `history,logs,deferred,remaining,cursor`，延期请检查文件权限与归属。每轮最多 50 批。已清理的日志返回 `cleaned:true` 和提示内容。计数和保护规则见 [保留说明](go-artifact-retention.md)。

### 构建与检查报告

在 FLOW_V2 的 `CHECK.shell`、`SHELL.shell` 或 `BUILD.build` 可选配置 `reports`。例如 `[{"format":"JUNIT","path":"api/reports/junit.xml","required":true},{"format":"COBERTURA","path":"api/reports/coverage.xml"}]`。路径从本次工作区根目录起算，限 16 层、300 字符，每层为字母、数字、下划线开头的 ASCII 文件名，可含点或短横线。构建报告必须位于该构建目录下。每种格式最多一份，路径不可重复。命令不得设置忽略失败，构建必须提供构建命令。旧图无此字段时执行和摘要不变。

运行详情及有权限的 `GET /access/history/{id}` 增加可选 `reports`，每节点、执行目标、格式仅返回最后一次执行的摘要。含 `nodeId,serverId,serverName,attempt,format,required` 和 JUnit 的 `passed,failed,skipped,durationMs,failedCases` 或 Cobertura 的 `lines,covered`。可比较时 `previousPercent` 为同项目、版本、入口、环境、节点和目标、当前可见的上一次成功运行覆盖率。只返回数字及固定状态，忽略 XML 内标签值、测试名、文件路径与输出。归档后普通详情不再可读。

`issue` 取 `MISSING`、`UNSAFE`、`LIMIT`、`EMPTY`、`INVALID`、`UNAVAILABLE` 或 `UNCHANGED` 时无有效数据，若 `required:true` 则步骤失败。收集错误不会触发命令重试。JUnit 根据 testcase 元素统计，failure 和 error 合计失败，同一用例只计算一次；耗时按用例 time 秒数累加。失败定位以文档顺序从 1 开始，最多列出 20 个序号。Cobertura 使用根元素 lines-valid 与 lines-covered，不混合不同目标的分母。

### 可选依赖缓存

FLOW_V2 的 `BUILD.build.dependencyCache` 接受 `{"tool":"NPM","toolchain":"node22-npm11","lockFile":"package-lock.json","maxMiB":64,"expireDays":7}`。必须配置安装命令。工具为 `NPM`、`MAVEN` 或 `NUGET`。锁文件相对构建目录，最大 4 MiB、8192 个校验值。工具链标识限 80 个 ASCII 字母、数字、点、加号、减号或下划线，首位为字母或数字。每项目、目标、入口和节点合计 1–256 MiB，包保存后 1–90 天过期。默认无此配置。

手动预览和确认运行使用相同的 `inputs.dependencyCache`。不传为常规恢复，`SKIP` 完全跳过平台缓存，`REBUILD` 不读取、安装成功且校验通过后更新。未配置缓存的入口不可指定覆盖。预览的 `simplified.dependencyCaches` 仅给出节点、工具、版本、相对锁文件、缓存路径前缀、容量、已用和期限。容量统计不参与配置摘要。未检出时不能预判命中。

有权访问的运行详情返回 `dependencyCaches[]`，含 `nodeId,durationMs,cache`。其中 `cache` 仅含工具、`maxMiB,restoredBytes,savedBytes,status`。状态为 `HIT/MISS/SKIP/REBUILD/CORRUPT/UNAVAILABLE/UNPINNED/BYPASS_SECRETS`。保存字节为 0 表示本次没有发布新副本。取得的包仅供安装工具使用，退出结果仍取决于原安装命令。缓存不能下载或作为发布输入。

### 执行机平台边界

手动执行链及批量目标预检对已识别的 Windows 原生或兼容层执行机返回 `BUILD_TARGET` 错误，触发规则预检返回 `eligible:false` 和原因。直接提交、队列派发和跨机源读取也需通过平台检查。原有缺少操作系统探测值的服务器继续兼容，迁移前应核实实际平台。详见 [Windows 核对表](windows-build-readiness.md)。
