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
