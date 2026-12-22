# 模块边界与装配

## 重建与核对

从仓库根目录运行 `go run ./tools/modules`。需要 go.mod 指定的 Go 工具链和 Go 依赖，无须数据库、Node 或运行中服务。命令枚举独立主机实际注册的读写路由，重建[依赖图](module-map.md)、[路由归属](../internal/modules/routes.tsv)及[跨模块访问清单](../tools/modules/edges.tsv)。再运行一次应无差异。

- [产品定义](../internal/modules/manifest.go)中的必需依赖必须同时具备。可选依赖仅补充其提供的能力。例如只装监控及其必需项时，采样仍运行，项目关联和通知渠道标示缺失。
- [绑定表](../internal/modules/entries.txt)将旧迁移域、开关、任务、定时器、订阅、界面、AI 工具和表映射到产品模块。开关仅标注旧实现来源。一个旧开关可以提供多个产品的入口。路由表逐行给出产品、HTTP 方法与路径、旧实现，可从历史版本反查。
- [90e8a404 的快照](../tools/modules/standalone-v1.txt)冻结 478 个入口以及当时可领取的任务、扫描器。旧 PIPELINE 记录只用于交接诊断。`tools/migration-baseline` 和 `node tools/go-wave7/route-ownership.cjs 输出路径` 仍可独立核验，后者需构建后设置 `VEYOPS_BINARY`。
- 每次变更运行 `go test ./internal/modules ./tools/modules` 和 `go run ./tools/modules -check`。必需依赖循环、未知名称、未登记的任务或定时器、同方法同形路由重复、未归属表、基线缺失直接失败。CI 用只读方式比对清单。新增的内部 import 或跨域读写连同位置和次数出现在差异中，先评估接口归属，再提交经审查的变化。

## 从入口追溯数据

| 操作 | 入口 | 处理与存储 |
| --- | --- | --- |
| 节点动作 | POST /api/v1/node-actions/execute | actions 复核预览，写 node_action_targets。core 持有 tasks，Worker 处理 NODE_ACTION。回执写 node_receipt_evidence |
| 发布审批 | POST /api/v1/access/approvals/{id}/decision | delivery 的 release_approval.go 复核职责分离。审批记录由 system_settings 中的独立键保存，执行经过 flows 的运行快照与 GRAPH_MODULE 队列 |
| 服务采样 | GET /api/v1/service-monitors | monitor 的 SampleServices 读取服务与位置，写 service_monitor_observations 和 service_monitor_events。日志由 logs 的 CollectDueServiceLogs 独立处理 |

## 现有耦合的处理

清单记录 Go 包导入以及静态 SQL 字符串能识别的跨域查询和变更。每行列出文件与函数、使用方、表、负责人、计划替代接口及迁移阶段。Query 表示负责人提供的只读投影，Command 表示由负责人在同一事务内校验和写入。尚未拆包的 control 和 taskworker 按文件的领域前缀区分。保留跨表事务、共用队列、租约及审计的原子性。动态拼接表名、视图内部写入及跨进程调用仍需代码审查和实际权限测试。

先把资源解析与授权改为受控查询，再隔离协议、数据采集和图步骤。交付专属逻辑随步骤提供方迁移，服务与项目改为可选关联。最后阶段对账历史迁移与共用存储。扩展协议只注册已实现的驱动，新增步骤需同时登记编译、画布与运行约束。

## 选择启动模块

新安装可用[五套预设与可编辑安装清单](install-modules.md)自动解析依赖，或按以下方式使用显式列表。

不需要项目、构建或执行链时，参见[独立服务监控](monitor-only.md)的最小组合、只读权限与复验步骤。

独立 Go 服务读取 `VEYOPS_MODULES`。留空或 `*` 使用本版本默认全量组合。显式列表使用英文逗号，须包含 core、access 及所有直接和间接必需模块。名称未知、重复或依赖不全时进程拒绝启动。旧 `GO_CONTROL_MODULES` 和 `GO_READ_ROUTES` 只用于迁移代理，不能改变独立模式。迁移代理拒绝产品组合参数，以免把已关闭的 API 回送给旧服务。

以下是从独立测试库启用监控的示例。先按[安装说明](go-install.md)配置数据库与主密钥，离线完成迁移。

```sh
export VEYOPS_MODULES=core,access,credentials,resources,nodes,servers,monitor
./veyops check-standalone
./veyops serve --standalone
```

登录后访问 `GET /api/v1/modules`。响应 data 中 enabled 为模块 ID，capabilities 为所提供的能力，missingOptional 列出可选缺口，navigation 是候选导航。timers、subscriptions、taskTypes 分别表示启用的调度、订阅和任务类型。该接口不授予访问权限。用户角色、指定范围、生产保护、AI 策略和具体资源授权仍逐层校验。使用 `GET /readyz/worker` 确认内嵌 Worker 已获得队列所有权，使用 `GET /api/v1/health` 验证 HTTP 服务。

切换前排空当前任务。在显式精简组合下，启动与离线预检均检查未来任务、审批等待、运行中任务和未完成的图。遇到阻塞时恢复原组合，按报告的 ID 查看、完成、取消或人工核实，再重试预检。不要删除队列行或人工改写租约。未启用模块不会被迁移代理、全局搜索或 AI 工具自动重新开启。

## 复现启动边界验收

准备 Node.js 24、npm 依赖以及专用 PostgreSQL 测试实例，设置 `VEYOPS_TEST_POSTGRES_URL`。账号须能创建和删除临时库。不要使用业务库。下列命令验证两次启动、禁用后直接请求、采样、AI 工具、队列交接及还原全量默认值。

```sh
go test -race -count=1 ./internal/control ./internal/bootstrap ./internal/taskworker \
  -run '^Test(Product.*|SchedulerStartupAndShadow|StandaloneHandoff|TaskHandoff|AccessBoundaries|RecoveryFollowsEnabledTaskTypes)$'
export VEYOPS_BINARY="$(mktemp -d)/veyops"
go build -o "$VEYOPS_BINARY" ./cmd/veyops
node tools/platform/selection.cjs
```
