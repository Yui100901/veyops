# Docker 构建、发布与恢复

项目执行图的 Dockerfile 构建、流水线镜像构建、推送和 Compose 发布共用 `apps/api/src/infrastructure/docker`。服务器上的业务脚本仍按用户填写的命令运行。平台内置镜像管理无需在目标机安装 Docker CLI、Compose 插件或 Python。

## 执行条件

- 管理端使用配置的 Unix socket。隔离构建使用已核验的 rootless socket。远端通过已确认指纹的 SSH 连接转发服务器配置中的 Unix socket，SSH 用户需要该 socket 的读写权限。服务端需允许本地 streamlocal 转发。远程构建还需 SFTP 读取所选执行目录。执行图的工作区所有者检查和文件锁沿用 shell 和 flock。
- Engine API 协商范围为 1.41 至 1.47，并遵守 daemon 公布的最低版本。构建目标是该 daemon 的本机平台。运行时不切换到其他 daemon。
- 发布的 Registry 凭据只向匹配的镜像仓库发送。构建记录区分本地 image ID 与推送得到的 manifest digest。推送后通过 Registry 分发接口核验。管道还记录运行标签、构建来源、源码版本及镜像平台。

## 支持范围

| 操作 | 支持内容 | 预检与限制 |
| --- | --- | --- |
| 镜像构建 | Docker Engine 经典构建器、单平台 Dockerfile、相对上下文、多阶段构建、Dockerfile 内的 ARG 默认值。普通工作区和 SFTP 工作区流式打包，支持有序的 .dockerignore 排除和重新纳入，以及 Dockerfile 专用 ignore 文件 | 平台暂未开放额外 build args、Buildx 多平台、远程缓存和会话 secret/SSH。检测到专用 frontend、mount 等语法时报告限制。daemon 必须支持所选 builder |
| 镜像标识 | 本次构建的完成事件、标签 inspect、真实 ID、平台和 Registry digest。只有日志流正常完成且身份一致才算成功 | 中断、流内错误、缺失完成事件、标签漂移均使步骤失败 |
| Compose 模型 | services、服务环境和标签、command、entrypoint、端口短格式、expose、healthcheck、restart、工作目录、用户、hostname、只读根目录、init、tty 和 stdin_open。支持变量替换、命名卷、匿名卷、tmpfs、网络别名、已有外部卷和网络 | 执行图入口继续采用更严格的现有模板规则。构建、特权、宿主机 bind、扩缩容及未实现的字段在变更容器前报告位置。每服务一个实例，多网络创建要求 API 1.44 或以上 |
| 部署顺序 | depends_on 支持启动、健康和成功结束。先检查 daemon、镜像和资源归属，准备候选容器，再逐服务切换并核验健康 | 同名的第三方容器、未登记的 Compose 项目、上次中断遗留的备份或待删除的服务需要人工核查。可通过现有容器监控只读盘点 |
| 恢复 | 保留旧容器及启动状态，失败时逆序撤销候选容器并恢复旧名称、旧实例和挂载。重复发布同一组合可复用原实例 | 外部资源和数据卷独立于容器生命周期。恢复使用独立的原 daemon 连接。恢复不完整时任务标记为需处理，记录待核查的实例。数据库等业务数据由应用自行处理回退 |

## 按历史来源重新构建镜像

在项目产物版本中打开具体镜像实例的「来源与重建」。首次从服务器上手动导入或拉取的镜像开始时，在镜像详情中选择项目、镜像产物定义，以及用于构建的仓库和版本或保留的工作区。后续可以从同一服务器镜像查看已关联的重建结果。

1. 默认检出历史记录中的完整提交。手动选择分支或 Tag 时，预览会将它解析为本次使用的 SHA。多仓库保留各自的检出路径和提交。包含生成文件的构建应选择保留了这些文件的历史工作区。
2. 核对上下文目录、相对于上下文的 Dockerfile、实际服务器平台、仓库提交和即将生成的独立标签。Git 方式还原提交树，排除检出时生成的 Git 元数据。系统按 Docker 忽略规则打包并检查静态文件引用；变量引用与构建阶段依赖由 Engine 处理。预览十分钟有效，上下文包上限为 1 GiB。
3. 确认后在任务中心查看日志。执行时重新核对服务器、工作区或固定提交，并校验即将送入 Docker Engine 的上下文字节与预览一致。基础镜像标签和联网下载的依赖仍可能变化。
4. 新产物记录实际镜像 ID、引擎返回的仓库摘要和原镜像身份。相同内容可以得到相同 ID，每次重建都有独立标签与构建记录。如需上线，从新产物选择部署执行流并单独确认。

