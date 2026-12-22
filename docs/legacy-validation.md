# 旧版验证与退出清单

本表以 #494 合入前后的执行路径为界。执行 `node tools/compatibility/inventory.cjs --check` 可比对文件、Go 测试、默认工作区和 CI。兼容层保留原断言，不将相关的 Go 用例等同于逐条替代。具体修订、执行记录和未覆盖范围见 [#483](https://github.com/Yui100901/veyops/issues/483) 和 [#485](https://github.com/Yui100901/veyops/issues/485)。

## 入口迁移

| 旧入口 | 默认入口 | 保留范围 |
| --- | --- | --- |
| `npm run dev` 同时启动 Nest 与 Vite | 同一命令启动 Go 内置 Worker 与 Vite | API 代理依据 HOST 和 PORT，旧执行端配置冲突时拒绝启动 |
| `npm run build` 编译全部 TS 工作区 | 同一命令产出 `artifacts/veyops`、React 和可选 Agent | 旧 API 离开根工作区和根依赖锁 |
| `npm run db:migrate` 使用 Kysely | Go `migrate` 识别冻结账本和已知 Goose 结构 | 早期库只在升级前隔离副本运行冻结迁移 |
| `npm start` 启动 Nest | `serve --standalone` | 移除 `start:worker` 和旧热重载入口。只保留一个 Go 实例 |
| `npm test` 运行历史 API 套件 | 构建、React 结果校验、模块边界、Go 全包 | `npm run compat:test` 和 catalog 作业保留所有旧测试 |
| 根 `lint` 和 `format` 覆盖所有应用 | React 和 Agent | 旧代码用 `npm run compat:lint` |
| 旧 Worker 在 Go 租约到期后接管 | Go 被 SIGKILL 后由下个 Go 实例接管并再启动 | 只在升级前独立副本验证旧端，已发未明保持待核实 |
| 同一库两种实现对比压力 | 两个不同目录、数据库、会话，先后派发 | 日志 1/20/100 订阅，SSH 1/10/50 目标，均预热后测三轮 |

### 从干净检出复验

默认开发与生产入口见 [README](../README.md)。下列命令以 Linux 和 Node 24 为例。使用临时 PostgreSQL 16 集群、匹配的客户端、Chromium、Go 1.27，测试角色可新建数据库。脚本只对自己创建的临时库执行删除。不要将业务库传给测试，不要加载生产配置。可选实机变量只在有权限的专用环境中设置。

```sh
npm ci
export VEYOPS_TEST_POSTGRES_URL=postgres://postgres:fixture@127.0.0.1:5432/postgres
export VEYOPS_CHROMIUM_EXECUTABLE=/usr/bin/chromium
npm run lint
node tools/compatibility/inventory.cjs --check
npm test
export VEYOPS_BINARY="$PWD/artifacts/veyops"
node tools/platform/native-start.cjs
npm run test:browser
node tools/platform/git-sources.cjs
for db in sqlite postgres; do node tools/go-wave7/worker-handoff.cjs "$db"; done
bash tools/go-wave7/container-install.sh
```

兼容作业使用不同检出目录或以下子 shell，避免遗留 NODE_PATH 干扰默认验证。旧 API、Worker 和 Kysely 只用于合成测试或历史恢复。安装旧依赖时，若无法下载 SQLite 预编译包，需要本地 C++ 编译器、make 和 Python。只测兼容 API 时也要先构建当前 Web 和 Agent。

```sh
(
  set -e
  npm run compat:build
  export NODE_PATH="$PWD/apps/api/node_modules"
  npm run compat:lint
  node tools/node-management/test-database.cjs npm run compat:test
  node tools/platform/legacy-guard.cjs
  node tools/go-wave7/route-ownership.cjs /tmp/veyops-routes.json
  for db in sqlite postgres; do
    node tools/go-wave3/commands.cjs "$db" --host-load-report "artifacts/hosts-$db.json"
    node tools/go-wave3/commands.cjs "$db" --log-subscriber-report "artifacts/logs-$db.json"
  done
)
```

旧库镜像只使用独立的 `VEYOPS_COMPAT_ENCRYPTION_KEY`、`VEYOPS_COMPAT_ADMIN_PASSWORD`、`VEYOPS_COMPAT_DATABASE_CLIENT`、`VEYOPS_COMPAT_DATABASE_URL` 和 `compat-data` 卷，默认本机 3300 端口。仅在空测试目录可运行 `docker compose -f docker-compose.nest.yml up -d --build --wait`。旧 API 关闭内置 Worker。需要原始独立 Worker 的测试显式选择 `--profile compat-worker`，通过日志 `veyops Worker ready` 验证。运行历史 Linux 交付脚本时，先从指定修订用 `Dockerfile.nest` 构建带 `org.opencontainers.image.revision` 标签的专用测试镜像，不使用默认 Go 镜像。

