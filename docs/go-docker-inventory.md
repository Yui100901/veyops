# Docker 只读盘点（#93）

在 `GO_CONTROL_MODULES` 中加入 `docker-inventory`，并使用与现有服务相同的数据库和主密钥。镜像页的清单和详情、容器页的 Docker 类型清单和配置导出会使用 Go。混合清单同时收集 Go 的 Docker 结果和 `TS_UPSTREAM` 的 systemd 结果，任一类型读取失败时可查看另一类型。关闭开关即可恢复原路由。

平台固定使用 docker-manager/sdk v0.6.2。每次盘点都从服务端配置解析 SSH 凭据、已确认的主机指纹和绝对 socket 路径。一次操作独占一个协商版本的 Engine 客户端，限流计入平台共享的 SSH 配额。请求取消或操作结束即释放连接。缓存键包含凭据修订；显示结果前再次核对绑定。远端 rootless 使用所属账号的实际 socket 路径，例如 `/run/user/1000/docker.sock`。

容器详情和导出使用完整容器 ID，导出文本固定镜像 ID。普通环境变量、标签值和命令参数也按页面权限脱敏。镜像详情按镜像 ID 过滤实际使用者，产物匹配区分注册引用、不可变身份匹配和已移动标签。离线镜像清单只回退到同一身份的上次观测。

镜像重建页可按项目查询镜像产物的构建配方、原始镜像身份和最近 50 个重建结果，也可从服务器上的完整镜像 ID 追溯该项目的重建结果。配方来自产物登记的快照，其中的构建参数仅展示变量集合、键和当时的修订号。缺少配方的镜像保留手工选择源码的入口。

`go test ./internal/dockerinventory ./internal/control` 覆盖协议模拟、双端点同名资源、SSH socket-only 转发、配置脱敏和凭据修订。设置 `VEYOPS_TEST_ENGINE_SOCKET` 后同一套测试会连接真实 daemon，在 CI 中分别使用 rootful 和 rootless。
