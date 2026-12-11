# 执行图草稿、模板与预览（#99）

在 `GO_CONTROL_MODULES` 中加入 `execution-graphs`，并配置同数据库的 `TS_UPSTREAM`。编辑器继续使用原有项目执行图 URL。

| 操作 | 本次实现 |
| --- | --- |
| 草稿读写 | Go 读取项目草稿和版本，保存时重建节点投影，重新授权并在短事务中锁住项目、核对修订、写入审计。并发修改返回 HTTP 409 和 `error.details.currentRevision`。仅移动节点时同步已发布版本的坐标。 |
| 模板 | Go 展开最小及完整构建部署模板。每个模板都有构建并部署、仅构建、仅部署三个入口；完整模板增加检查与测试和发布后验证。源码、工作目录、镜像和目录产物配置随所属节点保存。 |
| 编译 | `internal/graphdraft` 依据每个开始/结束配对及固定选线计算路径，区分其他入口拥有的分支与无主的死路，检查环和条件出口。忽略客户端提交的 flows。草稿允许未完成的路径，发布前执行严格检查。 |
| 版本、发布与恢复 | Go 负责版本列表、详情、普通发布和历史版本恢复事务，在项目锁内校验引用并落库。配置了触发器的项目沿用现有发布事务，以便规则和版本一起生效。首次配置向导和旧草稿复核继续使用原服务。 |
| 目标预览 | Go 为每批最多并行核验四台服务器，每台限时 20 秒。流式进度按完成上报，最终结果和摘要按服务器 ID 排序。部分失败保留已通过目标，整批执行仍需有效的确认摘要。 |
| 运行历史与发布批次（#103） | Go 提供项目运行历史和多机发布批次查询。历史按时间和 ID 倒序，每页最多 100 条。批次按服务器、尝试次数展示运行状态、源码提交、输入来源和登记的产物。 |
| 当前共用逻辑 | 字段 DTO 校验和脱敏检查在共享服务中执行。运行时具体工作目录、凭据和历史产物由现有执行计划解析器解析。预览在同一批内共享已发布图及 Git 快照，实际入队时复核版本、目标和配置摘要。 |

运行 `go test ./internal/graphdraft ./internal/control` 验证 Go 实现。两个模板的固定样例来自 TypeScript 编译器。构建 Go 网关和 TypeScript API 后，设置 `VEYOPS_TEST_GRAPH_GATEWAY` 为 Go 可执行文件的绝对路径，执行 `node --test --test-concurrency=1 apps/api/dist/tests/graph-execution-plan.test.js apps/api/dist/tests/target-batch-preview.test.js`。设置 `VEYOPS_TEST_POSTGRES_URL` 可同时运行 PostgreSQL 场景。
