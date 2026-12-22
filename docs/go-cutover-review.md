# Go 独立运行审查与验收

## 交付范围

默认容器和 Linux 安装包由一个 Go 进程提供 HTTP、React 静态文件、任务执行和调度。默认 SQLite，可连接外部 PostgreSQL。只有启用可选模型适配器时才需要 Node。安装包不包含 Nest API。开发对照、历史安装回退和迁移测试继续保留旧版源码与 Compose 文件。独立 Worker 的评估与交付另见 [#108](https://github.com/Yui100901/veyops/issues/108)。

本次审查以冻结的 [4757176](https://github.com/Yui100901/veyops/commit/4757176a9e33888eb86dceee6f0e86a2789b6f1f) 为回退版本。[安装及逐步切回](go-install.md)覆盖空库、已有安装、离线维护、主密钥、数据目录和正在执行的任务。本页记录仓库级检查。切换实际实例前仍需对该实例的备份、外部写入和在途作业逐一核对。

## 路由、写入和任务归属

在同一提交构建 Nest 对照应用与 Go 二进制，然后运行以下检查。

```sh
npm ci
npm run build
mkdir -p artifacts
CGO_ENABLED=0 go build -o artifacts/veyops ./cmd/veyops
VEYOPS_BINARY="$PWD/artifacts/veyops" node tools/go-wave7/route-ownership.cjs artifacts/route-ownership.json
```

清单合并了 374 条冻结路由和 16 条后续新增入口。当前 Nest 运行时挂载 385 条，Go 注册 390 条，合并去重后没有仅由 Nest 注册的路由。报告中的 `moduleFixtures` 对应 [36 个模块](../tools/migration-baseline/modules.json)。`baselineOwnership` 按模块关联原控制器、写表位置、计时器、任务与[表责任域](../tools/migration-baseline/write-owners.tsv)。其中 builds 提供构建辅助能力，没有独立基线路由。注册检查和关闭 Nest 后的运行测试分别执行。

| 范围 | 独立模式的执行方及约束 | 验收入口 |
| --- | --- | --- |
| 身份、权限、项目、仓库、服务、凭据、门户 | Go 复核当前会话、角色、项目范围与凭据版本。写入和审计共用事务 | TestAccessBoundaries、角色与浏览器对照、Git repository sources |
| COMMAND、OPERATION_PLAN、CONFIG_FILE | 内嵌 Worker 领取目标任务，执行前复核资源绑定。运维画布和定时槽使用同一确认与防重逻辑 | TestNativeOperationPlanCanvas、TestFencingAndRecovery、OpenSSH 双机分发恢复 |
| GRAPH_MODULE | Go 编译 FLOW_V2、冻结目标和输入、推进分支汇合、审批及取消。工作区、路径和镜像经身份及摘要核验后登记 | TestGraphPathRun、TestGraphGitCheckout、TestGraphTargetBatches、TestGraphServiceSourceReview |
| APP_TRANSFER、SERVICE_PROTECTION | Go 执行应用备份、迁移恢复、PostgreSQL 物理备份、独立演练与清理。远端仍需部署说明中列出的操作系统工具 | TestNativeAppMedia、TestApplicationBackup、TestProtectionWorker、Docker Engine smoke |
| DOCKER_FLEET、IMAGE_OPERATION、IMAGE_REBUILD | Go 通过 SSH 和 Docker SDK 读取目标、同步镜像、迁移、重建及核查回执。旧网关的同步预览与确认由同一个旧执行端负责 | TestFleetPreviewWorker、双 daemon、私有 Registry、历史标签覆盖 |
| PIPELINE | 仅保留旧记录查询与回退。现行发布通过执行图受理。旧版未结束的流水线由原执行器排空，交接检查列出不兼容实例 | TestStandaloneHandoff、TestTaskHandoff、TestGraphHandoff |
| AI | Go 保存会话、连续回执、工具审批、权限与故障处置。可选 Node 子进程使用 stdio v2，停用后人工入口独立工作 | TestAgentFlowApproval、TestAgentRepair、TestAgentHostApprovals、TestAgentImageTransferRevocation、TestSourceProposalApproval、浏览器断线恢复 |

启动装配见 [config.go](../internal/bootstrap/config.go) 和 [handoff.go](../internal/bootstrap/handoff.go)。地址、主机配置和服务观测由 Go 定时采样。监控、运行时发现、服务日志、邮件、外部任务、运维计划、服务保护、触发器、图推进、失败诊断、过期预览、配置文件、工作区和日志清理由同一宿主调度。旧 TS 的 hooks、triggers 和 PIPELINE 不再生成新发布。SQLite 整实例切换，禁止新旧 Worker 同时领取。PostgreSQL 若仍在分域验证，双方须同时限制领取、续租、回收与调度范围。

## 已复核的故障边界

- 预览流发送前单独复核操作者，不修改并发目标使用的快照。凭据更新、服务归属变化、目标身份变化及旧审批均需重新预览。
- AI 跨机镜像迁移和导出在归档完成后、目标写入前重新核准授权。删除镜像时在持有引用锁的事务中复核，撤权后中止后续写入。
- 离线备份从数据库快照列出已登记的加密应用迁移包，检查包头和大小，跳过临时解密目录。含应用包的新备份只能由相容的 Go 版本在空目录和新库上离线恢复。旧版回退仅使用升级前的独立副本。早期版本的升级及旧备份缺少应用包时的处理见[安装说明](go-install.md)和[备份说明](BACKUP.md)。
- 开始节点按顺序合并变量集、仓库文件和变量。敏感值只保留引用或来源，在发送命令前解析，禁止把明文写入任务快照和 SSH 参数。仓库文件只允许人工运行。旧触发器启用标记不能代替自动执行授权。
- 任务在远端已接收、平台尚未收到完成回执时中断，需要核对远端。分支、PR、镜像、容器替换和发布结果不明时，重复确认不能直接重发。保留任务、审批及审计记录用于对账。
- 旧 PENDING 触发事件和到期且无法领取的旧任务阻止启动。离线 `check-standalone` 还检查未来任务、人工审批、外部租约、旧活动图和缺少授权的启用规则。先在旧端暂停对应规则，切换后由管理员预检并重新启用。
- 安装演练使用新目录和独立数据库。双库验收覆盖恢复、连续重启、原会话与新凭据回读、强制停止后旧 Worker 接管以及重复确认。生产数据库、服务器和实际部署均不在仓库测试范围内。

## 验收证据

本机复测时用独立的测试库。运行 `npm test` 前确认 `git`、`tar` 和 `openssl` 在当前终端的 `PATH` 中，TLS 用例会用 OpenSSL 签发临时证书。Windows 可将 Git for Windows 的 `usr\bin` 追加到 `PATH` 末尾，保留系统自带的 `tar.exe` 处理盘符路径。设置 `VEYOPS_TEST_POSTGRES_URL` 后，按[数据库配置](go-install.md)核对 `pg_dump --version`、`pg_restore --version` 和测试库主版本。

[最终切换工作流](../.github/workflows/go-cutover.yml)在 migration/go-core 向 main 提交时对同一修订复跑 Go、Docker Engine、Git 和负载对照。检查本次运行的全部任务与附件，尤其是具名双库测试、真实 OpenSSH、rootful 和 rootless Engine、双 daemon、Registry、受限磁盘、浏览器和安装包恢复。普通 Go 测试会跳过缺少专用资源的用例，相关专项任务单独建立环境并核查结果。切换前还应查看性能报告中的 `needsReview`。

[集成期间的双库三轮对照](https://github.com/Yui100901/veyops/actions/runs/48988851751)使用 1、10、50 个主机登记与 1、20、100 个日志订阅者。下表给出端到端 p95 的三轮中位数，单位为毫秒。每格依次为 Go 和 TS。

| 数据库 | 1 个目标 | 10 个目标 | 50 个目标 | 100 个订阅者 |
| --- | ---: | ---: | ---: | ---: |
| SQLite | 87 / 518 | 262 / 990 | 1015 / 1391 | 998.213 / 992.241 |
| PostgreSQL | 95 / 512 | 275 / 997 | 1091 / 1334 | 997.358 / 990.913 |

本轮 12 组端到端及日志对照均未超过 10% 回退门槛。主机登记共享回环 SSH 地址，排队时间缩短对总体结果有贡献。领取后的执行时间与排队时间在原始报告中分列。最终合并以最新提交的报告为准，实际多机网络仍须按部署环境测量。

## 使用限制

- 现行执行链用 SHELL 和 CHECK 表达部署、回滚和校验。旧版受管发布节点不能直接重新发布。既有图按冻结版本核查后交接。
- AI 会话发起执行流时要求固定单台目标并经本人审批。多目标发布从项目执行图操作。可选模型进程与平台同机，前端通过已有消息和回执恢复会话，不提供逐字 SSE。详见 [AI 权限与操作](go-agent-chat.md)。
- Git 分支和 PR 的写入用本机 Smart HTTP 与 Gitea 测试服务验证。涉及真实仓库和生产环境时，还需按实际部署核对供应商权限与网络设置。
