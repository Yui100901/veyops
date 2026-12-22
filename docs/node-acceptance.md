# 节点管理联合验收

本页保留 #424 交付时的验收记录。后续 19 个接入示例、版本 21 的迁移及多协议场景见[平台逐项验收](platform-verification.md)。

[总跟踪 #424](https://github.com/Yui100901/veyops/issues/424) · [操作手册](用户使用手册.md#2-管理节点与节点组) · [接口与设备示例](node-api.md) · [升级与回退](node-upgrade.md)

2026-12-22 在 Linux amd64 隔离环境验收。原服务器版本为 [31f7fb25](https://github.com/Yui100901/veyops/commit/31f7fb25d821db3f67d9ba747b76bb9812505e2a)，节点功能合并基线为 [8eb2f5eb](https://github.com/Yui100901/veyops/commit/8eb2f5ebb0e66b95c658bce7318466cd85101022)。验收工具、旧执行器保护与安装包验证使用 [42497a59](https://github.com/Yui100901/veyops/commit/42497a59277298a75c4447469a4c3d7191b4ee87)。旧入口的补充对照和审批回归使用 [be6dfb9a](https://github.com/Yui100901/veyops/commit/be6dfb9ae50282794e0fccfed5a6123d759fb9be)。另用冻结版 `4757176a` 生成旧 Kysely 数据。

## 机房实测

| 场景 | SQLite | PostgreSQL 16.16 | 核对结果 |
| --- | --- | --- | --- |
| 空库与存量副本 | 通过 | 通过 | 安装包首次启动后重启两次。重复迁移不新增身份。原服务器 ID、组内顺序、凭据引用、指纹、受限账号授权、任务历史、项目引用及基线一致 |
| 服务器兼容 | 通过 | 通过 | 原服务器组、指标和详情链接可访问。升级前 Web-01 收到一次 SSH 命令，升级后 Web-01、Web-02 各收到一次。恢复与回退均未重复发送 |
| 一号机房 | 通过 | 通过 | 两台服务器、两台插座和一台温湿度计。按分类、类型和组筛选后仍按完整组判定。混合组、不同类型同动作、空组、仅上报组和无共同动作组均无派发 |
| 机柜供电 | 通过 | 通过 | 插座 A 和 B 的定时范围取交集 1–30 分钟。拒绝 31 分钟。通断动作中 A 成功、B 明确失败，只重试 B，网关共收到三个不同操作编号 |
| 温湿度计 01 | 通过 | 通过 | 重复请求返回相同结果。过期读数有明确提示。迟到样本补入历史，最新值仍为 23.6 °C 和 48%。恢复后保留四条历史 |
| 改组与回执 | 通过 | 通过 | 变更使原预览失效。恢复成员后计划仍暂停。等待回执期间备份，恢复后保留原任务和重试关联。原租约自然到期，未重发。重复的迟到回执只留一条证据，人工核实后解除阻断 |
| 隔离及保密 | 通过 | 通过 | 旧 Go 迁移器拒绝新库。本仓库的 Nest 数据库服务在默认与显式 Go 配置下均拒绝节点库。检查服务、CLI、任务日志、审计、任务记录和结果页面，未发现测试凭据原值 |

演练中，升级、恢复与回退使用不同数据库及数据目录。回退只使用升级前备份和原二进制。另有独立的历史读取对照，冻结版以关闭 Worker 的方式核对旧资源，不能据此让旧服务接管生产节点库。

## 每项的验证入口

每个 issue 的验收清单附有合并和验证记录。#427 至 #432 分别提交、共同合并，保证开放跨类型组时旧入口已具备完整组检查。#428 的操作与任务权限还在相应接口交付后补验。

| Issue | 实现提交 | PR | 覆盖范围 | 可复现测试节选 |
| --- | --- | --- | --- | --- |
| [#425](https://github.com/Yui100901/veyops/issues/425) | [`33e1af9e`](https://github.com/Yui100901/veyops/commit/33e1af9e23f37c3d932a6cfd5c03ca2e8c6aa5c2) | [#441](https://github.com/Yui100901/veyops/pull/441) | 双库升级，保留 ID、组顺序、历史和引用。异常结构与账本拒绝迁移 | `TestMigration`、`TestUpgradeNodeRegistry`、`TestApplicationBackup` |
| [#426](https://github.com/Yui100901/veyops/issues/426) | [`aa63e79d`](https://github.com/Yui100901/veyops/commit/aa63e79d5f55c3f8362cfaa9306bec3415ae8879) | [#442](https://github.com/Yui100901/veyops/pull/442) | 分类、类型、能力版本和字段校验。已发布定义不可覆盖 | `TestNodeDefinitions`、`TestNodeAmbiguousJSON` |
| [#427](https://github.com/Yui100901/veyops/issues/427) | [`95bb0162`](https://github.com/Yui100901/veyops/commit/95bb01626591813fc07de9c5230f498c16fcfbc1) | [#443](https://github.com/Yui100901/veyops/pull/443) | 自定义节点、能力收窄、显式升级和 SSH 身份兼容 | `TestNodeInstances`、`TestNodeServerCompatibility`、`TestNodeEditRace` |
| [#428](https://github.com/Yui100901/veyops/issues/428) | [`37d666cf`](https://github.com/Yui100901/veyops/commit/37d666cfaee7d934b9a66460f02e031d245abfee) | [#443](https://github.com/Yui100901/veyops/pull/443) | 四类账号直调、生产保护、撤权、派发前复核和结果可见性 | `TestNodeAccess`、`TestNodeCommandBoundary`、`TestNodePendingCommand`、`TestNodeActionRoleMatrix` |
| [#429](https://github.com/Yui100901/veyops/issues/429) | [`fe0affbb`](https://github.com/Yui100901/veyops/commit/fe0affbb2299f1d8db6ccd64139c7de913a64fbf) | [#443](https://github.com/Yui100901/veyops/pull/443) | 空组、混合组、重叠成员、排序与原接口兼容 | `TestNodeGroups`、`TestNodeGroupLimits` |
| [#430](https://github.com/Yui100901/veyops/issues/430) | [`e253ef3f`](https://github.com/Yui100901/veyops/commit/e253ef3f06d78dadcbe711ebb0fe96fc3b78433b) | [#443](https://github.com/Yui100901/veyops/pull/443) | 检查完整组，求批量动作、版本和参数交集 | `TestNodeGroupEligibility`、`TestNodeSharedInput` |
| [#431](https://github.com/Yui100901/veyops/issues/431) | [`a5609d93`](https://github.com/Yui100901/veyops/commit/a5609d9391ce3d8b0787a0b95070fb9870e57801) | [#443](https://github.com/Yui100901/veyops/pull/443) | 命令、计划、项目、镜像与固定选择拒绝部分成员。混入传感器后旧 AI 提议不能获批 | `TestNodeLegacyPaths`、`TestNodeFixedSelection`、`TestAgentFailureHandling`、`fixed-groups.cjs` |
| [#432](https://github.com/Yui100901/veyops/issues/432) | [`4700a44b`](https://github.com/Yui100901/veyops/commit/4700a44bc1df647b22cfe88351045f1561a12d4f) | [#443](https://github.com/Yui100901/veyops/pull/443) | 预览影响，取消不落库，改组暂停计划，保存与触发互斥 | `TestNodeImpactReview`、`TestNodeImpactCapability`、`TestNodeImpactTriggerRace` |
| [#433](https://github.com/Yui100901/veyops/issues/433) | [`5019da48`](https://github.com/Yui100901/veyops/commit/5019da481e27a1108f6956ecdc496f61b3df6b9c) | [#444](https://github.com/Yui100901/veyops/pull/444) | 类型与能力编辑、按类型接入、修改、冲突和普通用户边界 | `editor.cjs` |
| [#434](https://github.com/Yui100901/veyops/issues/434) | [`2cdcdddd`](https://github.com/Yui100901/veyops/commit/2cdcdddda95ffa5ba81464773bcde2581e353c5b) | [#445](https://github.com/Yui100901/veyops/pull/445) | 目录组合筛选、重叠组、旧链接和全局检索 | `directory.cjs`、`TestNodeSearch` |
| [#435](https://github.com/Yui100901/veyops/issues/435) | [`1bcd0fa7`](https://github.com/Yui100901/veyops/commit/1bcd0fa7cace3ef20fb91a6a1a8205c14f43bbb8) | [#446](https://github.com/Yui100901/veyops/pull/446) | 网关 TLS 与静态映射，身份用途、轮换和解除绑定 | `TestNodeGatewayBindings`、`TestNodeGatewayTransport`、`gateways.cjs` |
| [#436](https://github.com/Yui100901/veyops/issues/436) | [`855ebd8a`](https://github.com/Yui100901/veyops/commit/855ebd8abbc78f66d05a542c935fe7b67d9d0dec) | [#447](https://github.com/Yui100901/veyops/pull/447) | 重复与迟到上报、版本隔离、历史、过期和保留 | `TestNodeReports`、`TestNodeReportVersion`、`TestNodeReportConcurrencyAndRetention`、`reports.cjs` |
| [#437](https://github.com/Yui100901/veyops/issues/437) | [`fc3b4c74`](https://github.com/Yui100901/veyops/commit/fc3b4c7444b5471bb6d2e5398ef5e4b63649c669) | [#448](https://github.com/Yui100901/veyops/pull/448) | 确认原子性、并发幂等、过期预览和 SSH 命令兼容 | `TestNodeActionConfirmation`、`TestNodeActionRevalidation`、`TestNodeActionSSH` |
| [#438](https://github.com/Yui100901/veyops/issues/438) | [`d1407fca`](https://github.com/Yui100901/veyops/commit/d1407fcae090b5c41519833d5b1b79066b767f2a) | [#449](https://github.com/Yui100901/veyops/pull/449) | 取消、超时、授权、并发、冲突回执和进程中断恢复 | `TestNodeWorkerRestart`、`TestNodeWorkerReceipts`、`TestNodeWorkerSerialization`、`worker.cjs` |
| [#439](https://github.com/Yui100901/veyops/issues/439) | [`df3f5341`](https://github.com/Yui100901/veyops/commit/df3f53414d7e77422f6df685b61e986ad983b8ca) | [#450](https://github.com/Yui100901/veyops/pull/450) | 整组确认、响应丢失、失败目标重试、键盘和窄屏 | `TestNodeRetrySelection`、`TestNodeRetryResolution`、`TestNodeRetryConflictingSuccess`、`actions.cjs` |
| [#440](https://github.com/Yui100901/veyops/issues/440) | [`42497a59`](https://github.com/Yui100901/veyops/commit/42497a59277298a75c4447469a4c3d7191b4ee87) | 本次验收 | 双库机房演练、文档示例、旧执行器隔离和安装包复核 | `acceptance.sh`、`examples.cjs`、`upgrade.cjs`、`restart-install.cjs` |

## 怎样复现

需要 Git 历史、Go 1.27、Node.js 24、npm、Chromium、playwright-core、OpenSSL、Python 3、私有 IPv4 接口和与 PostgreSQL 服务端主版本匹配的 `pg_dump`、`pg_restore`。本次使用 Go 1.27.5、Node.js 24.22.3、Chromium 156。使用仅供测试的 PostgreSQL 实例和可创建数据库的账号。测试不应指向业务数据库、真实 SSH 目标或在用网关。

```sh
npm ci
browser_dir=$(mktemp -d)
npm install --prefix "$browser_dir" --no-save playwright-core@1.62.1
export VEYOPS_PLAYWRIGHT_MODULE="$browser_dir/node_modules/playwright-core"
export VEYOPS_CHROMIUM_EXECUTABLE="$(command -v chromium)"
# 先从测试环境安全注入 VEYOPS_TEST_POSTGRES_URL
bash tools/node-management/acceptance.sh
```

- 脚本按 `31f7fb25` 构建旧程序。浅克隆可用 `VEYOPS_BEFORE_NODE_BINARY` 指向该版本可执行文件。临时服务监听回环地址，模拟网关只在测试机的私有 IP 上监听随机端口。脚本生成自己的证书、临时身份和数据。需要截图时将 `VEYOPS_NODE_SCREENSHOTS` 指向已有的专用目录。
- 每套测试用随机名创建独立 PostgreSQL 数据库，避免旧版 Kysely 跨 schema 检索时与并行清理冲突。机房演练另建四个库，结束后移除。SQLite 分别使用临时目录。在途恢复会等待原租约自然到期。
- `acceptance.sh` 包含前后端构建、ESLint、Go 静态检查和节点相关竞态测试、路由归属、旧版维护和发布契约、SSH 命令交接、桌面和窄屏 Chromium、文档示例、双库升级及恢复。执行全量测试时另用下列命令。容器中 PID 1 需要能回收退出的子进程。

```sh
export VEYOPS_TEST_AGENT_ENTRY="$PWD/apps/agent/dist/worker.js"
export VEYOPS_TEST_WEB_DIST="$PWD/apps/web/dist"
export BROWSER_EXECUTABLE_PATH="$VEYOPS_CHROMIUM_EXECUTABLE"
export PLAYWRIGHT_MODULE="$VEYOPS_PLAYWRIGHT_MODULE"
node tools/node-management/test-database.cjs go test -timeout=45m -count=1 -p 2 ./...
node tools/node-management/test-database.cjs go test -timeout=45m -count=1 -p 2 -race ./...
node tools/node-management/test-database.cjs npm test
```

## 回归结果与范围

| 验证 | 结果 |
| --- | --- |
| 构建与静态检查 | `npm run build`、`npm run lint`、`go vet ./...`、修改过的 CJS 和 TypeScript 文件的 Prettier 检查通过 |
| Go 全量 | 普通和竞态两轮各有 37 个含测试的包通过，395 项顶层测试通过、11 项条件跳过、0 失败。跳过项中有两项是由父测试启动的子进程入口，另有三项在专用环境补验通过 |
| TypeScript API | `npm test` 共 515 项，495 通过、20 按环境跳过、0 失败。下列独立契约测试与本轮存在重叠，分别统计 |
| 界面与兼容性 | `compatibility.sh` 的 42 项旧入口契约（含 AI、服务保护和 Git 来源）、2 项多目标预览测试通过。Chromium 覆盖 390、1280、1360 和 1460 像素宽度、键盘、翻页、网络重试、旧深链及确认响应丢失 |
| HTTP 与接入文档 | 478 个 Go 路由，0 个转发至 Nest。`examples.cjs` 读取并执行 [API 文档](node-api.md)中的 17 个 JSON 示例。升级说明中的 10 条核对查询在两库执行通过 |
| 迁移和权限 | SQLite 与 PostgreSQL 上均通过执行图草稿、运行详情、旧审批、重启及三种全局角色的 TS 与 Go 对照。节点测试另覆盖指定范围账号、生产保护和提交后撤权 |
| 安装与备份 | `tools/go-wave7/package.sh` 生成的 Linux amd64 归档通过校验，随包文档与仓库一致。`offline-backup.sh` 和两种数据库的 `restart-install.cjs` 通过 |

### 实际环境和模拟边界

- 使用真实 SQLite、独立 PostgreSQL 16.16、本地 SSH 协议服务和独立 OpenSSH 测试进程。网关使用隔离证书和私有 IP 的 HTTPS 模拟端。插座、继电器、传感器和现场结论均为测试对象。历史盘点与项目发布引用在旧版停机时写入测试样本，SSH 身份、权限、任务和分组由真实接口创建。未接触生产数据库、在用服务器、实体设备和厂商云。
- 用 `TestNodeWorkerRestart` 在派发前、已发送、部分成功和剩余目标待执行四个位置终止进程，在两个数据库上逐项检查恢复。另用 `upgrade.cjs` 执行在线备份并等待原租约到期，核对恢复副本没有重复下发。
- `compatibility.sh` 通过本地 SSH 测试配置差异、失败重试和单机回退。在两个数据库上分别复现命令日志断线续读、强制中断和 Worker 交接。仅在隔离的旧命令测试中按顺序启停两版 Worker，已完成和结果不明的命令各只派发一次。
- 在独立 Docker Engine 上额外验证镜像构建、资源报告、标签漂移、清单、下载和容器恢复。补跑 `TestLiveMountInventory`、`TestLiveTransferCleanup` 和使用 96 MiB 临时文件系统的 `TestMediaPreviewOnLimitedFilesystem`，均通过。
- GitHub 的 `go-cutover.yml` 将全量作业限定为手动触发或 `migration/go-core` 分支。这批功能分支上的跳过状态不计入本地通过数。未执行依赖两套独立 Docker Engine、私有镜像仓库、Gitea 服务和真实 systemd 的专用联调。