**冻结恢复**用 `pre-go-20261209` 指向的 `4757176a9e33888eb86dceee6f0e86a2789b6f1f` 和固定摘要。在隔离目录执行 [replay 作业](../.github/workflows/go-migration-baseline.yml)，复制录制工具，不修改冻结源码、依赖锁、摘要或数据库。`restart-install.cjs` 从原快照生成两份独立副本。Go 在一份上升级、核对旧会话与凭据用途、写入新记录、再启动两次。停掉 Go 后旧程序只访问另一份升级前副本，验证旧会话仍存在、Go 写入不存在。切换前另行对账。诊断工具 `check-standalone` 不启动派发。`legacy-guard.cjs` 的负向测试只针对已停机、没有排队任务的临时库。

## 执行者与共享脚本

- 原生和共享项继续维护。共享脚本只接收测试注入的服务或离线输入。`serve` 的网关分支只供隔离对照，日常启动始终传 `--standalone`。
- 对照、旧库和 Docker 项保留到等价的业务断言在两种数据库及所需的专用引擎通过，并经复核确认原案例可移除。旧执行器仅能操作未交给 Go 的旧库。仅为比较保留的反向代理不得在生产启动。
- 基线项在支持相应旧版升级期间保留。防护项在旧实现全部退出后仍要保留旧库识别、拒绝误用和离线恢复验证。
- CI 的 `native` 和 `inventory` 检查所有主分支 PR。`catalog` 运行全部旧测试及 Git 来源浏览器，`engine` 另外执行专用 Docker、SSH、重建和私库测试。`compare`、`replay`、`failover` 按变更范围执行。`go-cutover` 的分支条件跳过、非实验室环境的条件跳过、修改后的重跑均与已通过项分列。

