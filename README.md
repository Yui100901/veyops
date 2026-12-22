# veyops

以项目为中心的轻量运维平台。用节点管理服务器、物联设备和其他可控制或可上报信息的对象。默认安装使用 **Go API + 内嵌 Worker + React**，默认 SQLite，也可连接外部 PostgreSQL。AI 模型调用使用可选的 TypeScript Agent。原 NestJS API 保留用于迁移对照、分域验证和回退。

## 启动 Go 版本

在全新检出的仓库根目录使用 Docker Compose v2，配置持久的 `ENCRYPTION_KEY`（64 位十六进制）。Linux 示例仅用于首次创建配置。

```sh
umask 077
test -e .env || printf 'ENCRYPTION_KEY=%s\n' "$(openssl rand -hex 32)" > .env
docker compose up -d --build --wait
curl -fsS http://127.0.0.1:3000/readyz/worker
```

浏览器打开 <http://127.0.0.1:3000>，管理员为 `root`。未设置初始密码时可在 `docker compose logs veyops` 中查看首次生成的密码。默认镜像不含 Node，启用可选 Agent 时需设置 `VEYOPS_AI_AGENT_ENABLED=true` 并重新构建。

**已有安装请先阅读[Go 安装与回退](docs/go-install.md)**。原版 v1.0.0 等早期数据库需先在隔离副本升级至冻结基线。排空原执行器并完成交接检查后再切换。下文产品能力包括旧版基线的功能，独立运行的范围、验收记录和旧任务处理见[切换审查](docs/go-cutover-review.md) 与 [#105](https://github.com/Yui100901/veyops/issues/105) 至 [#107](https://github.com/Yui100901/veyops/issues/107) 跟踪。原 v1.0.0 归档见[发布与安装](docs/RELEASES.md)。

## 源码开发与本地运行

使用 Go 1.27、Node.js 24 和 npm。默认工作区仅包含 React 与可选 Agent。源码命令使用同一个 Go 主机、内嵌 Worker 和项目根目录的 `.env`。以下命令针对全新本地开发目录。已有数据先按[交接步骤](docs/go-install.md#从旧版交接)备份并确认原密钥，不要重建密钥。

```sh
npm ci
node -e "const fs=require('node:fs'); if(!fs.existsSync('.env')) fs.writeFileSync('.env','ENCRYPTION_KEY='+require('node:crypto').randomBytes(32).toString('hex')+'\n',{flag:'wx',mode:0o600})"
npm run dev
```

浏览器打开 <http://127.0.0.1:5173>。`npm run dev` 编译 Go、迁移开发库、启动独立服务并通过 Vite 代理 `/api` 到 `127.0.0.1:3000`。可设置 `WEB_DEV_PORT` 和 `PORT`。修改 Go 代码后重启开发命令。首次启动使用 `ADMIN_PASSWORD` 或终端显示的一次性初始密码登录 `root`。管理员可在「系统设置 → 用户管理」管理账号、角色和临时密码。

停止开发服务后可改用构建产物。以下步骤由 Go 在 <http://127.0.0.1:3000> 提供 React 与 API。

```sh
npm run build
npm run db:migrate
npm start
```

`npm run db:migrate` 只执行迁移，重复执行会复核账本。`npm start` 需要已构建的 `artifacts/veyops` 和 `apps/web/dist`。默认关闭模型进程。设置 `VEYOPS_AI_AGENT_ENABLED=true` 后可使用单独编译的 `apps/agent/dist/worker.js`。源码命令不启动旧版 API 或独立 Worker。接口示例见 [API 文档](docs/API.md)，安装组合见[安装模块](docs/install-modules.md)。

## 团队授权

独立 Go 版支持在「系统设置 → 用户管理」为非管理员指定项目、服务器和发布环境范围。已有账号保留全局访问。接入团队前请逐一检查账号，按需开放手动运行和临时命令。生产环境可单独启用发布保护，指定其他成员审批后由申请人确认执行。详见[资源权限与生产发布审批](docs/resource-access.md)。

## 产品能力与迁移范围

| 范围       | 已实现                                                                                                                                                                                        |
| ---------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 基础       | npm workspaces、严格 TypeScript、ESLint、统一 API、错误与 DTO 校验、双数据库迁移                                                                                                              |
| 认证       | 首次管理员初始化、scrypt 密码哈希、数据库会话、HttpOnly Cookie、ADMIN / OPERATOR / VIEWER 角色校验                                                                                            |
| 用户管理   | 管理员创建账号、分配角色、启停账号和重置临时密码，账号变更与会话撤销记录在审计中                                                                                                              |
| 凭据       | AES-256-GCM 加密、元数据列表、改名、轮换、禁用、引用保护、API 不返回密文或明文                                                                                                                |
| 服务器     | 新增、编辑、软移除、标签筛选、分组成员管理、SSH 主机指纹验证、系统状态及执行历史                                                                                                              |
| 项目       | 项目资源、执行图、产物和项目配置四个入口。服务卡片可直接打开已配置的访问链接                                                                                                                  |
| 工作台导航 | 平台概览、服务管理、项目发布、运维命令、任务中心、服务器、镜像管理、平台管理。概览显示资源统计与运行动态，服务管理可按服务器查看 Docker 容器与 systemd 服务，操作实例并查看状态、事件和日志。 |
| 项目执行图 | 将功能节点拖到项目画布并连线，配对开始和结束节点后发布执行流。手动运行与触发器在开始节点配置。                                                                                                |
| 命令       | 跨服务器的 SSH 终端和多行广播，支持执行脚本或运维方案、目标去重及确认执行，任务使用各服务器共享队列                                                                                           |
| 任务       | 数据库队列、原子领取、SQLite 单 Worker 租约、心跳、异常 NEEDS_ATTENTION、每目标/步骤状态、取消                                                                                                |
| 日志       | 本地文件、凭据流式脱敏、偏移续读、SSE、页面轮询查看历史和运行日志                                                                                                                             |
| 运维方案   | 编辑步骤、参数、前置检查和执行后验证，按版本执行，查看逐目标结果并重试，预置巡检和 Docker、Node.js、Nginx 初始化方案                                                                          |
| 控制台     | 首页服务状态、最近部署和失败任务汇总，资源页面、批量命令二次确认、任务结果和日志、审计及配置展示                                                                                              |
| 系统设置   | 配置目标端工作根目录、单批运维并行目标数、单台服务器共享的任务并发和通知。项目可覆盖工作根目录                                                                                                |
| 交付       | 每个运行实例在一台目标服务器检出、构建和登记产物。团队可按授权查看历史与失败节点，使用同一份产物审批发布、检查业务结果和回滚                                                                  |
| 环境       | 项目变量集合、固定仓库环境文件和节点变量分层合并。目标由执行图明确绑定                                                                                                                        |
| AI         | 可选 OpenAI 兼容 Provider、加密 API Key、多模型排序与自动降级、单项测试、私有会话、业务工具、草稿、三种权限模式与提案确认                                                                     |

以下功能描述涵盖原版与迁移版。Go 独立模式的切换检查、默认值和验收边界见 [Go 安装与回退](docs/go-install.md)。使用方法见 [执行流交付](docs/执行流交付.md)和 [AI 工具与权限](docs/AI工具与权限.md)。实施顺序与验收见 [实施计划](docs/需求梳理与实施计划.md)。

## 服务访问门户与地址探测

登录首页可收藏常用服务，也可按项目、标签、服务名或地址名称查找。点击服务名打开项目中排在首位的访问地址。每个入口直接显示名称和完整 URL，均可独立打开或复制。项目维护者在服务配置中调整名称、链接和排序后，首页沿用最新配置。

在项目服务的地址旁打开探测详情，可查看上次检查的地点、HTTP 状态、耗时与最近成功时间。管理员和运维员可以启用周期探测，默认每 5 分钟从管理端检查，也可选择已授权自动执行且有 Python 3 的 Linux 服务器检查内网地址。两个地址独立计数；默认连续 3 次失败后发送一条站内通知，恢复后再通知一次。HTTPS 地址默认证书提前 30 天提醒。首页和项目卡片共享后台采集的结果。

## 构建与部署

在「项目资源」登记 HTTP(S) 仓库、服务和变量集合。打开「执行图」，用预设插入初始节点，配置各流的输入、连线和返回结果，再保存并发布版本。从已发布的开始节点预览。

构建流固定完整 Git 提交并归档产物。独立部署可选择同一服务的兼容历史产物，或从同项目的上游执行流接收产物。构建并部署流使用本次构建的产物。可在「产物」下载归档或核对摘要，在运行详情查看构建、部署和审批结果。

开始节点可选择一台或多台执行服务器，并关联项目服务。文件服务的切换由部署命令决定。采用版本目录时，可以在同一文件系统中准备新的符号链接，再用原子重命名切换 `current`。需要 Compose 时在命令节点配置部署和检查，由执行服务器运行。独立目录中的前后端可以并行构建，汇合后一起发布。

多台服务器运行同一执行流时，预览会显示已核验的台数和失败的主机。确认运行时会再次检查目标身份、执行配置和产物。若有变化，可根据提示重新预览。

执行服务器需具备 Git 和流程使用的构建工具。Go 内置 Dockerfile 构建直接连接目标 Docker Engine，需要相应的 socket 权限。使用 `docker compose` 命令部署时还需在执行服务器上安装 Docker CLI 和 Compose 插件。

在项目草稿中选择「添加执行流」，可以从[内置模板](docs/builtin-execution-templates.md)开始，或把已验证的执行链保存为[自定义模板](docs/custom-execution-templates.md)。助手支持[按需求起草和局部修改](docs/go-agent-chat.md#从需求或模板起草)。模板与助手都只写入草稿，发布和启用自动规则需单独操作。

## AI 助手

Go 版先按[安装说明](docs/go-install.md)启用可选 Agent，再由管理员在「平台管理 → 系统设置 → AI 模型连接」启用 OpenAI 兼容的主用连接。可按顺序添加备用连接。发生超时、限流等故障时，系统会将相同上下文发送到下一个可用的备用连接。请只启用可信的供应商。

登录后，从任意业务页面的顶栏打开 AI 助手。每个会话独立保存消息、关注资源和权限，新会话默认为只读。助手可查询项目、分析仓库、编排执行链并在授权范围内提交操作。管理员可对写操作、账号角色、目标服务器和批量规模设置禁止或强制确认规则。详见 [AI 工具与权限](docs/AI工具与权限.md)。

## 定时运维与通知

经常对同一批机器执行命令时，可在「节点管理 → 服务器工具 → 保存目标条件」建立常用目标。例如选「生产」和「Web」两个标签，再手动排除一台维护机。预览会列出实际服务器，以及相对上次确认新增、移除的成员。已经提交的任务保留当时的名单。

在运维命令中配置定时运维。选择运维方案的版本、参数和目标，预览执行内容及时间后启用。调度支持单次、固定间隔和五字段 Cron，可设置时区及是否逐次确认。计划与执行历史会显示任务、暂停原因、并发跳过和停机漏跑。使用常用目标的计划按自己的确认名单执行。目标成员或 SSH 身份变化时计划暂停，重新预览并确认后才会继续。

顶部通知入口显示个人未读数。构建、部署和回滚按阶段汇总并分为普通、告警、失败。可按项目及阶段订阅，在个人通知设置验证收件邮箱、开启邮件并选择最低接收等级。管理员在系统设置配置发件地址、SMTP 和公开访问地址，测试连接通过后即可供用户验证邮箱。通知的邮件详情链接需登录后打开。

## 节点管理

在「节点管理」打开 `#/nodes`，按分类、类型、节点组、标签和状态组合筛选。服务器是内置类型，沿用已有 SSH 凭据和命令授权。管理员可发布自定义能力和类型，接入通过 HTTPS 上报的温湿度计、通过受管网关控制的智能插座等设备。

一个节点可以加入多个组。**混合组用于查找和查看。整组控制要求组内所有节点类型相同，且有共同可执行的批量动作。** 筛选或翻页不改变整组范围。确认前可核对完整名单和参数限制，任务中心按节点展示结果。

- [接入和操作指南](docs/用户使用手册.md#2-管理节点与节点组) · [API 与设备接入示例](docs/node-api.md)
- [升级与回退](docs/node-upgrade.md) · [权限边界](docs/resource-access.md#节点资源边界) · [双库验收](docs/node-acceptance.md) · [五种安装组合的联合验收](docs/platform-acceptance.md)

### 设备、项目和协议

设备可用 [HTTPS、MQTT、MQTT over WSS 和原生 WSS](docs/device-messages.md) 接入。通过[项目授权](docs/project-grants.md)分别指定查看、订阅、手动控制和自动执行范围。在[项目场景](docs/project-scenes.md)中把温度计、空调与插座绑定到具体机房，用同一张执行图按上报来源联动。未发送目标在派发前复核权限，已发送但结果不明的操作需人工核实。

- [安装预设与依赖](docs/install-modules.md) · [在线启停和排空](docs/module-lifecycle.md) · [模块化平台升级与隔离回退](docs/platform-upgrade.md)
- [全部阶段的实现与验收记录](docs/platform-verification.md) · [设备协议示例](docs/device-messages.md#协议与故障定位)

### 服务器工具

在「节点管理 → 服务器工具 → 维护窗口」选择单台服务器或分组，预览本次覆盖的服务器和监控位置，再确认起止时间。窗口内继续采样、记录事件、执行命令和发布。同一主机上的有效窗口全部结束后，下一次采样若确认故障仍在，会补发一次通知。平时若多个位置同时因同一台主机 SSH 不可达而告警，可在通知里展开受影响的位置，并跳到各自的监控详情。

### 资源监控和配置对比（V1.2）

管理员可在「系统设置 → Linux 资源监控」开启后台 SSH 采样。新安装默认关闭，每台服务器默认参与，初始间隔 60 秒，历史保留 7 天。在服务器列表按分组、标签或资源占用查找目标，进入详情可切换挂载点、网卡以及近 1 小时或 24 小时趋势。CPU 和网络速率需要两次有效采样。

在服务器列表打开「配置对比」，选择全部成员均为服务器的节点组，或自行勾选多台服务器。选择参考机和要核对的字段后即可盘点，例如只核对内核和 Docker 版本。管理员和运维员可发起采集。对于经常检查的分组，可以从盘点结果确认一台机器的配置为分组基线，并设置定期采集。每份报告都保留当时的基线版本和成员，可回看或导出。

报告按主机列出符合、偏离和未知，展示各字段的基线值、本次值和上次成功值。离线主机保留上次成功记录。可从报告打开服务器详情。运维方案中还可直接运行文件系统容量与 inode、构建工具版本、时间同步、文件句柄与进程限额四个巡检模板。

### SSH 接入

1. 凭据中心创建 SSH 密码或 SSH 私钥凭据。
2. 在「节点管理 → 服务器工具 → 接入服务器」填写地址、端口、SSH 用户和凭据，点击探测 SSH 指纹。探测只读取主机公钥。
3. 用可信 `known_hosts` 或服务器控制台结果核对显示的指纹，确认接受后保存并验证登录。例如，探测结果显示 `ssh-ed25519` 时，可在服务器控制台运行 `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub -E sha256` 核对。
4. 指纹变化时先核实服务器，再使用「核对 SSH 指纹」接受新的指纹。状态代表最近一次连接结果。
5. 在运维命令中打开交互终端，或在「执行任务」编写脚本、选择已有运维方案及其版本。核对参数和目标后执行，到任务中心查看各服务器的退出码与日志。

系统不会自动信任未知主机。确认命令后，任务保留当时的地址、用户名、凭据引用和指纹。派发前会再次检查 SSH 身份和授权，身份发生变化时阻止未派发的操作。凭据在执行时按需解密。移除服务器后仍保留历史。被服务器、网关、仓库或任务引用的凭据不能删除，可以禁用。

取消或超时会请求终止 SSH channel，但无法保证服务器上的派生进程全部停止，需检查远程状态。Worker 异常后不自动重跑不确定的操作。批量命令和运维方案按并发额度独立派发各台服务器。显式串行并设置 `STOP` 时，一台失败会停止派发后续目标。

## 配置与部署

配置项见 [.env.example](.env.example)。生产和新开发目录使用持久的 64 位十六进制 `ENCRYPTION_KEY`。非生产模式可读取既有的 `DATA_DIR/config/encryption.key`。首次安装也可用以下命令单独生成密钥。

```powershell
node -e "console.log(require('crypto').randomBytes(32).toString('hex'))"
```

将结果写入本地 `.env`，不要提交；丢失主密钥将无法解密凭据。数据库和日志保存在 `data/`，均已忽略。当前只支持 `key_version=v1`，多版本密钥轮换待实现。

```powershell
docker compose up -d --build
```

Compose 默认监听 `127.0.0.1:3000`，使用命名卷保存数据。可用 `PORT` 更换宿主机端口。若经 HTTPS 反向代理访问，设置 `COOKIE_SECURE=true` 并保留请求 Host。

PostgreSQL 在 `.env` 中设置：

```dotenv
DATABASE_CLIENT=postgres
DATABASE_URL=postgresql://veyops:password@db.example.internal:5432/veyops
```

Go 版本使用纯 Go SQLite 驱动和 pgx，TypeScript 对照环境使用 Kysely、`better-sqlite3` 和 `pg`。两种数据库共享业务表和版本化迁移。默认 SQLite 使用单 Worker。Docker Compose 从 `.env` 读取相同的 `DATABASE_CLIENT` 和 `DATABASE_URL`，其中数据库主机名必须能从容器访问。如果数据库在同一个 Compose 网络内，可用数据库服务名作为主机名。

切换数据库只会切换连接，现有数据保留在原库。PostgreSQL 账号需对应用所在 schema 有建表权限。交接时只保留一个执行方，核对 `DATA_DIR`、`ENCRYPTION_KEY` 和时钟。

管理员可在「系统设置」修改目标端工作根目录、单批运维并行目标数和单台服务器的共享任务并发。单批运维默认同时执行 10 台服务器，支持设置为 1–100。同服务器的运行按入队顺序分配执行槽，不同服务器分别调度。日志随任务记录保留。删除已结束的任务或执行流运行记录时，其日志一并清理，已登记的产物和审计仍可查询。

### Go 版备份与恢复

管理员可在「系统设置 → 备份管理」创建、校验和下载备份。停机恢复使用 `./start.sh backup restore 备份目录`，该命令不会启动 Worker。恢复到隔离的新库和空数据目录，核对任务与远端结果后再启动。命令示例见[备份与恢复](docs/BACKUP.md)。

### 执行端和回退

每次只启动一个 Go 实例。检查 `/readyz/worker` 和 `/readyz/modules` 确认可用。出现排队时核对任务、租约和远端回执。未明结果须人工核实。旧版不能直接读取升级后的库。需要回退时先停止并保存现场，在独立空目标恢复升级前备份，核对变更和单一执行权后再切换。详见[备份与恢复](docs/BACKUP.md)、[升级与回退](docs/go-install.md#回退)。

## 测试与验证

迁移 Jenkins 作业前，先按[项目迁移清单](docs/jenkins-migration.md)盘点依赖、审批和写入范围。[双轨试点与重跑步骤](docs/jenkins-migration-pilot.md#重跑)提供双数据库回归命令，以及在临时 Jenkins、Gitea 和 Web 上验证交接与退回的方法。

[默认 CI](.github/workflows/go-native.yml) 使用干净工作区。根目录执行以下命令，`npm test` 会构建 Go、React 和 Agent，运行页面逻辑测试、模块检查与 Go 全包测试。默认只运行不需要外部服务的测试。

```sh
npm ci
npm run lint
npm test
```

需要双库验证时，在命令环境中设置 `VEYOPS_TEST_POSTGRES_URL` 指向可创建临时数据库的专用集群，安装与数据库同主版本的 `pg_dump` 和 `pg_restore`。不要传入生产连接。Linux 上可指定 `VEYOPS_CHROMIUM_EXECUTABLE` 后运行 `npm run test:browser` 和 `node tools/platform/native-start.cjs`，验证执行图、模块、可选 Agent、开发代理及重复启动。原始 API、Worker、Docker 和升级夹具的对应关系、复验命令及保留理由见[旧版验证与退出清单](docs/legacy-validation.md)。旧版对照独立安装，不能在节点库上执行。

已在 Linux 的隔离 Compose 项目中验证 SQLite 和 PostgreSQL 17 空库安装、首次改密、容器重建和备份恢复。恢复后检查了迁移记录、凭据解密、任务日志和产物 SHA-256。两个环境还用同一提交从不同子目录并发构建到同一 Registry 仓库，验证了各自的镜像标签、Digest 和实际运行内容。

经用户授权，于 2026-11-11 完成了 v0.1 的 [只读 SSH 验证](docs/验证报告.md)，以及 v0.2 在专用 `/tmp` 目录和新建容器中的 [构建部署验证](docs/v0.2验证报告.md)。未停止或重启已有业务服务。临时数据库与默认首次初始化库分离；源码和文档不包含服务器密码或真实 API Key。

## 目录

```text
cmd/veyops/             Go 服务与离线维护入口
internal/               Go API、任务执行、存储和远端适配
apps/agent/             可选 TypeScript 模型进程
apps/api/src/           旧版 API 与对照环境
  core/                  配置、数据访问、迁移、HTTP 规范
  infrastructure/ssh/    统一 SSH、流式脱敏、多目标执行
  modules/               认证、凭据、服务器、项目、任务、命令、方案、审计
  tests/                 API、任务与 SSH 协议测试
apps/web/src/            React 管理界面
docs/                   需求梳理、API、验证与后续工作
examples/               独立测试项目源码和历史验收配置
tools/acceptance/       手动验收与历史版本复测脚本
data/                   本地运行数据和验证文件（Git 忽略）
```

Go 核心由 `serve --standalone` 启动内嵌 Worker。旧版对照工具与默认发布物分开构建。

要测试多语言构建、前后端打包或镜像交付，可从 [测试项目示例](examples/README.md) 选择独立仓库素材。

### Docker Engine 连接与验收

在服务器编辑页选择 Docker Socket 路径。系统引擎通常使用 `/var/run/docker.sock`，rootless 引擎通常使用 `/run/user/<UID>/docker.sock`。远端使用已登记的 SSH 账号和主机指纹，账号需能访问该 socket，SSH 服务需支持本地 Unix socket 转发。Go 核心通过 Docker SDK 与 daemon 协商共同的 Engine API 版本。连接错误时可以从服务器的 SSH 权限、转发设置和 socket 所属用户入手排查。

Go 版使用登记的 socket 连接远端 Engine。默认 Compose 不挂载管理机的 Docker socket。涉及原管理机的历史镜像重建与核验时，还需验证原引擎和凭据可用。旧版隔离构建引擎使用 `WEBHOOK_BUILD_DOCKER_SOCKET`，与当前执行流的远端构建分开配置。

离线镜像发布会按已登记的镜像 ID 导出，在目标引擎导入单平台镜像后，核对原始 ID 和平台，再绑定发布标签。若目标存储后端无法复现该 ID，任务停止并保留原有标签。对于同时推送到 Registry 的产物，可使用其不可变 digest 发布。

在已授权的 Linux 测试引擎上执行 Go 只读验收，核对 daemon 身份、容器和镜像清单。

```sh
VEYOPS_TEST_ENGINE_SOCKET=/var/run/docker.sock go test -count=1 -run '^TestLiveInventory$' ./internal/dockerinventory
```

以下命令运行 TypeScript 对照测试。

```sh
npm run compat:build
export NODE_PATH="$PWD/apps/api/node_modules"
TEST_DOCKER_SOCKET=/var/run/docker.sock node --test apps/api/dist/tests/docker-engine.test.js
```

在专用测试 daemon 上额外设置 `TEST_DOCKER_IMAGE=busybox:1.36.1`，同一命令会拉取测试镜像，启动 TTY 与非 TTY 两种短生命周期容器，检查退出状态和两种日志格式，再按容器 ID 清理。
