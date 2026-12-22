# 迁移试点记录 · #414

2026-12-22 在本地隔离环境完成。范围为两个合成作业、两个 Git 仓库和独立临时目录。没有读取客户 Jenkins 配置，没有使用真实部署凭据，未切换生产。以下结论仅适用于[清单中的两个样例](jenkins-migration.md)。实际项目须重新盘点插件、非交互环境、写入范围、审批人与可恢复版本。

## 同提交双轨构建

使用 Linux、Git 2.56.1、Python 3.12.14、OpenJDK 21、Jenkins 2.541.3、Go 独立控制面、SQLite 与 PostgreSQL 16.16。两边通过同一只读 Git HTTP 服务获取同一提交。Jenkins 在空白临时实例内使用两个固定测试作业。维序通过正式 API 创建空项目、绑定仓库和文件产物、预览、确认模板、编辑开始节点与发布。每次发布前检查项目无运行、无启用的规则。

| 样例            | Git 提交                                   | 产物 SHA-256，两边相同                                             |
| --------------- | ------------------------------------------ | ------------------------------------------------------------------ |
| site-check      | `d212a8db578fc3ce4d7584c8fa6d175d5c774908` | `3be78f0fbeb7b8783fe704f6eaf540298de74a3b72019bc56bb5605100b3fc4b` |
| catalog-package | `6ac7ac40f8159e5ad9486245bc07c0ec9e7cf803` | `6cf1b152abecf5a88dcc9e51f1904ec0931d7a3fa061307c8a5077e8a2a08e80` |

| 样例            | Jenkins 整个作业 | 维序 SQLite 构建 / 全程 | 维序 PostgreSQL 构建 / 全程 | 差异与结论                                                                                      |
| --------------- | ---------------: | ----------------------: | --------------------------: | ----------------------------------------------------------------------------------------------- |
| site-check      |           248 ms |            972 / 973 ms |                644 / 645 ms | render、title 均通过，登记 HTML。无部署写入，允许继续隔离试点。                                 |
| catalog-package |           182 ms |           985 / 2481 ms |               876 / 1647 ms | FLAVOR=canary，VERBOSE=true。unit、catalog-ready 均通过，下游内容与构建一致。允许继续隔离试点。 |

这是一次带竞态检测的观测，时间不用于性能承诺。Jenkins 取作业时长，包含 Git、构建和复杂样例的本地 HTTP 交付。维序自提交运行请求计至终态，包含调度、SSH 工作区和产物登记，复杂样例全程还包含上游扫描、跨机分发与业务检查。构建机和测试机是同一 Linux 主机上有各自密钥与主目录的 SSH 测试端点。双轨核对固定提交以排除分支漂移，签名推送另行验证。

## 发布交接与退回

受控接收端通过两个回环监听地址模拟可分别撤销的写权。Jenkins 完成第一次交付后停用作业，检查队列、在途和停用后发起的新请求。两次交接均先冻结双方，持有相同有效内容的两次写入均须得到 HTTP 403，然后只放行下一方。