| 文件 | 去向 | 使用者及目的 |
| --- | --- | --- |
| `.github/workflows/ai-models.yml` | 原生 | Agent 独立开关与故障转移 |
| `.github/workflows/docker-engine-smoke.yml` | Docker | 先跑纯 Go 引擎验证，再保留旧引擎和 SSH 断言 |
| `.github/workflows/git-sources.yml` | 对照 | 保留全量旧回归、原 Git 页面和拒绝旧端测试 |
| `.github/workflows/go-core.yml` | 对照 | 按需执行的全套旧迁移对照 |
| `.github/workflows/go-cutover.yml` | 对照 | 历史迁移分支或手工联合运行，不作日常 PR 结果 |
| `.github/workflows/go-log-subscriber-load.yml` | 对照 | 两套独立临时库的性能对照 |
| `.github/workflows/go-migration-baseline.yml` | 基线 | 只在指定冻结版本录制，另由当前 Go 接管副本 |
| `.github/workflows/go-native.yml` | 原生 | 默认 PR 的 Go 双库、前端和浏览器验收 |
| `.github/workflows/module-map.yml` | 原生 | 所有 PR 的路由与模块归属 |
| `.github/workflows/platform-recovery.yml` | 防护 | 单独构建旧版测试依赖，验证双库接管保护和门户交付状态 |
| `Dockerfile.nest` | 旧库 | 隔离旧依赖和测试入口 |
| `Dockerfile` | 原生 | 只复制 Go、React 和可选 Agent |
| `apps/api/package.json` | 对照 | 独立锁和测试命令，无默认启动入口 |
| `apps/api/src/core/database/database.service.ts` | 防护 | 两种所有权模式先检查节点表 |
| `apps/api/src/main.ts` | 防护 | 旧 API 只为旧库夹具及拒绝测试保留 |
| `apps/api/src/worker.ts` | 防护 | 旧 Worker 只为旧库夹具及拒绝测试保留 |
| `docker-compose.nest.yml` | 旧库 | 独立配置、命名卷和按需兼容 Worker |
| `docker-compose.yml` | 原生 | 单服务、内嵌 Worker |
| `package.json` | 原生 | 仅通过 compat 前缀调用旧套件 |
| `tools/acceptance/batch-outcomes.test.mjs` | 原生 | 默认测试，直接执行 React 使用的终态函数 |
| `tools/acceptance/check-graph-presets.cjs` | 对照 | 逐字段比对旧预设和 Go 模板 |
| `tools/acceptance/config-file-distribution-browser.cjs` | 对照 | 配置下发与回退，可选 Go Worker |
| `tools/acceptance/engine-delivery-ssh.sh` | Docker | 隔离 SSH 目标和测试 Engine，调用 Go 发布入口 |
| `tools/acceptance/first-release-browser.cjs` | 对照 | 首次发布浏览器夹具 |
| `tools/acceptance/fleet-sampling.cjs` | 对照 | Docker 采样与队列 |
| `tools/acceptance/flow-feedback-live.cjs` | 原生 | Go 流程权限与反馈 |
| `tools/acceptance/git-sources-browser.cjs` | 共享 | 接受 Go 或旧套件注入的 Git 场景 |
| `tools/acceptance/monitor-event-browser.cjs` | 旧库 | 仅旧版监控事件消费 |
| `tools/acceptance/mount-capacity-browser.cjs` | 旧库 | 旧版挂载告警植入 |
| `tools/acceptance/p1-delivery.cjs` | 旧库 | 历史流水线、应用包和 Worker 中断 |
| `tools/acceptance/p1-linux.sh` | 旧库 | 仅配合指定修订的独立 Nest 镜像和临时网络 |
| `tools/acceptance/p1-recovery.cjs` | 旧库 | 旧备份还原后验证 |
| `tools/acceptance/p1-shared-delivery.cjs` | 旧库 | 与 p1-delivery 共用的交付步骤 |
| `tools/acceptance/p2-contract.cjs` | 旧库 | 历史交付契约及模拟依赖 |
| `tools/acceptance/project-catalog-performance.cjs` | 对照 | 项目目录数据及性能基线 |
| `tools/acceptance/recreation-crash.cjs` | Docker | Go 进程和引擎真实中断 |
| `tools/acceptance/service-address-probes-browser.cjs` | 对照 | 地址探测与控件 |
| `tools/acceptance/service-portal-browser.cjs` | 对照 | 入口权限与历史数据 |
| `tools/acceptance/service-postgres-recovery.cjs` | 旧库 | PostgreSQL 物理恢复夹具 |
| `tools/acceptance/service-protection-browser.cjs` | 旧库 | 保护规则与手工驱动旧 Worker |
| `tools/acceptance/service-version-checks-browser.cjs` | 旧库 | 版本观测和 SSH 夹具 |
| `tools/acceptance/target-batch-preview.cjs` | 对照 | 批次预览与旧夹具 |
| `tools/acceptance/web-fixture.cjs` | 共享 | 内存构建组件和 Chromium 驱动，无 API |
| `tools/acceptance/work-directory-live.cjs` | 对照 | 工作区可用性与权限 |
| `tools/go-wave1/agent-contract.cjs` | 共享 | 可选 Agent 协议 |
| `tools/go-wave1/fixtures.cjs` | 对照 | 历史数据和 HTTP 断言 |
| `tools/go-wave1/parity.cjs` | 对照 | 旧路由与 Go 接管比较 |
| `tools/go-wave2/backup-recovery.cjs` | 对照 | 恢复后账号读取 |
| `tools/go-wave2/backup.cjs` | 基线 | 历史备份格式、原始备份和失败路径 |
| `tools/go-wave2/historical-credential.cjs` | 对照 | 历史凭据使用记录 |
| `tools/go-wave2/project-resources.cjs` | 对照 | 模板场景与项目资源 |
| `tools/go-wave2/project-template.cjs` | 对照 | 模板与探针 |
| `tools/go-wave2/restored-trigger-routes.cjs` | 对照 | 历史触发器和旧 API |
| `tools/go-wave2/trigger-archive.cjs` | 对照 | 历史触发器数据库夹具 |
| `tools/go-wave3/browser-log.cjs` | 共享 | 日志浏览器断言 |
| `tools/go-wave3/commands.cjs` | 对照 | 旧路由夹具，交接参数直接调用 Go 专项，压力分库 |
| `tools/go-wave3/config-distribution-ssh.cjs` | 对照 | PostgreSQL 隔离工具及真实 OpenSSH |
| `tools/go-wave3/crash-boundaries.cjs` | 对照 | Kysely 插入历史故障点 |
| `tools/go-wave3/delivery-slots.cjs` | 对照 | 旧版系统配置接口 |
| `tools/go-wave3/gateway.cjs` | 对照 | 只用于临时库的历史网关和 Go Worker，旧 Worker 关闭 |
| `tools/go-wave3/monitor-concurrency.cjs` | 对照 | 使用旧挂载探针模拟 SSH 响应 |
| `tools/go-wave6/private-git.py` | 共享 | 本地 Git 服务 |
| `tools/go-wave6/rebuild-registration.cjs` | 旧库 | 旧版图快照、真实引擎和单步 Worker |
| `tools/go-wave6/target-git.cjs` | 共享 | 工作区目标 Git 夹具 |
| `tools/go-wave6/workspace-command.cjs` | 对照 | 命令及 SSH 服务比较 |
| `tools/go-wave7/agent-turn-browser.cjs` | 共享 | 默认验收显式传 --standalone，保留旧网关对照分支 |
| `tools/go-wave7/container-install.sh` | 原生 | 检查精简镜像与 Agent 镜像都不含旧服务 |
| `tools/go-wave7/graph-authoring.cjs` | 对照 | 图编辑、历史草稿和浏览器 |
| `tools/go-wave7/graph-progress.cjs` | 对照 | 进度数据注入与浏览器 |
| `tools/go-wave7/graph-run-detail.cjs` | 对照 | 旧任务/图运行详情 |
| `tools/go-wave7/host-load.cjs` | 对照 | 两端分别准备 SSH 对象、派发和采样 |
| `tools/go-wave7/host.cjs` | 共享 | 临时服务、端口、停机及崩溃注入 |
| `tools/go-wave7/load-fixture.cjs` | 对照 | Kysely 仅读写测试夹具，Go 独立目录、数据库与账号 |
| `tools/go-wave7/log-subscribers.cjs` | 对照 | 分库注入日志，交替测量订阅延迟 |
| `tools/go-wave7/offline-backup.sh` | 原生 | 验证离线命令不会启动执行器 |
| `tools/go-wave7/package.sh` | 原生 | 归档 Go、React 和可选 Agent |
| `tools/go-wave7/require-go-tests.cjs` | 共享 | 指定测试缺失或跳过即拒绝 |
| `tools/go-wave7/restart-install.cjs` | 基线 | 冻结旧库准备、Go 升级、隔离回退 |
| `tools/go-wave7/retention-archive-fixture.cjs` | 基线 | 使用冻结目录的 Kysely 植入到期归档 |
| `tools/go-wave7/route-ownership.cjs` | 对照 | 扫描旧控制器、任务、写入和定时器 |
| `tools/go-wave7/start.sh` | 原生 | 仅启动 Go，拒绝旧执行设置 |
| `tools/go-wave7/worker-handoff.cjs` | 原生 | SIGKILL、实际租约、重复确认、接管和再启动 |
| `tools/migration-baseline/browser.cjs` | 基线 | 旧页面断言 |
| `tools/migration-baseline/capture.cjs` | 基线 | 历史数据、备份和 API 录制 |
| `tools/migration-baseline/inventory.cjs` | 基线 | 旧路由、任务、写入、定时器清单 |
| `tools/migration-baseline/performance.cjs` | 基线 | 历史性能记录 |
| `tools/migration-baseline/run.cjs` | 基线 | 固定提交、双次恢复与摘要校验 |
| `tools/node-management/acceptance.sh` | 对照 | 显式安装兼容依赖和编译迁移前版本 |
| `tools/node-management/compatibility.sh` | 对照 | 保留历史 API、触发器、图、AI 和 SSH 断言 |
| `tools/node-management/fixtures.cjs` | 共享 | 受控 SSH 会话和用户夹具 |
| `tools/node-management/legacy-refusal.cjs` | 防护 | 验证两种数据库迁移归属都拒绝节点库 |
| `tools/node-management/test-database.cjs` | 共享 | 创建并销毁随机 PostgreSQL 测试库 |
| `tools/node-management/upgrade-fixture.cjs` | 防护 | 停止后检查旧端拒绝，使用历史独立副本 |
| `tools/platform/git-sources.cjs` | 原生 | 复用 Git 来源目录浏览器断言 |
| `tools/platform/legacy-guard.cjs` | 防护 | 空任务临时库，拒绝旧 API 和独立 Worker |
| `tools/platform/native-start.cjs` | 原生 | 只运行默认入口并核实进程 |
| `tools/platform/native-ui.cjs` | 原生 | 使用独立 Go 主机与 Chromium |
| `tools/platform/recovery/acceptance.sh` | 对照 | 从原门户经 Go 网关对照交付记录、权限和归档过滤，仅迁移临时测试库 |
| `tools/runtime.cjs` | 原生 | 构建、迁移、开发、启动与测试 |

