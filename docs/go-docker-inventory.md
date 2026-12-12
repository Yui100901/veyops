# Docker 盘点和运行服务操作（#93、#106）

在 `GO_CONTROL_MODULES` 中加入 `docker-inventory`，并使用与现有服务相同的数据库和主密钥。镜像页的清单和详情、容器页的 Docker 类型清单和配置导出会使用 Go。Go 并行采集 Docker 与 systemd 清单，其中一类读取失败时仍能查看另一类。

`docker-inventory` 同时接管运行服务操作。切换前等待在途请求完成，保留原库的 `runtime_operations` 和 `runtime_change_links`。Go 以请求 ID 和实例为准登记操作，先提交记录与审计，再执行命令。Docker 使用同一条连接核验 Engine 和实例并调用 SDK。systemd 通过 SSH 调用 systemctl。操作超时或连接中断后复用原请求 ID 核对状态。进程异常退出留下的处理中记录，在 150 秒后查询时会转入待核对状态。

平台固定使用 docker-manager/sdk v0.6.2。每次盘点都从服务端配置解析 SSH 凭据、已确认的主机指纹和绝对 socket 路径。一次操作独占一个协商版本的 Engine 客户端，限流计入平台共享的 SSH 配额。请求取消或操作结束即释放连接。缓存键包含凭据修订；显示结果前再次核对绑定。远端 rootless 使用所属账号的实际 socket 路径，例如 `/run/user/1000/docker.sock`。

容器详情和导出使用完整容器 ID，导出文本固定镜像 ID。普通环境变量、标签值和命令参数也按页面权限脱敏。镜像详情按镜像 ID 过滤实际使用者，产物匹配区分注册引用、不可变身份匹配和已移动标签。离线镜像清单只回退到同一身份的上次观测。

镜像重建页可按项目查询镜像产物的构建配方、原始镜像身份和最近 50 个重建结果，也可从服务器上的完整镜像 ID 追溯该项目的重建结果。配方来自产物登记的快照，其中的构建参数仅展示变量集合、键和当时的修订号。缺少配方的镜像保留手工选择源码的入口。

`go test ./internal/dockerinventory ./internal/control` 覆盖协议模拟、双端点同名资源、SSH socket-only 转发、配置脱敏和凭据修订。设置 `VEYOPS_TEST_ENGINE_SOCKET` 后同一套测试会连接真实 daemon，在 CI 中分别使用 rootful 和 rootless。

### 历史镜像重建确认

启用 `GO_CONTROL_MODULES=image-rebuilds` 后，执行重建的 POST 由 Go 处理。预览发现构建参数变化时，调用方须显式确认。确认时会再次检查本项目变量集合中的键、公开属性和修订。每个预览至多入队一次，同一用户重试可凭预览 ID 取回任务，即使预览缓存已经清理。

镜像重建 Worker 在调用 Engine 前按确认的修订读取变量。队列和审计保存变量引用，构建输出使用本次运行独立的标签。

### 镜像操作与离线导入

启用 `image-operations` 后，Go 接收镜像操作、删除预览和离线导入的请求。提交前会核对所有参与服务器、凭据修订和 Engine 身份。同一批次的任务、目标和审计记录在一个事务中写入。删除需要提交预览摘要，入队时和执行前都会复核镜像引用和产物保护。入队成功后，各目标分别记录执行结果。

执行镜像任务前，Worker 会检查提交人的当前权限、任务租约和 SSH 连接身份。使用 Registry 凭据的拉取、推送还要核对提交时的凭据修订。同一凭据 ID 下轮换密码也需重新提交。切换前请先排空旧版未记录凭据修订的私库任务，否则 Go Worker 会拒绝执行这些任务。

离线导入只接受 Docker save 归档及其 gzip 压缩包。预览会核对配置、分层摘要、可选的 OCI 索引、标签、目标平台和同名镜像。单份上传上限为 2 GiB，外层 tar 展开和镜像层解压各限 8 GiB。一次最多 100 个镜像条目。多个架构共用同一个标签时，请先按目标平台单独导出。

`DATA_DIR/image-imports` 最多暂存 16 份预览。预览绑定账号、目标服务器及其连接配置、Engine 和原始归档摘要，有效期 30 分钟。未完成的上传保留最多 6 小时后可回收。Worker 每 10 分钟巡检一次，新上传前也会清理过期文件。确认使用同一文件系统的硬链接把归档交给任务，Worker 会再次校验私有副本。重复确认返回原任务，已删除任务需要重新上传。

`TestImageSubmissions` 和 `TestImageImportHTTP` 使用本地 SSH 转发与模拟 Engine。在测试环境设置 `VEYOPS_TEST_POSTGRES_URL` 可同时验证 SQLite、PostgreSQL。Docker CI 中的 `TestLiveDownload` 和 `TestLiveEngineImageOperations` 分别验证平台导出的压缩包和跨引擎导入。

## 镜像批次

`fleet-submissions` 提供 `POST /docker-fleet/preview`、确认、保护、回查和下载。每次最多选择 20 台服务器、40 个镜像引用，预检最多并行连接 3 台，10 分钟内确认。预检失败的服务器和资源会单独标为阻断。纯 Go 宿主负责领取 `DOCKER_FLEET`，混合运行时仍由原任务消费方独占。

- 同步按架构验证清单与配置，固定分发摘要，复核目标标签、Engine、主机与凭据后拉取。覆盖本地标签时检查容器及平台关联，私库推送后回读摘要。
- 镜像集支持合并或分别导出。在任务目录临时暂存，复查 Docker-save 清单、OCI 描述符、镜像层、标签和架构后发布 gzip。展开上限 8 GiB，压缩上限 1 GiB。
- 回收只允许管理员确认，卷另需确认。停用容器的引用、产物、人工保护、应用备份、迁移和重建恢复点都纳入核查。实际处理在服务器镜像锁下按单项再次检查，调用非强制删除并回读。外部进程仍可能同时操作 Docker，不能把卷名当作永久身份。未核实的结果应先复查，再重新预检。

`TestFleetPreviewWorker` 在两种数据库和回环 SSH 下覆盖真实 HTTP 到内嵌 Worker 的链路，Engine 和仓库响应由测试提供。`TestFleetLateReceiptCannotRewriteItem` 验证失租隔离。`TestLiveEngineImageOperations` 在 Docker CI 的 TLS 私库验证同步、清单和多镜像导出。