## 回归入口

| 路径 | 主要验证 |
| --- | --- |
| docker-engine-boundary.test | 扫描 API 生产源码、worker 所用模块及两个浏览器验收夹具，阻止重新引入内置 CLI、curl 或 Python Docker 客户端。reverse 输出、归档操作提示与显式软件包安装按用途保留 |
| docker-engine.test、docker-engine-tools.test、docker-engine-recreation.test | SSH socket 转发与指纹、rootful/rootless、临时容器、日志、归档和双 daemon 恢复、私库读写及重建 |
| docker-engine-delivery.test | 本地/SFTP 上下文、排除文件、流内错误和取消。真实 daemon 构建、多服务依赖、幂等发布、失败恢复和挂载文件内容 |
| pipelines.test、pipeline-delivery.test、deployment-protection.test、flow-image-artifact.test | 内置流水线与图产物身份、镜像推送、批准与发布锁、离线发布、回滚及版本证据 |

GitHub Actions 的 Docker Engine smoke 工作流覆盖管理员态、rootless 和受限 SSH 三种运行环境。受限 SSH 测试账户强制 internal-sftp 并启用本地转发，验证时通过 Unix socket 访问 daemon，构建和发布均无法调用远程命令。

### 通过 Go 切换发布版本

在 Worker 上将 `VEYOPS_RELEASE_GO_BINARY` 设为同版本管理端 `veyops` 程序的绝对路径，可为文件与 Compose 发布及回滚启用 Go 版本切换。程序通过 Worker 已验证的 SSH 连接访问 SFTP 子系统，目标服务器须支持 OpenSSH 的 POSIX rename 扩展。发布审核、目标锁、Compose 镜像核验及切换后的健康检查沿用同一条执行流程。

切换时核对发布目录归属、候选版本目录及已确认的当前版本。切换后回读 `current`，重复切换至同一候选可直接确认成功。切换结果无法确认时保留发布锁，可在任务中心核对目标服务和当前版本后恢复。

启用同一个 Go Worker 后，文件发布的实机版本核对通过已固定主机指纹的 SFTP 复读当前链接，检查发布归属和实际版本目录。未能确认的目标记录为 `UNKNOWN`。控制面启用 `deployment-config` 时可读取已保存的逐目标版本核对报告。

执行图预览、任务登记和历史镜像重建共用发布配置标识。启用 Go 发布执行器后，项目、服务、入口、图版本、发布定义和显式设置的字段共同确定该标识。确认时在创建任务的同一事务内登记配置版本。

使用同一 `VEYOPS_RELEASE_GO_BINARY` 时，Worker 将执行图审批决定、发布前的审批范围核对、Compose 应用和发布健康检查交给 Go。审批仍在运行记录的同一事务中落库。Compose 使用目标服务器的 SSH 指纹、凭据修订及 Docker socket，通过官方 Go 客户端核对 Engine、固定镜像和实例所有者，失败后核对旧实例的恢复状态。

HTTP 探针从目标服务器访问服务，沿用目标的 DNS 和信任证书。自定义命令继续使用 Worker 已有的 SSH 会话执行与日志脱敏。只有明确的探针失败参与健康重试，连接中断或无法核对实例时保留未知状态。

### Go 镜像构建

将 Worker 的 `VEYOPS_BUILD_GO_BINARY` 设置为同版本 `veyops` 的绝对路径后，内置 Dockerfile 构建和历史镜像重建将已核验的 tar 字节流交给 Go Docker 客户端。管理端使用所选 Unix socket，目标端使用原 SSH 指纹和凭据；两端均在构建前复核 Engine ID，构建后按独立标签核对不可变镜像 ID。自定义构建命令继续由所选解释器执行。

历史镜像重建可将 `VEYOPS_REBUILD_ARGS_GO_BINARY` 指向已编译的 `veyops` 绝对路径。预览显示构建参数引用和修订差异。Worker 在调用 Engine 前重新读取同项目的非敏感变量；集合归档、参数修订变化或引用失效会中止构建。