## 逐文件测试对应

下列文件相对 `apps/api/src`。第二列给出当前断言的定位线索。大写 Test 可用 Go 的 `-run` 选择，小写 test 为所属测试调用的辅助断言，脚本路径相对仓库根目录。每行原始测试均由 `catalog` 通过 `apps/api/dist/**/*.test.js` 发现，旧套件成功不代表其所有条件测试已执行。

- **对照**保留跨版本差异断言，所列 Go 测试或脚本覆盖相关行为。
- **补充**保留尚未逐断言替换的专用场景，须先为最后一列的范围补全同等验证。
- **引擎**需要相应 Engine、SSH 或 Registry 环境。以专用 Docker 作业中的指定测试实际执行结果为准。
- **历史**只保留原实现语义的回归，现行入口仅支持历史读取或对应的新功能。结束旧版兼容期、留存快照并验证历史读取后再归档源码。

| 旧测试文件 | 当前测试、相关断言或工具 | 状态 | 复核范围 |
| --- | --- | --- | --- |
| `core/database/migrations.test.ts` | `TestMigration` `TestRestoredBatchConstraint` | 对照 | 旧账本、迁移重入和结构拒绝 |
| `core/database/schema.test.ts` | `TestMigration` `TestUpgradeNodeRegistry` | 对照 | 冻结表结构和增量变更 |
| `infrastructure/ssh/direct-artifact-transfer.test.ts` | `TestArtifactVerificationRemote` `TestOpenSSH` | 对照 | 直接制品传输和完整性 |
| `modules/execution-graphs/graph-script-output.test.ts` | `TestScriptArtifactReferences` `TestRuntimeReads` | 对照 | 脚本输出解析 |
| `tests/address-probe-alerts.test.ts` | `TestControl` `testAddressProbeAPI` | 对照 | 探测事件与站内通知 |
| `tests/address-probe-scheduler.test.ts` | `TestSchedulerStartupAndShadow` `TestModuleTimerOwnership` | 对照 | 调度限流、逾期和多实例冲突 |
| `tests/address-probe-transport.test.ts` | `TestProbeOutcomes` `TestLinkProbe` | 对照 | 网络诊断与每个传输失败码 |
| `tests/address-probes.test.ts` | `TestControl` `testAddressProbeAPI` `TestProbeOutcomes` | 对照 | 诊断任务、回执与子阶段 |
| `tests/agent-disabled.test.ts` | `TestAgentModelBoundary` `TestAgentSession` `tools/platform/native-start.cjs` | 对照 | 无模型时手动执行和禁用行为 |
| `tests/ai-execution-graph-draft.test.ts` | `TestAgentGraphReviewAndRepair` `TestAgentDraftRoundLimit` | 对照 | 草稿纠错轮次和建议 |
| `tests/ai-failure-handling.test.ts` | `TestAgentFailureHandling` `TestAgentFailureSweep` | 对照 | 失败诊断及恢复 |
| `tests/ai-image-permissions.test.ts` | `TestAgentImageReadBoundaries` `TestAgentImageTransferRevocation` | 对照 | 读写镜像授权撤销 |
| `tests/ai-pipeline-analyzer.test.ts` | `TestAgentDeploymentDiagnosis` | 历史 | 归档旧流水线分析开关，保留旧版正反例 |
| `tests/ai-source-change.test.ts` | `TestAgentSourceChanges` `TestSourceProposalApproval` | 对照 | Git 变更提案和权限 |
| `tests/ai.test.ts` | `TestAgentChat` `TestDurableToolReceipt` `tools/go-wave7/agent-turn-browser.cjs` | 对照 | 对话、供应商、本地模型协议及工具回执 |
| `tests/api.test.ts` | `TestControl` `TestAccessBoundaries` | 对照 | 主路径、错误结构和权限 |
| `tests/app-transfer-requests.test.ts` | `TestAppRestorePlanAndRun` `TestNativeAppWorker` `TestLiveDMMediaTransfer` | 对照 | 加密包导出、一次性导入和双引擎搬迁 |
| `tests/artifact-definitions.test.ts` | `TestArtifactCatalog` `TestRunAndTriggerArtifactReferences` | 对照 | 产物定义与历史引用 |
| `tests/artifact-retention.test.ts` | `TestArtifactCleanupPreview` `TestArtifactPrune` `tools/go-wave7/restart-install.cjs` | 对照 | 清理候选、归档和删除保护 |
| `tests/audit-filter.test.ts` | `TestControl` | 补充 | 旧版审计筛选器组合，保留精确结果快照 |
| `tests/backup-api.test.ts` | `TestControl` `TestApplicationBackup` `tools/go-wave2/backup.cjs` | 对照 | API 鉴权和历史备份格式 |
| `tests/backup.test.ts` | `TestApplicationBackup` `TestApplicationBackupPaths` `TestRestoredBatchConstraint` | 对照 | 数据、日志、加密包和结构校验 |
| `tests/batch-command-outcomes.test.ts` | `TestCommandBatches` `tools/acceptance/batch-outcomes.test.mjs` | 对照 | 批次终态在 API 和界面上的一致性 |
| `tests/batch-operations.test.ts` | `TestCommandBatchRecovery` `TestNativeOperationPlanCanvas` | 对照 | 版本、失败停止和快照 |
| `tests/build-infrastructure.test.ts` | `TestWorkspaceCommand` `TestGraphGitCheckout` | 补充 | 旧版管理机与目标端构建差异 |
| `tests/config-file-diff.test.ts` | `TestControl` `tools/acceptance/config-file-distribution-browser.cjs` | 对照 | 前后差异、脱敏与冲突 |
| `tests/config-file-distribution.test.ts` | `TestOpenSSH` `tools/go-wave3/config-distribution-ssh.cjs` | 对照 | 两个 OpenSSH 目标及回退 |
| `tests/config-file-transport.test.ts` | `TestOpenSSH` `TestRemoteHelperParity` | 对照 | 远端文件传输与权限 |
| `tests/configuration-collector.test.ts` | `TestLinuxMetricProbe` `tools/go-wave3/monitor-concurrency.cjs` | 对照 | 设备采集与并发 |
| `tests/configuration-comparison.test.ts` | `TestControl` `testHostSampling` | 对照 | 多机配置差异 |
| `tests/configuration-inspection-history.test.ts` | `TestControl` `testCollectorReaders` | 对照 | 采集历史和读权限 |
| `tests/configuration-inspections.test.ts` | `TestControl` `testManualHostRefresh` | 对照 | 巡检、调度与手工刷新 |
| `tests/credential-usage.test.ts` | `TestControl` `tools/go-wave7/restart-install.cjs` | 对照 | 间接引用、历史用途和删除保护 |
| `tests/dashboard.test.ts` | `TestControl` `testOverview` | 对照 | 汇总与权限裁剪 |
| `tests/deployment-protection.test.ts` | `TestReleaseProtection` `TestReleaseLocks` `TestReleaseApprovalAPI` | 对照 | 保护、锁和独立批准 |
| `tests/docker-engine-app-transfer.test.ts` | `TestLiveDMMediaTransfer` `TestLiveTransferCleanup` | 引擎 | Docker 双引擎迁移与残余清理 |
| `tests/docker-engine-boundary.test.ts` | `TestDockerEndpointRotation` `TestSocketForwardOnly` | 引擎 | Docker 端点及通道边界 |
| `tests/docker-engine-delivery.test.ts` | `TestLiveReleaseRuntime` `tools/acceptance/engine-delivery-ssh.sh` | 引擎 | Docker 实际发布和 SSH 文件完整性 |
| `tests/docker-engine-fleet.test.ts` | `TestFleetPreviewWorker` `TestLiveEngineImageOperations` | 引擎 | Docker 批操作、私库及故障 |
| `tests/docker-engine-image-rebuild.test.ts` | `TestLiveImageRebuild` `TestLiveRetaggedBuild` | 引擎 | Docker 标签替换后来源核验 |
| `tests/docker-engine-observability.test.ts` | `TestDockerLogCursorFrames` `TestLiveInventory` | 引擎 | Docker 日志游标与观测 |
| `tests/docker-engine-recreation.test.ts` | `TestLiveRecoverAfterRename` `TestLiveReplacement` `tools/acceptance/recreation-crash.cjs` | 引擎 | Docker 重建、进程中断和恢复 |
| `tests/docker-engine-tools.test.ts` | `TestLiveDownload` `TestLivePrivateRegistryArchive` | 引擎 | Docker 传输与私库归档 |
| `tests/docker-engine.test.ts` | `TestLiveImageResourceReport` `TestLiveArtifactImage` `TestLiveReleaseRuntime` | 引擎 | Docker 实际引擎、构建和注册表 |
| `tests/docker-fleet-requests.test.ts` | `TestFleetPreviewWorker` `TestFleetReadback` | 对照 | 批次预检与回执 |
| `tests/docker-mount-inventory.test.ts` | `TestLiveMountInventory` `TestMountLayerAccounting` | 引擎 | Docker 挂载与空间 |
| `tests/docker-recreation-requests.test.ts` | `TestRegisteredRecreation` `TestRecoveryCanResumeAtEveryMutation` | 对照 | 容器重建申请与阶段恢复 |
| `tests/event-changes.test.ts` | `TestEvidenceNeighbors` `TestResourceEvents` | 对照 | 变更和关联证据 |
| `tests/execution-graph-canvas.test.ts` | `TestCanvasCommands` `TestDraftFieldsEnforceCanvasRules` | 对照 | 画布约束和保存动作 |
| `tests/execution-graph-definition.test.ts` | `TestPublicationValidation` `TestPublicationTopologyDiagnostics` | 对照 | 拓扑、字段与版本校验 |
| `tests/execution-graph-resource-outputs.test.ts` | `TestPublicationDynamicRoutes` `TestSelectedOutputAndTrustedEvent` | 对照 | 输出来源及读取范围 |
| `tests/execution-graphs.test.ts` | `TestGraphRunStart` `TestGraphRunDetail` | 对照 | 图运行、版本和 API 兼容 |
| `tests/external-jobs-worker.test.ts` | `TestSchedulerStartupAndShadow` | 历史 | 归档旧独立进程漏报场景，保留延迟检测 |
| `tests/external-jobs.test.ts` | `TestSchedulerStartupAndShadow` | 对照 | 外部任务、时区和漏报 |
| `tests/flow-image-artifact.test.ts` | `TestGraphImageRepository` `TestRegisteredImageAfterRetag` | 对照 | 镜像绑定、来源和改标 |
| `tests/flow-workspace-snapshot.test.ts` | `TestGraphRetainedWorkspace` `TestWorkspaceRestore` | 对照 | 运行空间与恢复 |
| `tests/flow-workspace.test.ts` | `TestCanvasWorkspaceWorker` `TestWorkspaceCommand` | 对照 | 工作目录和命令执行 |
| `tests/git-sources.test.ts` | `TestSmartHTTPMetadata` `tools/platform/git-sources.cjs` | 对照 | 独立目录发现、凭据、冲突恢复与浏览器 |
| `tests/gitea-webhook.test.ts` | `TestGiteaPushFilters` `TestNativeGraphTriggers` | 对照 | 签名、重复推送和分支过滤 |
| `tests/graph-artifact-values.test.ts` | `TestTypedArchiveReferences` `TestScriptArtifactReferences` | 对照 | 产物值与脚本引用 |
| `tests/graph-build-environment.test.ts` | `TestEnvironmentValues` `TestGraphEnvironmentFilePolicy` | 对照 | 环境变量作用范围 |
| `tests/graph-build-review-scope.test.ts` | `TestGraphRunCommandRevocation` `TestAgentConsumerBuildScope` | 对照 | 变更复核和撤权 |
| `tests/graph-execution-plan.test.ts` | `TestGraphTargetFacts` `TestNoTargetProbeForUnselectedCondition` | 对照 | 计划、条件与目标事实 |
| `tests/graph-flow-templates.test.ts` | `TestSingleFlowTemplates` `TestCustomTemplateDrafts` | 对照 | 模板、草稿与绑定 |
| `tests/graph-preset-contract.test.ts` | `TestFlowTemplateContracts` `TestTemplatesMatchTypeScript` `tools/acceptance/check-graph-presets.cjs` | 对照 | 模板历史结构逐字段对照 |
| `tests/graph-release-health.test.ts` | `TestReleasePolicyDefaultsAndConfiguredProbes` `TestDeploymentVerification` | 对照 | 发布后健康条件 |
| `tests/graph-runtime-parity.test.ts` | `TestStandaloneAdvancement` `TestGraphHandoff` | 对照 | 队列、推进和接管 |
| `tests/graph-scalar-projection.test.ts` | `TestRuntimeReads` `TestPublicationKeepsProjectionOrder` | 对照 | 标量投影与顺序 |
| `tests/graph-script-artifact-binding.test.ts` | `TestScriptArtifactReferences` `TestDirectoryMatchesPersistedManifest` | 对照 | 脚本绑定与清单 |
| `tests/graph-script-artifacts.test.ts` | `TestArchiveManifestValidation` `TestScriptArtifactReferences` | 对照 | 脚本产物归档与读取 |
| `tests/graph-source-triggers.test.ts` | `TestNativeTriggerSources` `TestGiteaPushFilters` | 对照 | 来源事件与重放 |
| `tests/graph-triggers.test.ts` | `TestNativeGraphTriggers` `TestNativeTriggerSchedules` | 对照 | Cron、Webhook、时区和去重 |
| `tests/graph-upstream-fanout.test.ts` | `TestJoinSelectedParents` `TestGraphTriggerBindsEachTarget` | 对照 | 上游依赖与分支扇出 |
| `tests/graph-work-directory-artifacts.test.ts` | `TestCanvasWorkspaceIsolation` `TestDirectoryScanBudgetAndIdentity` | 对照 | 工作目录和产物边界 |
| `tests/image-inventory.test.ts` | `TestImageReportPartialAndIdentity` `TestLiveImageResourceReport` | 引擎 | Docker 库存残缺与身份 |
| `tests/image-operations.test.ts` | `TestImageSubmissions` `TestLiveEngineImageOperations` | 引擎 | Docker 镜像写入与授权 |
| `tests/incident-collaboration.test.ts` | `TestResourceEventNotices` | 补充 | 旧版事件认领、移交、已读与复发 |
| `tests/incident-snapshots.test.ts` | `TestControl` `testHostSampling` `TestRemoteHelperParity` | 对照 | 故障现场采样与脱敏 |
| `tests/initial-configuration.test.ts` | `TestControl` `testInitialProvider` | 对照 | 首次配置与加密凭据 |
| `tests/linux-monitoring.test.ts` | `TestLinuxMetricProbe` `tools/platform/monitor.mjs` | 对照 | 系统指标和独立监控 |
| `tests/maintenance-windows.test.ts` | `TestFlowNoticeWindows` `tools/platform/monitor.mjs` | 对照 | 维护期抑制与记录 |
| `tests/monitor-alert-delivery.test.ts` | `TestResourceEventNotices` `tools/platform/monitor.mjs` | 对照 | 告警投递和恢复 |
| `tests/monitor-incident-removal.test.ts` | `TestMonitorBoundaries` | 对照 | 告警删除与授权 |
| `tests/mount-attribution.test.ts` | `TestMountLayerAccounting` `TestLiveMountInventory` | 对照 | 挂载归属与容器数据 |
| `tests/mount-capacity.test.ts` | `TestMountForecastBoundaries` `TestMountReclamation` | 对照 | 预测、告警与回收 |
| `tests/notifications.test.ts` | `TestFlowNoticeInbox` `TestFlowFeedbackBrowser` | 对照 | 站内通知和权限 |
| `tests/offline-image-archive.test.ts` | `TestLiveDownload` `TestArchiveAttestation` `TestLivePrivateRegistryArchive` | 引擎 | Docker 离线包和来源校验 |
| `tests/operation-chain.test.ts` | `TestFrozenChain` `TestNativeOperationPlanCanvas` | 补充 | 旧版阶段展示 |
| `tests/operation-schedules.test.ts` | `TestSchedulerStartupAndShadow` `TestTimeSlots` | 对照 | 运维计划调度 |
| `tests/pipeline-delivery.test.ts` | `TestReleaseApprovalAPI` `TestReleaseProtection` | 历史 | 归档旧流水线确认与发布路径，保留历史对照 |
| `tests/pipeline-nodes-execution.test.ts` | `TestStandaloneReclaimsArchivedPipelineLogs` | 历史 | 归档原流水线步骤，仅查历史和清理 |
| `tests/pipeline-triggers.test.ts` | `TestLegacyTriggerHandoff` `TestNativeGraphTriggers` | 历史 | 归档旧触发器与只读交接 |
| `tests/pipelines.test.ts` | `TestGraphGitCheckout` `TestLegacyTriggerHandoff` | 历史 | 归档原流水线授权和迁移前语义 |
| `tests/portal.test.ts` | `TestControl` `testProjectReads` | 对照 | 项目入口与发布范围 |
| `tests/project-resource-lifecycle.test.ts` | `TestProjectWorkspace` `TestProjectResourceGrants` | 对照 | 项目资源生命周期与授权 |
| `tests/project-resource-references.test.ts` | `TestProjectReferencesAreLocal` `TestProjectGrantRevision` | 对照 | 显式引用和跨项目隔离 |
| `tests/registries.test.ts` | `TestRegistry` `TestRegistryAddress` `TestLivePrivateRegistryArchive` | 引擎 | Docker 私库地址和认证 |
| `tests/release-version-observation.test.ts` | `TestRecordedVersionPins` `TestVersionCheckOverSFTP` | 对照 | 版本固定与实际探测 |
| `tests/remote-artifact-deletion.test.ts` | `TestArtifactPruneSSH` `TestArtifactPruneEngine` | 对照 | 物理删除与失败重试 |
| `tests/repository-metadata.test.ts` | `TestSmartHTTPMetadata` `TestGraphGitCheckout` | 对照 | 分支、元数据与校验 |
| `tests/resource-search.test.ts` | `TestNodeSearch` `TestProjectReferencesAreLocal` | 补充 | 旧版全局搜索排序与权限 |
| `tests/resources.test.ts` | `TestResourceProviders` `TestResourcePolicy` | 对照 | 资源读取与授权 |
| `tests/runtime-log-sharing.test.ts` | `TestRuntimeLogCache` `TestRuntimeLogRedaction` | 对照 | 缓存、共享和脱敏 |
| `tests/runtime-services.test.ts` | `TestRuntimeActions` `TestRuntimeReads` `TestRegisteredRuntimeBinding` | 对照 | 运行实例、控制和观察 |
| `tests/sampling-queue-metrics.test.ts` | `TestSchedulerStartupAndShadow` `TestMonitorIsolation` | 补充 | 旧版采样队列分类计数 |
| `tests/saved-targets.test.ts` | `TestNodeFixedSelection` `TestNodeGroupEligibility` | 对照 | 保存对象、名单漂移和权限 |
| `tests/server-ssh-enrollment.test.ts` | `TestNodeServerCompatibility` `TestMultipleHostKeys` `tools/node-management/fixtures.cjs` | 对照 | SSH 主机指纹及信任时效 |
| `tests/service-configs-concurrency.test.ts` | `TestControl` `testConcurrentProjectEdits` | 对照 | 服务配置并发修订 |
| `tests/service-logs.test.ts` | `TestRuntimeLogHTTP` `TestRuntimeLogRedaction` | 对照 | 日志传输和脱敏 |
| `tests/service-monitor-observations.test.ts` | `TestRuntimeDiscoveryUnitInventory` `TestDockerLogCursorFrames` | 对照 | 运行观测与选择器 |
| `tests/service-portal.test.ts` | `TestControl` `testProjectReads` | 对照 | 服务入口与权限裁剪 |
| `tests/service-protection-physical.test.ts` | `TestProtectionWorker` `TestProtectionScanChild` | 补充 | 真实数据库物理归档与异机恢复 |
| `tests/service-protection.test.ts` | `TestProtectionWorker` `TestProtectionScheduleRestart` | 对照 | 保护任务和计划恢复 |
| `tests/service-runtime-discovery.test.ts` | `TestRuntimeDiscoveryUnitInventory` `TestSystemdInventoryWithoutManager` | 对照 | 运行时发现与降级 |
| `tests/service-sample-queue.test.ts` | `TestSchedulerStartupAndShadow` `TestModuleTimerOwnership` | 对照 | 服务采样队列与定时器 |
| `tests/service-version-checks.test.ts` | `TestVersionCheckOverSFTP` `TestRecordedVersionPins` | 对照 | 版本核实和来源 |
| `tests/sftp.test.ts` | `TestVersionCheckOverSFTP` `TestOpenSSH` | 对照 | 文件访问、权限与路径 |
| `tests/shared-operation-graphs.test.ts` | `TestNativeOperationPlanCanvas` `TestCustomTemplateCrossProject` | 对照 | 共享图作用范围 |
| `tests/simplified-flow-definition.test.ts` | `TestDraftFieldsCredentialsAndReservedNames` `TestSingleFlowTemplates` | 对照 | 简化表单与定义约束 |
| `tests/simplified-flow-run.test.ts` | `TestGraphRunStart` `TestGraphRunHistoryAndBatch` | 对照 | 简化执行和历史 |
| `tests/source-reviews.test.ts` | `TestPushReview` `TestGraphServiceSourceReview` | 对照 | 源变更审查 |
| `tests/ssh.test.ts` | `TestOpenSSH` `TestMultipleHostKeys` `TestGatewayTransports` | 对照 | SSH 传输、指纹和失败 |
| `tests/target-batch-preview.test.ts` | `TestGraphTargetBatches` `TestCommandBatches` `tools/acceptance/target-batch-preview.cjs` | 对照 | 目标选择和批次预览 |
| `tests/target-preview-stream.test.ts` | `TestPreviewTimeoutRetainsOtherTargets` `TestPartialSample` | 对照 | 流式预览与部分超时 |
| `tests/task-center.test.ts` | `TestTaskCenterPagesTasksAndFlows` `TestGraphRunDetail` | 对照 | 任务中心、分页与细节 |
| `tests/task-database-parity.test.ts` | `TestTaskHandoff` `TestFencingAndRecovery` `tools/go-wave7/worker-handoff.cjs` | 对照 | 双库接管、去重与回执 |
| `tests/task-engine.test.ts` | `TestRecoveryAfterProcessTermination` `TestRecoveryBeforeDispatchAndAfterTargetReceipt` | 对照 | 崩溃与执行次数 |
| `tests/task-log-retention.test.ts` | `TestStandaloneReclaimsArchivedPipelineLogs` `TestRunRetentionRules` | 对照 | 日志保留与回收 |
| `tests/typed-graph-runs.test.ts` | `TestGraphRunDetail` `TestRuntimeReads` | 对照 | 类型化运行记录 |
| `tests/user-management.test.ts` | `TestScopedAccountGuards` `TestCreateRestrictedUser` | 对照 | 账户、角色和会话 |
| `tests/workspace-directory-availability.test.ts` | `TestDirectoryScanBudgetAndIdentity` `TestWorkspaceRestore` | 对照 | 目录状态与恢复 |
