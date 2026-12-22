# 模块化平台逐项验收

[总工单 #452](https://github.com/Yui100901/veyops/issues/452) 从[节点版 90e8a404](https://github.com/Yui100901/veyops/commit/90e8a4043343e93e2d614c4962196eb4ef3a7507) 开始。下表按工单列出实现、合并请求、可单独重跑的入口和关键断言。进入工单的「合并与验收」可查该阶段的完整范围。最后一批的合并版本和 CI 日志由 [#485](https://github.com/Yui100901/veyops/issues/485) 记录。不同版本的通过数不能累加。

## 从干净检出复验

本地环境为 Debian 13 amd64、Go 1.27.5、Node.js 24.22.3、npm 11.19.1、Git 2.56.1、Chromium 156、PostgreSQL 16.16 及同版本客户端。SQLite 使用 `modernc.org/sqlite v1.42.2`。GitHub 作业在各自日志中记录运行器与工具版本。

在有完整 Git 历史的一次性 Linux 目录运行。准备 OpenSSL、GNU tar、Git HTTP 后端、flock、realpath、可用的本机私网 IPv4 和 Chromium。由测试环境注入 `VEYOPS_TEST_POSTGRES_URL`，仅指向拥有建库权限的隔离实例。脚本创建独立数据库、临时密钥和本地监听器，并会停止或强制终止它们创建的进程。不要提供生产连接、现场令牌或原数据目录。

```bash
set -eu
: "${VEYOPS_TEST_POSTGRES_URL:?需要可丢弃的 PostgreSQL 实例}"
export VEYOPS_CHROMIUM_EXECUTABLE=/usr/bin/chromium
npm ci
npm run build
export VEYOPS_BINARY="$PWD/artifacts/veyops" VEYOPS_NODE_BINARY="$PWD/artifacts/veyops"
go run ./tools/modules -check
node tools/compatibility/inventory.cjs --check

# 表中单个 Go 用例和脚本的执行方法
node tools/node-management/test-database.cjs go test -race -count=1 -timeout 25m -v \
  -run '^TestWSSDevices$' ./internal/control
node tools/platform/wss.cjs
node tools/platform/mqtt.cjs
node tools/platform/mqtt.cjs --wss
node tools/node-management/examples.cjs

# 联合验收与历史恢复，分别使用一份干净检出复跑也可以
bash tools/platform/scenarios/acceptance.sh
npm run compat:build
bash tools/platform/recovery/acceptance.sh
```

表中 `Test…` 名称可替换上述 `-run` 正则中的用例名，确认日志中有对应的顶层 `PASS`。脚本名相对于 `tools/platform/`，用 `node` 运行并保留表中的参数。测试程序会构建临时 Broker 和设备客户端，也可指定同修订的 `MQTT_LAB` 和 `WSS_CLIENT`。历史接管保护与门户网关测试需要另建兼容工作区，详见[旧版验证清单](legacy-validation.md#从干净检出复验)。

## 工单、实现和复验入口

| 工单 | PR | 实现提交 | 复验入口 | 核对结果 |
| --- | --- | --- | --- | --- |
| [#453](https://github.com/Yui100901/veyops/issues/453) | [#486](https://github.com/Yui100901/veyops/pull/486) | [e510f53c](https://github.com/Yui100901/veyops/commit/e510f53ce2ff56ef3415da11068477c4b4782e50) | `go run ./tools/modules -check` | 检查依赖环、重复路由、SQL 与任务归属。新增跨模块依赖需显式登记 |
| [#454](https://github.com/Yui100901/veyops/issues/454) | [#486](https://github.com/Yui100901/veyops/pull/486) | [9f036105](https://github.com/Yui100901/veyops/commit/9f036105f30cb7563770d97c02affec945eb472b) | [`selection.cjs`](../tools/platform/selection.cjs) | 精简组合同时约束路由、任务领取和定时器，交接时拒绝缺少依赖的配置 |
| [#455](https://github.com/Yui100901/veyops/issues/455) | [#487](https://github.com/Yui100901/veyops/pull/487) | [a1f45439](https://github.com/Yui100901/veyops/commit/a1f454396a7a7588234bdb03db7c1c0f059433dc) | `TestResourceProviders` | 同 ID 的节点、服务、产物可区分。旧链接与受限账号的访问边界保留 |
| [#456](https://github.com/Yui100901/veyops/issues/456) | [#487](https://github.com/Yui100901/veyops/pull/487) | [91c15e8a](https://github.com/Yui100901/veyops/commit/91c15e8a685dae2ed316d4e33c663a41b84c248d) | `TestNodeEndpoints` | 同类型节点可走不同端点。旧 SSH 身份不变，线路变更后原预览失效 |
| [#457](https://github.com/Yui100901/veyops/issues/457) | [#487](https://github.com/Yui100901/veyops/pull/487) | [0d8c9065](https://github.com/Yui100901/veyops/commit/0d8c90659dee563079e41a5cc9a8900bd4d4eac1) | [`grants.cjs`](../tools/platform/grants.cjs) | 跨项目隔离读、订阅、控制和自动执行。撤权拦截未派发目标 |
| [#458](https://github.com/Yui100901/veyops/issues/458) | [#488](https://github.com/Yui100901/veyops/pull/488) | [af44a793](https://github.com/Yui100901/veyops/commit/af44a793a59a092022b69d577a4d30bef202debd) | `TestNodeMessages` | 冻结发送及回执线路。跨节点、跨协议和已失效的身份不能改写结果 |
| [#459](https://github.com/Yui100901/veyops/issues/459) | [#488](https://github.com/Yui100901/veyops/pull/488) | [2bb25e81](https://github.com/Yui100901/veyops/commit/2bb25e810fb613197921c9edec8086df553ca304) | [`mqtt.cjs`](../tools/platform/mqtt.cjs) | MQTT 5 经 TLS 上报与回执，验证主题隔离、重复、过期、重连及业务确认 |
| [#460](https://github.com/Yui100901/veyops/issues/460) | [#488](https://github.com/Yui100901/veyops/pull/488) | [ca0b3c0a](https://github.com/Yui100901/veyops/commit/ca0b3c0a66181cc1229cc973b38f8c2b741529e2) [a14478a8](https://github.com/Yui100901/veyops/commit/a14478a88e6b447729c7ccf177c2e619c2e5163d) | [`wss.cjs`](../tools/platform/wss.cjs)、`TestWSSDevices` | 原生 WSS 协商、进度、替换、心跳与未决对账。旧连接不能结算新操作 |
| [#461](https://github.com/Yui100901/veyops/issues/461) | [#488](https://github.com/Yui100901/veyops/pull/488) | [e48b3bcd](https://github.com/Yui100901/veyops/commit/e48b3bcd38f8394cb429506f8a8445c2fe254cac) | [`mqtt.cjs --wss`](../tools/platform/mqtt.cjs)、[`connectors.cjs --wss`](../tools/platform/connectors.cjs) | Broker 仅监听 WSS 时完成调光。错误路径和证书拒绝，重连无重复订阅 |
| [#462](https://github.com/Yui100901/veyops/issues/462) | [#489](https://github.com/Yui100901/veyops/pull/489) | [f6f57918](https://github.com/Yui100901/veyops/commit/f6f579184d7ca4af6bb83ba3705c1700163bf96f) | [`properties.cjs`](../tools/platform/properties.cjs) | 亮度从 50% 调到 80%。核对受理、进度、最终回执与独立实际读数 |
| [#463](https://github.com/Yui100901/veyops/issues/463) | [#489](https://github.com/Yui100901/veyops/pull/489) | [0b8d6b9b](https://github.com/Yui100901/veyops/commit/0b8d6b9bc153c5afc17906598bd6d65bdebf811c) | [`events.cjs`](../tools/platform/events.cjs) | 按键重投去重，消费者独立恢复，核对通知次数、追踪和项目时间线 |
| [#464](https://github.com/Yui100901/veyops/issues/464) | [#489](https://github.com/Yui100901/veyops/pull/489) | [4ea4f1f8](https://github.com/Yui100901/veyops/commit/4ea4f1f897182a25eaa0756fe2e56a4d51f246ef) | [`logs.cjs`](../tools/platform/logs.cjs) | 日志脱敏、断点续读、单次提取、回放与双会话撤权。服务复用原采集游标 |
| [#465](https://github.com/Yui100901/veyops/issues/465) | [#490](https://github.com/Yui100901/veyops/pull/490) | [6e5411f6](https://github.com/Yui100901/veyops/commit/6e5411f6e67dd412af453c17e6808e5437603fea) [8918aa12](https://github.com/Yui100901/veyops/commit/8918aa12d6d6d2a051f0adae9abbed18f35aaa10) | `TestRegisteredSteps` | 版本化步骤从草稿到执行得到 32.5。未知版本可定位，关闭再启用后可读原图 |
| [#466](https://github.com/Yui100901/veyops/issues/466) | [#490](https://github.com/Yui100901/veyops/pull/490) | [c3e26016](https://github.com/Yui100901/veyops/commit/c3e260160d139ef47e022135428dd6c8742baf1f) | [`flows.cjs`](../tools/platform/flows.cjs) | 无服务器、仓库或发布占位时，控制链可预览、入队、取消及查询历史 |
| [#467](https://github.com/Yui100901/veyops/issues/467) | [#490](https://github.com/Yui100901/veyops/pull/490) | [33639ed6](https://github.com/Yui100901/veyops/commit/33639ed6cca69aeddcc251d77feb4b5d433f79fd) | [`runtime-values.cjs`](../tools/platform/runtime-values.cjs) | 区分缺测、质量与类型。判断落库后修改读数，重建运行器仍沿原分支 |
| [#468](https://github.com/Yui100901/veyops/issues/468) | [#490](https://github.com/Yui100901/veyops/pull/490) | [0b2e91dd](https://github.com/Yui100901/veyops/commit/0b2e91ddd141d31288d475c5879cc567fdf3561e) | [`wait-controls.cjs`](../tools/platform/wait-controls.cjs) | 确认及有界迭代跨重启继续。拒绝重复确认、越界循环和迭代中的外部副作用 |
| [#469](https://github.com/Yui100901/veyops/issues/469) | [#491](https://github.com/Yui100901/veyops/pull/491) | [12172a38](https://github.com/Yui100901/veyops/commit/12172a38e0577c516c22e808deb58f7756a8d438) | [`dynamic.cjs`](../tools/platform/dynamic.cjs) | 102 个节点中筛出 12 个，跨端点冻结顺序。超限不截断，混合组不可过滤后群控 |
| [#470](https://github.com/Yui100901/veyops/issues/470) | [#491](https://github.com/Yui100901/veyops/pull/491)、[#494](https://github.com/Yui100901/veyops/pull/494) | [48bd744b](https://github.com/Yui100901/veyops/commit/48bd744b4e0a837921cdb96de374c5e8a7c1cf2b) [5ecbece2](https://github.com/Yui100901/veyops/commit/5ecbece2620402c658b8f27f82b29707e177fcf2) [d5f77e7c](https://github.com/Yui100901/veyops/commit/d5f77e7c0e65232af9553a1a922b5287927adbec) | [`batches.cjs`](../tools/platform/batches.cjs)、[`ssh-batches.cjs`](../tools/platform/ssh-batches.cjs) | 首台后分批，4/5 达到 80% 继续，结果未明时暂停。SSH 另验 11 个账号和逐台重试 |
| [#471](https://github.com/Yui100901/veyops/issues/471) | [#491](https://github.com/Yui100901/veyops/pull/491) | [a83a4857](https://github.com/Yui100901/veyops/commit/a83a4857d29d3b0736c77e3fb7b48077a493b0a1) | [`flow-actions.cjs`](../tools/platform/flow-actions.cjs) | 图内单台和群体动作关联来源、逐台结果及反向链接。撤权与伪造来源被拒 |
| [#472](https://github.com/Yui100901/veyops/issues/472) | [#491](https://github.com/Yui100901/veyops/pull/491) | [b0b96850](https://github.com/Yui100901/veyops/commit/b0b96850fd3b45c036a107bd0365aef83f1ca2ee) [77db7b1e](https://github.com/Yui100901/veyops/commit/77db7b1e9fd7ca398ed3bd1ae366ab39c62f8c6e) | [`observations.cjs`](../tools/platform/observations.cjs) | 异常、缺测、过期和恢复分别判断。维护期抑制通知，重启不重复发送 |
| [#473](https://github.com/Yui100901/veyops/issues/473) | [#492](https://github.com/Yui100901/veyops/pull/492) | [a813f5c5](https://github.com/Yui100901/veyops/commit/a813f5c559c8624c0ae3a19ca502b4280138473f) | [`entry-sources.cjs`](../tools/platform/entry-sources.cjs) | 按入口校验启动和重试。禁止手动时直调也拒绝，分支模拟不创建运行 |
| [#474](https://github.com/Yui100901/veyops/issues/474) | [#492](https://github.com/Yui100901/veyops/pull/492) | [1275b25a](https://github.com/Yui100901/veyops/commit/1275b25aefb2b833eca664b7e974bc3b63c81bbd) | [`property-rules.cjs`](../tools/platform/property-rules.cjs)、`TestPropertyRuleSynthetic` | 每库 10,000 条正常采样均未派发。持续 180 秒越限后一次触发、一次恢复 |
| [#475](https://github.com/Yui100901/veyops/issues/475) | [#492](https://github.com/Yui100901/veyops/pull/492) | [e6299b12](https://github.com/Yui100901/veyops/commit/e6299b1292059dfb82641cc5ff6a2ba91c648317) | [`event-flows.cjs`](../tools/platform/event-flows.cjs) | 同一事件可分别启动成功链与失败链。重投、撤权、暂停与设备反馈不引起重复动作 |
| [#476](https://github.com/Yui100901/veyops/issues/476) | [#493](https://github.com/Yui100901/veyops/pull/493) | [986ff3e4](https://github.com/Yui100901/veyops/commit/986ff3e4b12cb11307cb088718e41828d103fa72) [04a87868](https://github.com/Yui100901/veyops/commit/04a8786856e1f616b869d5e5a90ecad1a64e9119) | [`workspaces.mjs`](../tools/platform/workspaces.mjs) | 纯资源项目无需图或仓库。归档恢复、项目授权、旧仓库导入和执行图深链接可用 |
| [#477](https://github.com/Yui100901/veyops/issues/477) | [#493](https://github.com/Yui100901/veyops/pull/493) | [08586a3d](https://github.com/Yui100901/veyops/commit/08586a3db5c535c32845c81a0753d5875937ee68) | [`scenes.mjs`](../tools/platform/scenes.mjs)、`TestProjectSceneRooms` | 100 个房间共用一个图。500 个合成节点中两个房间各操作 4 台，换绑不改派在途目标 |
| [#478](https://github.com/Yui100901/veyops/issues/478) | [#493](https://github.com/Yui100901/veyops/pull/493) | [10d4534d](https://github.com/Yui100901/veyops/commit/10d4534dd31db9aeccf3115eec56c2dd5d171c0f) | [`operations.mjs`](../tools/platform/operations.mjs) | 固定发布版本和调用权限。验证递归拒绝、独立审批、取消和父子运行追踪 |
| [#479](https://github.com/Yui100901/veyops/issues/479) | [#494](https://github.com/Yui100901/veyops/pull/494) | [68bd3d34](https://github.com/Yui100901/veyops/commit/68bd3d344ee0a9bb33bcdb2f4294a2913c90b724) | [`monitor.mjs`](../tools/platform/monitor.mjs) | 无项目的采样、日志与告警恢复可用。只读角色无法下命令或重启服务 |
| [#480](https://github.com/Yui100901/veyops/issues/480) | [#494](https://github.com/Yui100901/veyops/pull/494) | [81e6dad6](https://github.com/Yui100901/veyops/commit/81e6dad63f18ef9f51bccf5ef71ddbda241b9844) | [`presets.cjs`](../tools/platform/presets.cjs) | 五套预设分别从空库启动，核实模块、路由、定时器和监听端口，重复安装不覆盖编辑 |
| [#481](https://github.com/Yui100901/veyops/issues/481) | [#494](https://github.com/Yui100901/veyops/pull/494) | [71bdd075](https://github.com/Yui100901/veyops/commit/71bdd075e5a89bc563677bae67c90f0e374b0267) [d5f77e7c](https://github.com/Yui100901/veyops/commit/d5f77e7c0e65232af9553a1a922b5287927adbec) | [`module-lifecycle.cjs`](../tools/platform/module-lifecycle.cjs) | 三项目标的尝试次数为 0、1、1。排空中强杀，接管后继续处理合法回执，撤权或超时不重发 |
| [#482](https://github.com/Yui100901/veyops/issues/482) | [#494](https://github.com/Yui100901/veyops/pull/494) | [23541a8c](https://github.com/Yui100901/veyops/commit/23541a8cf8e5bb56ba99c1a0186262862195e5db) | [`module-console.cjs`](../tools/platform/module-console.cjs)、[`module-catalog.cjs`](../tools/platform/module-catalog.cjs) | 引用变化使预检失效。直调、已开标签页、收藏、搜索、模板及 AI 工具同步受限 |
| [#483](https://github.com/Yui100901/veyops/issues/483) | [#495](https://github.com/Yui100901/veyops/pull/495) | [1ae43d71](https://github.com/Yui100901/veyops/commit/1ae43d710853f8e4ba749dfc3dc45b46ad9a9bca) [7d206bd2](https://github.com/Yui100901/veyops/commit/7d206bd2ff6a52a0dc108de946f86b6a14058f69) [b634cd87](https://github.com/Yui100901/veyops/commit/b634cd873ade36a4e6fd197584f35aa6f05371f5) | `node tools/compatibility/inventory.cjs --check` | 默认使用 Go 主机和 React。旧入口隔离，逐项对照、冻结回放和负载比较见下文 |
| [#484](https://github.com/Yui100901/veyops/issues/484) | [#496](https://github.com/Yui100901/veyops/pull/496) | [57ab8a78](https://github.com/Yui100901/veyops/commit/57ab8a786c4ed35180cfb50fc5001cbe9cbd0014) [b260f443](https://github.com/Yui100901/veyops/commit/b260f44312b662e1153584e82ebad207cd5f7ea1) [0d7b2a37](https://github.com/Yui100901/veyops/commit/0d7b2a379439d8081855cf5e5f3eeca2d6d55f98) [47f774b6](https://github.com/Yui100901/veyops/commit/47f774b65cf7a125ab66fa5cd4755642f4a9bcc4) | `bash tools/platform/scenarios/acceptance.sh` | 五场景各跑专用和完整预设，两库共 20 份证据。核对业务结果及实际派发次数 |
| [#485](https://github.com/Yui100901/veyops/issues/485) | 见工单 | [ff406927](https://github.com/Yui100901/veyops/commit/ff40692745408dd329abb937caaeb353863c078e) [de8a40d3](https://github.com/Yui100901/veyops/commit/de8a40d3c2968594f38d21e94aeb1c7c58006179) [693fbee2](https://github.com/Yui100901/veyops/commit/693fbee22cce8002d9cb88a3fc8726d76e4985c6) [ff340791](https://github.com/Yui100901/veyops/commit/ff340791bf6045dad115f59270546010041f4819) [b922c7e7](https://github.com/Yui100901/veyops/commit/b922c7e7c29b7a3ba6b45b9f2ee281ae155c2d3e) [bb7f1326](https://github.com/Yui100901/veyops/commit/bb7f1326dd23965c036c2991eb444150d6f30d4c) | `bash tools/platform/recovery/acceptance.sh` | 新装与两版升级，核对历史、安装清单、故障恢复、撤权及旧版独立回退 |

## 实际通过的验收

### 升级与接管

- [恢复脚本](../tools/platform/recovery/acceptance.sh) 从 Git 原提交构建服务器版 `31f7fb25` 和节点版 `90e8a404`。校验基线与 1–7 版共 29 个已发布文件，逐项比较原字节。29 个具名 Go 恢复测试在 `-race` 下通过，脚本对跳过、缺项或多出的同名用例报错。另用[接入示例](../tools/node-management/examples.cjs)实际执行 [API 文档](node-api.md)中 19 段 JSON，包括首台放行和多标签动态选择。
- SQLite 与 PostgreSQL 各自建立空库和旧库副本。运行 `full → operations → full`，核对两次重启后的账号、模块可见性和连续至 21 的迁移账本。服务器版保留 SSH 身份、组顺序、项目引用和计划。节点版用旧程序经 SSH、TLS 网关和真实 API 产生运行、审批、文件产物与回执。升级前后对照 [13 类历史记录](../tools/platform/recovery/checks.cjs)，复核角色权限及凭据用途，未新增控制授权。
- [中断演练](../tools/platform/recovery/interruption.cjs)在首台已受理、次台未发、组中新增第三台且子流程等待确认时终止进程。第二主机无法并行接管，等待原租约到期。恢复后未重新派发，迟到回执重复送达只增加一条证据。旧批次仍仅有两台。原确认只消耗一次，恢复正常温度再越限，两个触发周期共两对父子运行。另验订阅恢复、定时器单例、撤权和排空过程中断。
- [快照差异核对](../tools/platform/recovery/reconcile.cjs)在备份后撤权、轮换令牌、替换网关绑定并执行一次动作。保留新版现场，恢复副本后先隔离，对照变更并限制权限、更新绑定和身份。旧程序只连接升级前备份的独立恢复副本。没有重复设备动作。[节点升级](node-upgrade.md)和[平台接管](platform-upgrade.md)中的 18 条只读查询均在两库实际执行。

### 联合场景与兼容性

- [#496 场景作业](https://github.com/Yui100901/veyops/actions/runs/51139234998/job/157930197580) 核对了 20/20 份 JSON。两库分别以专用和全量安装完成签名推送至审批回滚、百台 SSH、独立监控、双机房跨协议联动、三台 WSS 客户端升级。百台中故意令一台失败，断言 99 个成功、1 个失败且仅该目标可重试。每组角色及证据见[五场景](platform-acceptance.md)，CI 产物保留 14 天，过期后按脚本重新生成。
- [#496 原生作业](https://github.com/Yui100901/veyops/actions/runs/51139234778/job/157930196791) 中前端 2/2，Go 顶层 492 通过、21 条件跳过、0 失败。[#495 原生作业](https://github.com/Yui100901/veyops/actions/runs/51133226902/job/157909198458) 为 491 通过、21 条件跳过、0 失败。后者还验证默认安装无旧 API 依赖。最终阶段另在本地复跑 27 组脚本，覆盖节点目录、网关、协议配置、控制链、场景、监控、各预设和动态启停。
- 协议专项用同一 Go 主机分别运行 `wss.cjs`、`mqtt.cjs`、`mqtt.cjs --wss`，双库均通过。故意配置错误的 TLS 证书和路径时连接被拒绝。恢复后核对一次订阅、跨设备回执拒绝、未决对账和凭据停用。HTTPS 网关与 SSH 另见[各协议操作说明](device-messages.md#协议与故障定位)。
- [旧套件](https://github.com/Yui100901/veyops/actions/runs/51133226756/job/157909197499) 515 项中 495 通过、20 条件跳过、0 失败。[冻结回放](https://github.com/Yui100901/veyops/actions/runs/51133226729/job/157909197903) 15/15，冻结版 `4757176a` 在两库各恢复两次。[日志与 SSH 对照](https://github.com/Yui100901/veyops/actions/runs/51133226773/job/157909197600) 完成 72 轮，12 组指标均未触发复核。旧库互读验证限双方支持的旧备份格式。

## 发现的问题与修复后复测

| 初次失败或缺口 | 修复及复测 |
| --- | --- |
| 匿名设备握手的拒绝行为与旧约定不一致 | `a14478a8` 复验匿名请求、真实 TLS 监听和明文入口拒绝 |
| 异步加载目录导致构建表单折叠，旧工作台深链接有遗漏 | `8918aa12`、`04a87868` 复跑 Chromium 的模板、画布、导入和历史跳转 |
| PostgreSQL 并发授权检查与站内通知外键发生锁冲突 | `77db7b1e` 复验并行启动和通知，`TestAuthorizationNoticeLock` 在 PostgreSQL 通过 |
| `pg_restore` 将版本 14 的批次约束展开，旧指纹比对误报 | `d5f77e7c` 只接受等价写法。实际转储恢复成功，边界从 100 改为 101 后仍拒绝 |
| SQLite 并发迁移一度报 `SQLITE_BUSY` | `ff406927` 在首条迁移 SQL 前有限等待写锁，可取消。`TestMigration` 和 `TestSQLiteMigrationLock` 以竞态检测连续运行三轮通过 |
| 默认安装清单未随旧备份保存，可能导致恢复时启用全量 | `de8a40d3` 验证新备份原样恢复、旧格式兼容、拒绝异常清单、符号链接、篡改和覆盖。外部清单须另存 |
| 旧门户通过 Go 网关读取交付状态时返回 500 | `deployment-config` 对照测试库缺少第 18 版的工作台表。测试初始化后、启动 Go 路由前执行迁移，原有 SQLite 和 PostgreSQL 用例均通过。恢复脚本要求两库各自成功且无跳过 |
| 旧打包列表缺少新增的升级与协议指南 | 两种 Linux 归档均验证校验文件、程序和前端。打包时检查文档相对链接。通过解压后的启动脚本备份、恢复监控预设，清单原字节与启用范围一致 |
| 接入文档已有 19 个示例，原断言仍计 17 个 | `bb7f1326` 补上动态筛选和分批执行两项，并使恢复作业校验完整数量 |

## 条件跳过

- 上述原生作业的 21 个顶层跳过包含 14 个需要 Docker 的测试、镜像换标、Gitea 两项、OpenSSH、受限文件系统和两个仅供子进程使用的入口。`TestProtectionScanChild` 与 `TestCrashWorkerFixture` 由 `TestProtectionScheduleRestart` 和 `TestRecoveryAfterProcessTermination` 按需拉起。另有 `TestAuthorizationNoticeLock/sqlite` 子用例只检查 PostgreSQL 行锁，SQLite 分支不适用。顶层与子用例分别统计。
- 旧套件的 20 个条件跳过按原日志保留。其中 15 项在 Docker 与 SSH 专项通过。本地另有 4 项通过，分别是局域网 HTTP 与 TLS、Go 工具回执去重、执行图配对和三台隔离容器的 PostgreSQL 异机恢复。未配置真实模型服务，外部模型故障修复用例未运行。#495 启用 6 个作业，#496 启用 3 个，各另有 5 个工作流入口按条件跳过。条件跳过、手动工作流和未提供服务的专项均不计为通过。

## 真实环境与未覆盖项

- [Docker 专项](https://github.com/Yui100901/veyops/actions/runs/51133226647/job/157909196883) 在 rootful 和 rootless 引擎下验证 14 个具名用例，含镜像、运行、下载、中断恢复及临时私库。本地另验[镜像换标](../.github/workflows/go-core.yml#L151-L167)、[Gitea 1.24.6 签名 Hook 与私有 LFS、OpenSSH 回环连接](platform-acceptance.md#结果范围)和 [96 MiB 文件系统](../.github/workflows/go-core.yml#L94-L100)。专项只对其日志中的用例有效。
- 复验使用真实 Go 处理器、数据库、SSH 与 TLS 连接。百台场景使用 100 个独立 SSH 监听器。签名推送的发件端、systemd、Broker、传感器、空调、插座、网关和屏幕是受控测试程序。结果不涵盖生产切换、厂商固件、实体断电及执行效果、跨区域弱网、生产容量或可用性承诺。恢复前仍须对照现场记录。