- Jenkins 共写入一次后停用，维序只在交接后启用上游规则。每个数据库各写一次，重复扫描没有额外交付。
- 维序暂停规则，核对无在途运行，再成功构建一次，确认下游数量不变。撤销接收端写权后恢复旧作业，原作业第二次构建成功，第一次记录仍可读。
- 这些独立端点只模拟运维侧授权交接。维序不会自动停用外部系统，实际切换仍需按[逐项目交接表](jenkins-migration.md#每个项目的放行记录)核对生产写权。

## 触发、失败与恢复

在仅监听回环的 Gitea 1.24.6 创建隔离仓库并安装签名 Hook，通过 Git 推送，读取最近投递的状态及响应体。分别在两种数据库用投递号查事件、运行、失败节点及站内通知。未配置外部通知，未产生邮件投递任务。

| 情况                   | Gitea 记录         | 站内结果                          |
| ---------------------- | ------------------ | --------------------------------- |
| 未匹配分支、空路径变化 | 200 IGNORED        | 记录忽略，无运行                  |
| 撤回自动执行授权       | 403 NOT_AUTHORIZED | 拒绝事件可查，无运行              |
| 缺少必需文件           | 202 ACCEPTED       | Build sample 退出 1，站内构建失败 |
| 补齐文件再次推送       | 202 ACCEPTED       | 后续运行成功，站内已恢复          |

以 PostgreSQL 演练为例，失败投递 `38212534-1388-46f1-b020-b086e4cac597` 对应运行 `7407cf41-3fab-4088-af4d-a221bded96e5`，恢复投递 `cf304e92-8006-4075-afd5-a0c98f44831d` 对应 `9b92e858-b2d7-4aff-88f3-b9fdc371c850`。均为一次性测试编号。

再用同一规则和执行机连续推送三次。`main` 失败后，`release/sibling` 成功，但主分支故障仍保留。只有 `main` 的下一次成功触发一条恢复通知。两种数据库都通过。多仓用例另验证第二个仓库触发时，历史和通知指向相应的提交。

签名直调回归另覆盖拒绝重放、成功去重、短暂入队故障、错误签名、晚到和连续推送。见 `TestNativeTriggerSources`、`TestNativeTriggerTagPattern`、`TestGiteaPushFilters`、`TestHistoricalPush`、`TestEntryScheduling`、`TestDeploymentOrder` 和 `TestFlowNoticeInbox`。线上版本以实际写入和验证记录为准。

## 五个独立账号

`TestGraphPathRun` 中的 `testProtectedRollback` 使用独立会话、隔离 SSH 目标及业务探针。管理员配置环境与保护策略，开发提供 v1、v2，测试账号在测试环境验证 v1，发布账号从获授权的版本中选用同一产物，独立审批人审批。v2 写入后故意使业务检查失败，核对申请人、审批人、获授权同事可见的结果及可恢复版本。重新审批原件 v1 完成回滚，未消耗的旧 v2 批准单再次执行返回 409。

`TestReleaseApprovalAPI`、`TestReleaseProtection`、`TestScopedArtifactAccess`、`TestTeamHistory`、`TestAccessBoundaries` 同时覆盖撤权、人员调整、跨项目拒绝、受限详情、日志及版本选择。无需临时增加执行授权。

## 按需项与放行范围

| 跟踪项                | 本次样例是否依赖       | 适用范围和额外验证                                                                                                                                                                                               |
| --------------------- | ---------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| #405 审批交接         | 生产交接演练需要       | 替补、无人可审、旧策略失效和已处理只读记录                                                                                                                                                                       |
| #406 SSH、子模块、LFS | 两个作业均不需要       | 隔离 OpenSSH、一级子模块及同仓 LFS 分别验证。真实 Gitea 私有仓库上传并还原 3,279,872 字节，SHA-256 为 `b481e5d38191f2b89825b6733fd0ce9733a2078419b324313313e60250457f54`。实际项目需核对工具、独立凭据及协议边界 |
| #407 多分支和路径     | 两个样例均仅 main      | 单独演练分支过滤和按服务路径触发，无法确认范围时拒绝                                                                                                                                                             |
| #408 时限与重试       | 样例无需自动重试       | 单独测试入场计时、可重复声明、退避、取消、不确定结果和恢复，部署不重试                                                                                                                                           |
| #409 保留策略         | 未启用额外回收         | 合成历史验证天数、次数、日志、引用保护和恢复。实际启用前单独预览                                                                                                                                                 |
| #410 缓存             | 两个作业均无外部依赖   | 单独用本地 npm 包和人为 1.1 秒下载延迟测试。SQLite 安装 1644 → 709 ms，PostgreSQL 1694 → 427 ms，命中后无二次下载。Maven 与 NuGet 只验证样本完整性，未实跑工具链                                                 |
| #411 报告             | 两个作业均用进程退出码 | 单独测试 JUnit 与 Cobertura 的并行、多目标、重试、损坏、越权和保留行为                                                                                                                                           |
| #412 盘点与映射       | 两项均需要             | 使用手工脱敏清单，浏览器只建议内置模板。无需解析 XML 或插件配置                                                                                                                                                  |
| #413 Windows 原生机   | 无需求和真实目标       | 仅测不兼容预检，见[支持矩阵](windows-build-readiness.md)。未验证 Windows 工具链、产物或取消                                                                                                                      |

## 重跑

在 Linux 仓库根目录执行。准备项目要求的 Go 和 Node.js、竞态检测需要的 C 编译器、Git、OpenSSH 客户端、Python 3、GNU coreutils、tar、find 和 flock。运行 `npm ci`。安装 Chromium 和 playwright-core，后者若装在独立目录，可用 `PLAYWRIGHT_MODULE` 指定模块绝对路径。使用允许建删临时 schema 的 PostgreSQL 测试库，与并行的 TypeScript 测试分库。

```sh
export VEYOPS_TEST_POSTGRES_URL='postgres://localhost/veyops_go_test'
export BROWSER_EXECUTABLE_PATH=/usr/bin/chromium
tools/acceptance/migration-414.sh
```

默认运行双库和组件回归，覆盖发布顺序、调度、授权、参数、预览、五账号审批与回滚、签名请求、消息、保留策略和按需项。两个样例只在维序侧执行。脚本按测试名核对 Go 的 JSON 结果，任何必测项缺失、跳过或失败都会返回非零，不能用未配置 PostgreSQL 的单库结果代替。

复核外部系统交接时，使用非 root 账号，准备 Java 21、git-lfs 和下文列出的两份本地发行文件。先核对来源与摘要，再运行以下命令。脚本会重新构建 Web，启动临时 Jenkins、Gitea 和维序 API，增加同提交双轨构建、单写切换与退回、真实签名推送、私有仓库 LFS 上传与还原以及浏览器撤权检查。脚本不会连接在役实例或自行下载这两个发行文件。Windows 原生机仍未验证。

```sh
export VEYOPS_TEST_JENKINS_WAR=/path/to/trusted/jenkins.war
export VEYOPS_TEST_GITEA=/path/to/trusted/gitea
tools/acceptance/migration-414.sh --live
```

### 单项排查

使用项目要求的 Go 版本、Linux、Git、Python 3、install 与可用的 Java 21。`VEYOPS_TEST_POSTGRES_URL` 指向允许创建和删除独立测试 schema 的测试库。`VEYOPS_TEST_JENKINS_WAR` 只可指定已验证的本地 Jenkins WAR 文件，执行前应核对发行方摘要。本次使用的 2.541.3 WAR 的 SHA-256 为 `0000addfa8722963164137a4e0e60abc227d9d60710c4deb19481f9a751cf512`。

```sh
export VEYOPS_TEST_JENKINS_WAR=/path/to/trusted/jenkins.war
go test -race -count=1 -v -run '^TestMigrationPilot$' ./internal/control
```

未设置 WAR 时只运行维序侧，未设置测试库地址时只运行 SQLite。检查输出有两个 Jenkins 作业、两个数据库的构建和 `single-writer rehearsal`，并检查测试未跳过。此测试仅启动临时 Jenkins，不使用在役系统凭据。样例在 `internal/control/testdata/migration`。

签名推送与 LFS 可单独复现。指定经校验的 Gitea 1.24.6 可执行文件（本次 Linux amd64 文件的 SHA-256 为 `bb09d565d7e22ed07a9525d22e6f7c468ec00b58484a9691d61ff70940452676`），以非 root 用户运行。测试仅在临时目录初始化实例、创建测试账号及本地仓库，允许 Hook 访问回环端口，禁用动作、邮件和 SSH 服务。只读核对该测试实例 SQLite 的 `hook_task` 投递记录，因此使用其他 Gitea 版本时需复核测试接口。维序本身无需读取 Gitea 数据库或获得写权限。

`TestGiteaLFS` 用 git-lfs 3.6.1 生成并核对指针，向临时私有仓库上传另一个 3,145,728 字节样例。在维序侧通过 API 登记读取凭据及仓库，按固定提交检出后，在 SSH 目标核对文件长度和 SHA-256。两种数据库得到的摘要均为 `9da870c3705aa45827dd1e11d175d5e4a0386b3920a736944efa9f413455f8e7`。上传工具仅在生成样例时使用。

```sh
VEYOPS_TEST_GITEA=/path/to/trusted/gitea go test -race -count=1 -v -run '^TestGitea(Migration|LFS)$' ./internal/control
```

要在编译后的 Web 上复核权限，安装 playwright-core 与 Chromium，设置 `BROWSER_EXECUTABLE_PATH`，再运行以下命令。测试会在回环端口启动独立 API 和静态站点，分别为只读接班成员、无历史授权的成员及管理员建立浏览器会话。真实登录后查看通知、标记已读并打开详情，再通过管理员 API 撤权。检查打开的弹窗随正常轮询退回登录页、重新登录未读数为零、原详情返回 404。两种数据库均已通过。

```sh
npm run build -w apps/web
VEYOPS_TEST_WEB_DIST="$PWD/apps/web/dist" go test -race -count=1 -v -run '^TestFlowFeedbackBrowser$' ./internal/control
```

组件级浏览器回归也需安装 playwright-core 和 Chromium。设置 `BROWSER_EXECUTABLE_PATH` 后，可执行 `node tools/acceptance/flow-templates-browser.cjs`、`node tools/acceptance/team-history-browser.cjs`、`node tools/acceptance/authorized-versions-browser.cjs` 和 `node tools/acceptance/flow-notifications-browser.cjs`，分别核对预览、历史、版本和站内结果。
