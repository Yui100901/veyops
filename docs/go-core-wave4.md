# 第四批 Go 迁移

这些开关可加入现有的 `GO_CONTROL_MODULES`，共享同一数据库和 API 地址。未启用的路由沿用原处理器。

| 开关 | Go 接入点 | 仍由 Nest 提供 |
| --- | --- | --- |
| `operation-schedules` | 普通运维方案的到期扫描、漏跑记录、人工确认超时、目标和凭据复核及事务入队 | 计划编辑与人工确认，以及画布方案的编译和到期触发 |
| `external-jobs` | 时区预览、作业管理、令牌轮换、公开回执、迟报归属、周期订阅与漏报恢复通知 | 通知列表呈现 |
| `inspection-history` | 配置基线清单、盘点历史与报告 | SSH 采集、跨主机诊断、计划和导出 |
| `monitor-snapshots` | 现场快照列表及详情，过期采样显示中断 | 主机采样、容量归因与发起快照 |
| `service-log-views` | 项目和独立服务的日志查询、分页及 SSE，读取已有采集记录 | SSH 采集、运行服务发现和下线影响预览 |
| `maintenance-windows` | 覆盖范围预览、修订校验、冻结主机清单、创建、查询和提前结束 | 维护影响预览、事件归并与交接 |
| `notification-inbox` | 五类站内通知的未读数、逐条和全部已读，按用户与资源可见性过滤 | 通知列表、邮件配置及投递 |

后台任务需在承载 Worker 的进程配置 `TASK_EXECUTOR=go` 和对应开关。Go 宿主与 Nest 侧车使用相同环境配置。普通计划由 Go 领取时，侧车只扫描画布计划。SQLite 使用现有 Worker 所有权，数据库事务按计划、修订及到期时隙复核，任务和时隙记录一起提交。回切时先停止旧 Worker，再用目标配置启动并沿用原库；已入队任务及历史继续保留。

`go test ./internal/control ./internal/schedule ./internal/taskworker ./internal/tasklog` 覆盖同一时隙并发领取、夏令时、目标变化、外部回执重送、日志翻页和维护范围确认。Worker 子进程在领取后、记录步骤后和收到目标回执后分别被强制结束，接替进程从持久记录恢复。设置 `VEYOPS_TEST_POSTGRES_URL` 后同一组数据库测试也会在 PostgreSQL 独立 schema 上运行。
