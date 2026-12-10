# 第 0 批 · TypeScript 迁移对照基线

固定源版本为 `pre-go-20261209`（`4757176a9e33888eb86dceee6f0e86a2789b6f1f`）。Go 切片使用同一份合成数据、同样的权限和请求来比较行为。本目录是开发与验收工具。平台启动流程、数据库 schema 和任务调度均沿用该标签的实现。[工单 #73](https://github.com/Yui100901/veyops/issues/73) · [迁移批次](../../docs/go-core-migration.md#migration-issue-register)

## 数据与回放

准备 Node 24、锁文件依赖、Chrome/Chromium、Playwright Core，及与 PostgreSQL 服务端主版本相匹配的 pg_dump、pg_restore、psql。PostgreSQL 测试账号需要在指定测试库创建和删除自己创建的 schema。CI 在两个 checkout 中分别取 PR 验收工具和冻结版本源码。迁移分支的应用代码开始变化后，本地也在新的标签 worktree 复制此次工具再运行。

```bash
git fetch origin tag pre-go-20261209
git worktree add --detach ../veyops-frozen pre-go-20261209
cp -R tools/migration-baseline ../veyops-frozen/tools/
cd ../veyops-frozen
npm ci
npm run build
capture_dir=$(mktemp -d)
npm install --prefix "$capture_dir/browser" --no-save playwright-core@1.62.1
export VEYOPS_PLAYWRIGHT_MODULE="$capture_dir/browser/node_modules/playwright-core"
# 本机可通过 VEYOPS_CHROMIUM_EXECUTABLE 指定 Chromium，否则使用 Chrome channel。
node tools/migration-baseline/run.cjs sqlite "$capture_dir/sqlite"
# 设置 VEYOPS_TEST_POSTGRES_URL 指向可创建 schema 的测试库，随后运行
node tools/migration-baseline/run.cjs postgres "$capture_dir/postgres"
```

1. 程序核对标签提交和应用输入，拒绝覆盖已有输出目录。每种数据库生成独立的合成管理员、只读账号、凭据、主机引用、项目、服务、发布图 v1 与已修改草稿、终态任务、日志及带校验和的文件产物。源库与备份保存在输出目录的 `source/`、`backup/`，PostgreSQL dump 记录其非默认 schema 名。
2. 使用冻结应用自带的备份和恢复 CLI，将同一份备份恢复两次。SQLite 每次进入不同的空文件。PostgreSQL 每次只重建本次随机分配的 schema，并在退出时清理。两个独立应用进程分别启动 HTTP，验证数据、真实 Cookie 及角色权限。生成的 `fixture-key` 和 `fixture-password` 只用于该次合成环境。保留备份供 Go 复用时一并在本地保管这两个文件。
3. `first.json` 和 `second.json` 必须逐字节相同，且与仓库内的 `expected.json` 相同。任务 SSE 先读到中文日志并断开，再带上实际 `Last-Event-ID` 重连。Webhook 使用保留空格的原文签名；完全重放得到同一事件，等价 JSON 重新序列化后验证为 401。另对照 400、匿名 401、只读角色 403、草稿冲突 409 的响应体。
4. 第一次恢复后，Chromium 从登录表单进入项目发布、草稿编辑、任务中心与历史任务日志，读取真实 API。浏览器记录只保留方法、路径及状态码。输出目录中的 `browser.json` 和 `performance.json` 是本次结果。备份字节、随机密钥、Cookie、数据库连接串、机器计时不参与业务结果比较。
5. 基准维护者需要重新录制时在隔离目录显式设置 `VEYOPS_BASELINE_RECORD=1`。该模式仍比较两次实际恢复，跳过与仓库旧快照的对照。审核差异后才更换 `expected.json` 或 `inventory.tsv`。CI 始终使用普通对照模式。

## 入口、写入与单一执行方

- [入口快照](./inventory.tsv) 的 `route` 行包含 HTTP 方法、路径、角色/公开类别、成功状态、传输形式、控制器源码、输入参数和 TS 返回类型摘要。先读取运行中的 Nest 元数据，再与 Express 实际挂载的方法和路径集合双向比较。角色字段是路由级门槛，资源范围、首次改密约束等检查仍在 guard 和服务内。返回类型摘要可能含 TS 的省略号，详情见同一行的源码方法。React 的真实结果和错误信封在 [HTTP 回放样例](./expected.json)。
- `handler` 行来自完成初始化的真实任务注册表，通过代码中注册位置定位唯一处理器。`timer` 行列出模块中的周期循环和任务心跳，两种图 pump 另外检查其运行时注册。`unmounted-controller` 行表示源码存在、生产 AppModule 未挂载的控制器。覆盖清单将 36 个模块逐一映射到现有测试，运行时会检查目录集合与测试文件。[模块到测试的索引](./modules.json)
- `table-write` 行按业务模块中每个 Kysely 写入点列出表、源文件和操作。通过 TS 类型展开动态表名。每张表另有唯一迁移责任域；跨域事务和共享表的所有入口要一起交接。数据库启动阶段的 DDL 由 DatabaseService/Migrator 持有，备份 CLI 直接操作的数据库文件、恢复及 pg_dump/pg_restore 由平台备份负责。[业务表写入归属](./write-owners.tsv)

| 当前所有者或入口 | 写入或外部动作 | Go 切换时核查 |
|---|---|---|
| TaskWorkerService | claim、heartbeat、finalize、过期回收、日志和产物清理，驱动图推进、触发和运维计划 | SQLite 实例只有一个领取者；停领后核对已发送动作。过期执行转 NEEDS_ATTENTION，处理目标、步骤、通知和图中的对应记录。 |
| GraphTriggersService / GraphRunnerService | 图 Webhook、定时、仓库轮询和上游事件分别入账，两个 pump 创建运行或推进已完成任务 | 使用发布版本、事件键及运行游标去重，Worker 重启后核对执行权。 |
| PipelinesService 和各任务 handler | PIPELINE、GRAPH_MODULE 接图节点，COMMAND、OPERATION_PLAN 走主机目标与 SSH，CONFIG_FILE 分发并恢复文件 | API 冻结目标和提交意图，领取任务的一方执行外部动作；核对目标回执后再调整所有者。 |
| Docker 任务与容器重建服务 | IMAGE_OPERATION、IMAGE_REBUILD、DOCKER_FLEET、APP_TRANSFER 按登记步骤操作 Engine/Registry。容器重建 execute/recover 还可从独立 API 路径发起 | 同时移交 API 和任务入口。核对目标 daemon、资源 ID、阶段和恢复记录。 |
| ServiceProtectionScheduler、SERVICE_PROTECTION | 到期计划产生业务数据库备份或验证任务 | 核对每次备份的任务、拷贝与清理记录。平台自身的备份和恢复使用不同入口。 |
| ExternalJobs、通知、后台采样服务 | 外部心跳归档和漏跑，通知邮件投递，主机监控、服务日志、观察、运行时发现和主动地址探测 | 逐个移交消费游标、去重键及采集槽。多人订阅日志共享已有采集。 |
| ConfigurationSchedulerService、ConfigFilesService | 主机基线比较、到期检查、预览过期清理 | 同时核对调度循环与运行中的检查心跳；清理配置预览的计时器单独移交。 |
| 历史 pipeline 控制器 | 旧 Gitea Webhook、旧规则设置、旧流水线控制器可以在专用测试夹具中装配。生产图使用 graph-webhooks 和当前图触发器 | 按 `unmounted-controller` 保持现网可达性。共享 PIPELINE handler、历史版本读取与现行图执行仍须迁移。 |
| 启动与离线管理 | 数据库迁移、创建初始身份、读取初始 AI 配置，平台备份和恢复 | 旁路读实例须抑制启动副作用。回退时核对 schema、主密钥、备份清单和在途作业。 |

## 性能口径

在已预热的已认证项目门户上，4 个消费者各完成 25 次 HTTP 请求，记录吞吐、端到端 p95、每次响应结束后观测到的进程 RSS 峰值、HTTP 连接峰值及结束后的数据库连接数。PostgreSQL 用本次实例独有的 application_name 查询 pg_stat_activity，SQLite 使用当前适配器持有的一个连接。另向真实队列连续提交 6 个仅操作本地回执的合成任务，启动原 Worker，通过 createdAt、startedAt 计算排队毫秒数。队列结果包含其定时轮询间隔。

数据集为 1 个项目、1 个服务和 1 个历史任务。这个小样本用于捕捉控制面回归。多主机远程构建、镜像传输、长时间 RSS 与生产容量由后续批次按迁移方案单独测量。复测时使用相同机器、Node、数据库版本和并发度，保存每轮完整 JSON。[本次实测](./evidence.md)
