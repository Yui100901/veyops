# 节点 API

独立 Go 服务使用 `/api/v1` 前缀。用户请求沿用登录会话，响应为 `{ "data": ... }`。失败时读取 `error.message`、`error.details.field` 或 `error.references`。写操作发送 JSON 对象，未填写的可选项请省略。重复键、空值、未知结构及越界参数会被拒绝。指定范围账号继续通过授权工作台访问获准资源。

## 一号机房接入顺序

1. 管理员先发布以下三项能力和两个类型。`iot` 是预置的「物联设备」分类。将类型、能力的 ID 和版本作为稳定引用。
2. 接入温湿度计和两个插座。保存响应中的节点 ID。绑定网关及身份时使用最新的节点修订，每次变更后重新读取。
3. 为温湿度计发放上报令牌并发送读数。为插座登记网关、绑定独立的外部编号，按节点和动作分别发放回执令牌。密钥请经安全渠道交付。
4. 建立「机柜供电」组，核对共同动作和参数范围，再按下文预览并确认「设置通断」。将传感器加入同一个组后，整组控制应立即不可用。可用新的「一号机房」混合组来浏览全部对象，保留原组用于控制。

## 分类、类型和能力

| 路径 | 方法 | 用途 |
| --- | --- | --- |
| `/node-categories` | GET、POST | 全部分类，或用 `id`、`name` 创建一级分类 |
| `/node-categories/{id}` | PATCH、DELETE | 重命名或删除未使用的自定义分类 |
| `/node-types`、`/node-capabilities` | GET、POST | 列出所有版本，或按稳定 ID 创建版本。版本从 1 顺序递增 |
| `/node-types/{id}` | PATCH | 变更显示名称或分类。传 `expectedRevision`，取列表中的 `typeRevision` |
| `/node-types/{id}/{version}`、`/node-capabilities/{id}/{version}` | GET、PATCH、DELETE | 查看、编辑草稿、发布、停用或删除无引用版本 |
| 上述可删除路径追加 `/references` | GET | 管理员查询引用该定义的分类成员、模板或节点 |

管理员负责写入。PATCH 携带 `expectedRevision`，值为读取时的 `revision`，冲突返回 409。DELETE 可附加同名查询参数。新版本默认 `DRAFT`。用 `state` 发布为 `PUBLISHED`，此后只允许停用为 `DISABLED` 或重新启用，改动结构请另建版本。发布不会自动修改已有节点。

能力通过 `id` 和 `version` 标识。如下三个示例分别 POST 到 `/node-capabilities`。

```json
{
  "id": "power.set", "version": 1, "name": "设置通断", "state": "PUBLISHED",
  "direction": "ACTION", "adapter": "GATEWAY", "permission": "OPERATOR", "batch": true,
  "fields": [{ "key": "on", "label": "通电", "type": "boolean", "required": true }],
  "result": []
}
```

```json
{
  "id": "climate.report", "name": "上报温湿度", "state": "PUBLISHED",
  "direction": "REPORT", "adapter": "HTTPS", "permission": "DEVICE",
  "fields": [
    { "key": "temperature", "label": "温度", "type": "number", "unit": "°C", "required": true },
    { "key": "humidity", "label": "湿度", "type": "number", "unit": "%", "min": 0, "max": 100, "required": true }
  ]
}
```

```json
{
  "id": "power.offAfter", "name": "定时关闭", "state": "PUBLISHED",
  "direction": "ACTION", "adapter": "GATEWAY", "permission": "OPERATOR", "batch": true,
  "fields": [{ "key": "minutes", "label": "等待分钟", "type": "integer", "unit": "分钟", "min": 1, "max": 60, "required": true }]
}
```

自定义控制动作可选 `ADMIN` 或 `OPERATOR`，仅允许调用已登记的网关。上报身份独立，不支持批量或控制回执。内置的 `server`、`server.exec` 和 SSH 适配器受保护。

以下示例 POST 到 `/node-types`。默认能力必须引用确定的已发布版本。摘要由默认上报能力的 ID 和字段键组成，最多六项。

```json
{
  "id": "sensor", "name": "温湿度计", "categoryId": "iot", "state": "PUBLISHED",
  "fields": [{ "key": "zone", "label": "位置", "type": "text" }],
  "defaults": [{ "id": "climate.report", "version": 1 }],
  "summary": [{ "id": "climate.report", "key": "temperature" }, { "id": "climate.report", "key": "humidity" }]
}
```

```json
{
  "id": "plug", "name": "智能插座", "categoryId": "iot", "state": "PUBLISHED",
  "defaults": [{ "id": "power.set", "version": 1 }, { "id": "power.offAfter", "version": 1 }]
}
```

字段 `type` 支持 `text`、`boolean`、`integer`、`number` 和 `enum`。数值可设置含端点的 `min`、`max` 及 `unit`。枚举列出 `options`。仅类型接入字段可用 `credential` 引用凭据。凭据不允许默认值。其他字段的 `default` 需满足相同约束。上报与动作结果仅按实际收到的数据记录，缺测不填默认值。

## 节点实例

- `GET /nodes` 支持 `q`、`categoryId`、`typeId`、`groupId`、可重复的 `tag`、`state`、`page`、`pageSize`。条件取交集。未分组用 `groupId=ungrouped`。页码从 1 开始，每页默认 30，最多 100。返回 `items`、`total`、`page`、`pageSize`。已移除节点不进入目录。
- `POST /nodes` 按指定的 `typeId` 和 `typeVersion` 接入，从模板复制默认能力。服务器的 `server` 对象沿用原 SSH 地址、登录用户、凭据、指纹确认和 Docker 路径，仍可直接使用原 `/servers` 入口。设备不能保存此对象。
- `GET /nodes/{id}` 查看历史身份、状态、修订、组和实际能力。`PATCH /nodes/{id}` 需 `expectedRevision`。绑定按 ID 增量更新，关闭动作传 `enabled: false`。类型固定。暂停用 `state: "PAUSED"`，恢复用 `"ACTIVE"`。暂停保留成员，服务器同时退出旧版可操作主机集合。凭据轮换不恢复暂停节点。
- `POST /nodes/{id}/upgrade-preview` 传 `typeVersion` 和 `expectedRevision` 比对接入字段与默认能力。显式升级时将 `upgradeHash`、新版本、修订和完整属性一起传给 PATCH。新必填值缺失会阻止升级。
- `DELETE /nodes/{id}?expectedRevision=…` 检查引用后软移除并更新受影响的组。历史任务及成员快照不重写。

例如接入一台温湿度计。

```json
{
  "typeId": "sensor", "typeVersion": 1, "name": "温湿度计 01",
  "properties": { "zone": "机房" }, "tags": ["华东"],
  "bindings": [{ "id": "climate.report", "version": 1, "intervalSeconds": 60 }]
}
```

接入两台插座。向 `POST /nodes` 提交两次，第二次把名称改为「插座 B」，标签改为 `["机房","B"]`。下文动态群控按两个标签筛选插座 A。

```json
{"typeId":"plug","typeVersion":1,"name":"插座 A","tags":["机房","A"]}
```

实例自定义能力时，可以在 `bindings` 中单独追加已发布的版本。下例将定时关闭的范围从 1–60 分钟收窄到 1–30 分钟。

```json
{
  "expectedRevision": 1,
  "bindings": [{ "id": "power.offAfter", "version": 1, "limits": { "minutes": { "min": 1, "max": 30 } } }]
}
```

## 节点组

以下示例 POST 到 `/node-groups`，替换两个节点 ID。返回的组 ID 用于控制预览。

```json
{"name":"机柜供电","nodeIds":["<插座 A 的 ID>","<插座 B 的 ID>"]}
```

`GET /node-groups` 和 `GET /node-groups/{id}` 返回完整有序的 `nodeIds`、`memberCount`、类型分布 `types`、`composition`、`revision` 和 `memberRevision`。组构成可能为 `EMPTY`、`SINGLE_TYPE` 或 `MIXED`。暂停和待配置均计入成员，移除才退出分组。

`POST /node-groups` 提交 `name`、可选 `description` 和完整的 `nodeIds`。可以为空，最多 100 个不同的节点，重复 ID 保留首次位置。`PATCH /node-groups/{id}` 另传 `expectedRevision`。仅名称或说明变化不更新成员修订。删除使用 `DELETE /node-groups/{id}?expectedRevision=…`，先检查基线、计划和项目引用。原 `/server-groups` 仅支持空组及纯服务器组。保存成员不要求 SSH 配置。

组接口的 `commonActions` 只包含同版本、全员开启且允许批量的共同动作。数值与枚举按交集显示。每项的 `ready` 和 `blockedReasons` 表示当次就绪情况。组级 `canControl` 表示至少有一项可以执行。常见阻断码有 `EMPTY_GROUP`、`MIXED_TYPES`、`NO_COMMON_ACTION`、`INCOMPATIBLE_PARAMETERS`、`TARGET_NOT_READY`、`FORBIDDEN`、`PROTECTED_TARGET`。少一个成员或一个版本不一致都不会自动缩小目标。

### 服务器专属入口

| 入口 | 完整组检查与快照边界 |
| --- | --- |
| 命令、运维方案、计划、Agent | 统一解析组、项目和环境默认目标，再去重。检查 `server.exec`、SSH 和生产保护。提交后按原目标和权限执行。 |
| 固定主机选择 | 确认整组时调用 `POST /server-groups/{id}/resolve`，提交 `expectedMemberRevision`。成功后才保存有序的 `serverIds`。动态选择保留 `groupIds`。 |
| 文件分发 | 预览保留组、修订和顺序。确认时重查。盘点的显式子集也先验证原组。 |
| 维护窗口 | 检查完整的活动服务器组，确认后冻结名单。 |
| 发布、镜像、版本核对 | 通过统一目标解析或原有显式主机检查，并沿用各自的平台、发布保护和权限规则。 |
| 全局搜索和项目反查 | 原服务器组投影不返回混合组的局部名单。失效的动态组引用保留原因和组 ID，历史执行记录按快照展示。 |

可执行 `node tools/node-management/fixed-groups.cjs` 验证固定名单确认和动态组选择。需要可用的 Chromium 和 playwright-core，可用环境变量 `VEYOPS_CHROMIUM_EXECUTABLE` 和 `VEYOPS_PLAYWRIGHT_MODULE` 指定。

### 修改前确认影响

管理员向 `POST /node-groups/{id}/impact` 或 `POST /nodes/{id}/impact` 提交准备保存的完整 PATCH 正文。移除预览使用 `POST /nodes/{id}/remove-preview?expectedRevision=…`。返回 `groups` 中的前后完整构成、增减、顺序及共同动作，以及 `projects`、`schedules`、`baselines`、`frozen`。试写及其业务审计在同一事务中回滚。未结束任务或有效删除引用仍会阻止删除。

若 `confirmationRequired` 为真，确认后对原 PATCH 或 DELETE 增加查询参数 `impactHash`。摘要绑定操作者、全部成员及修订、身份、影响和关联引用。保存时重新计算，缺失或过期会返回 409 和 `error.details.impact`，仍须用户重新确认。原服务器组、服务器编辑、换指纹和移除路径也应用该检查。轮换或停用 SSH 凭据会直接暂停受影响的自动执行，避免阻碍紧急撤权。

成员变化、移除、暂停、相关能力或身份变化会暂停关联自动任务，跳过未确认的执行，保留原计划配置、基线及快照。恢复兼容不会自动启动计划。

- 运维计划沿用 `POST /operation-schedules/{id}/preview` 和 `POST /operation-schedules/{id}/enable`，后者提交重新审核的 `expectedConfigurationHash`。
- 基线保留 `pausedReason` 和 `pausedIntervalMinutes`。恢复时向 `POST /configuration-inspections/baselines/{group}/schedule/preview` 提交 `expectedVersion`、`expectedIntervalMinutes` 与 `intervalMinutes`，核对名单后 PATCH 对应的 `/schedule`，追加 `expectedTargetHash`。名单或身份变化须重新审核。

## 浏览器验收

在仓库根目录安装工作区依赖并构建 Web。以下脚本在回环地址启动真实的独立 Go 服务与临时 SQLite 库。它会生成随机主密钥、管理员和测试设备身份。测试结束后关闭服务和 SSH 测试端并删除临时数据。可用 `VEYOPS_NODE_SCREENSHOTS` 指定已有的专用截图目录。

```sh
npm run build -w apps/web
go build -o /tmp/veyops-nodes ./cmd/veyops
export VEYOPS_NODE_BINARY=/tmp/veyops-nodes
node tools/node-management/editor.cjs
```

使用 Chromium、playwright-core 和仓库的 ssh2 依赖。脚本依次检查定义、草稿发布、实例能力隔离、升级预览、冲突恢复、受限账号和原服务器接入流程。

配置好私有 IPv4 网卡和 OpenSSL 后，运行 `node tools/node-management/examples.cjs`，可用隔离 TLS 网关执行本文的 19 个 JSON 示例。程序会替换测试地址、节点编号、修订和时间，检查分批预览、动态标签、实际下发字段、读数、回执及可重试范围。使用 `bash tools/node-management/acceptance.sh` 可执行双库验收，另需独立 PostgreSQL 测试环境和升级前的二进制或对应 Git 历史。

## 节点目录与旧链接

- `#/nodes` 使用 `q`、`categoryId`、`typeId`、`groupId`、`state`、可重复的 `tag`、`page` 和 `pageSize`。各条件取交集。未分组用 `groupId=ungrouped`。
- `#/nodes?tab=groups` 管理节点组。组的 `members` 与 `nodeIds` 同序，包含暂停节点。筛选只影响目录。整组构成、数量和共同动作以组接口为准。
- `#/nodes?nodeId=…` 打开节点详情，`#/nodes?tab=catalog` 查看类型与能力。服务器原详情、指标、创建和项目返回地址继续有效。旧组已变为混合组时跳转到完整组。
- 全局检索支持 `NODE`、`NODE_GROUP`、`SERVER`、`SERVER_GROUP`。默认搜索每个对象只返回一次。指定范围账号依旧仅能访问授权工作台。

沿用浏览器验收环境运行 `node tools/node-management/directory.cjs` 以复现五节点机房、分组编辑、暂停计划、网络重试与旧链接验证。

## 受管网关和设备身份

只有全局管理员可访问下表。先在凭据中心创建独立的 `API_KEY`。平台下发只取加密保存的 `apiKey`，不用设备令牌。部署时在入口启用 HTTPS，为私有网关安装受信任的 CA。网关必须验证平台传来的 Bearer 凭据，并按登记的外部编号限制目标。

| 方法和路径 | 操作 |
| --- | --- |
| GET、POST `/node-gateways` | 列出配置和修订，或登记网关 |
| PATCH `/node-gateways/{id}` | 带网关 `expectedRevision` 更新地址、凭据引用、允许的操作或状态 `ACTIVE / DISABLED` |
| POST `/node-gateways/{id}/test` | 带网关 `expectedRevision`，只访问 GET `/health`，每网关每分钟至多 10 次 |
| GET `/nodes/{id}/access` | 获取节点修订、网关绑定及各用途身份状态，不回显令牌或摘要 |
| POST `/nodes/{id}/gateway` | 用 `gatewayId`、`externalId` 和节点 `expectedRevision` 绑定，解除时只传 `detach: true` 和修订 |
| POST `/nodes/{id}/identities` | 指定能力、用途、操作及节点修订，签发、轮换或停用令牌 |

登记示例将平台的 `on` 字段映射为网关的 `enabled`。只允许静态操作名与逐字段重命名。服务器命令仍走 SSH。

```json
{
  "name": "南楼", "origin": "https://gateway.example.com:8443", "address": "10.20.1.30",
  "credentialId": "<凭据 ID>",
  "operations": [
    { "id": "power.set", "version": 1, "operation": "relay.set", "parameters": { "on": "enabled" } },
    { "id": "power.offAfter", "version": 1, "operation": "relay.timer", "parameters": { "minutes": "delay" } }
  ]
}
```

源站只包含 HTTPS、主机和可选端口。服务端直连登记的 IP，按主机名校验证书，要求 TLS 1.2 以上，不使用代理或跟随重定向。总超时 5 秒，请求及响应正文各限 32 KiB。仅使用 GET `/health` 和 POST `/actions`。前者期望 2xx，后者须按操作 ID 提供明确结果或受理状态。

为插座 A 向 `POST /nodes/{id}/gateway` 提交下例。插座 B 更换节点 ID 和外部编号。用 `GET /nodes/{id}` 返回的最新 `revision` 替换 `expectedRevision`。

```json
{"gatewayId":"<网关 ID>","externalId":"slot-a","expectedRevision":1}
```

直接上报无需配置网关。下例通过 `POST /nodes/{id}/identities` 为传感器发放上报令牌。插座绑定后，将 `id` 分别换为 `power.set` 和 `power.offAfter`，`purpose` 换为 `RECEIPT`，为每台设备的每个动作发放单独的回执令牌。

```json
{"id":"climate.report","version":1,"purpose":"REPORT","action":"ISSUE","expectedRevision":1}
```

`ISSUE` 和 `ROTATE` 只在本次响应返回 `data.token`，请安全交付。设备使用 `Authorization: Bearer <token>`。平台只保存摘要。轮换或 `DISABLE` 后原令牌失效。重新绑定、更换网关地址、凭据引用或操作映射、停用网关会撤销相关回执身份。轮换下发密钥会改变网关修订，原确认预览失效。上报与回执按节点、能力版本和用途隔离。每项身份每分钟至多 120 条，设备入口每个来源地址每进程每分钟至多 1200 次，超限返回 429。

本地验收可运行 `node tools/node-management/gateways.cjs`。它需要私有 IPv4 接口和 OpenSSL，临时签发隔离证书，在独立实例上验收网关配置、健康检查、上报和回执身份管理，不操作真实设备。

## 上报、最新值与历史

以下为默认整包快照。要按字段配置增量、清除、质量和设置项，请看[设备属性和操作核实](node-properties.md)。

设备通过 HTTPS 向 `POST /nodes/{id}/reports` 发送不超过 32 KiB 的 JSON。使用该节点、该版本的上报令牌。用户会话、控制密钥和回执身份不能代替它。示例的 `observedAt` 需替换为实际采集时的 Unix 毫秒时间。

```json
{
  "messageId": "climate-01-1042",
  "capability": { "key": "climate.report", "version": 1 },
  "observedAt": 1797908400000,
  "data": { "temperature": 23.6, "humidity": 48 }
}
```

- 字段及单位由能力版本定义，设备发送原始标量。未知字段、类型不符、缺少必填值、湿度越界、未来超过 2 分钟或超过 30 天的采集时间均拒绝写入。缺失的可选值标为缺测，不填默认值。
- 成功返回 200，含 `messageId`、`observedAt` 和 `receivedAt`。历史保留期内按节点与消息编号去重，完全相同的重试返回原结果，改内容重用编号返回 409。首次写入的补传数据更新通信时间，重复消息不更新时间。上报不改变控制配置，也不会完成任务。
- 最新值按节点、能力键、版本单独维护。较晚的采集时间优先，同一毫秒按较大的消息编号确定。超过两个期望周期为 `STALE`，其余有数据的为 `FRESH`，从未收到数据为 `NEVER`。默认周期为 300 秒。
- 登录后用 `GET /nodes/{id}/reports?capability=climate.report&version=1&limit=40` 查询。可用 `from` 和 `to` 指定包含端点的采集时间，`limit` 默认为 50，最多 200。返回的 `items` 按采集时间、消息编号倒序，下一页原样携带筛选条件并传 `cursor=上一次的 nextCursor`。独立的 `series` 提供当前与历史版本各自的最新值和字段定义。列表的 `summary` 按节点模板配置的字段顺序展示。
- 内嵌 Worker 每分钟按批清理采集时间超过 30 天的历史，保留各版本最后一次读数。服务器仍使用原有监控采样和保留设置。浏览器回归见 `tools/node-management/reports.cjs`。

## 预览与确认动作

全局操作员可使用授予 `OPERATOR` 的动作，管理员还可使用 `ADMIN` 动作。指定范围账号继续使用授权工作台，不能调用通用动作接口。POST `/node-actions/preview` 只接受下例各字段。`target` 在 `groupId`、`nodeId` 和 `dynamic` 中选一项。不接受客户端拼出的成员名单。

```json
{
  "target": {"groupId":"<机柜供电 ID>"},
  "capability": {"key":"power.set","version":1},
  "parameters": {"on":true},
  "policy": {"strategy":"PARALLEL","maxParallel":2,"failurePolicy":"CONTINUE","receiptTimeoutSeconds":30}
}
```

- `policy` 可省略。默认并行 4 个，失败后继续。设备并发上限 10，回执时限 1–300 秒，默认 30 秒。`SEQUENTIAL` 串行时并发为 1，可指定 `STOP` 遇错停止。服务器 `server.exec` 沿用命令队列与生产保护，参数为 `command` 和 `timeoutSeconds`，并发上限 100，策略不带回执时限。
- 成功预览返回来源 `source`、完整有序 `members`、任务类型、能力版本、规范化参数、策略、`previewId` 和 `expiresAt`。有效期 5 分钟。预览不会接触目标设备。混合组、停用、缺身份、缺权限、空组和约束不兼容时不签发预览。
- 核对整组再 POST `/node-actions/execute`，正文仅为 `{"previewId":"<预览 ID>","confirmationId":"<一次生成的 UUID>"}`。成功返回 201 及 `taskId`、`taskType`。响应丢失时重用这两个编号。确认号限 16–100 个英文字母、数字、下划线或连字符。相同请求只接受一次，任务已删除或同号换内容返回 409。
- `error.details.reason` 为 `PREVIEW_STALE` 或 `PREVIEW_EXPIRED` 时，依照变化提示重新预览。普通上报不会令预览失效。设备 Worker 不可用时返回 503，未产生任务。确认成功后的成员变化不会改变快照。

### 分批放行

设备动作可选以下 `policy`。节点组的服务器命令同样支持首台验证和分批，使用 SSH 命令超时时间，须省略 `receiptTimeoutSeconds`。

```json
{"strategy":"BATCHED","canary":true,"batchSize":5,"maxParallel":2,"failurePolicy":"CONTINUE","successPercent":80,"receiptTimeoutSeconds":30}
```

1. 按本次预览的成员顺序冻结批次。`canary` 为真时先单独验证首台，只有明确成功才放行。其余每批 1 到 100 台，设备并发 1 到 10，仍受工作槽、网关连接和设备互斥限制。服务器并发 1 到 100，受现有连接容量和主机队列限制。
2. `successPercent` 为 1 至 100 的整数。用该批明确成功数乘以 100 与该批计划数乘以阈值比较，不舍入。示例的 11 台会分为 1、5、5，第二批 4 台成功且 1 台明确失败能继续，最终任务仍保留失败项。`STOP` 优先，失败后不再派发，已发送的操作继续等待结果。
3. 结果未明使本批进入 `PAUSED`，后续未发项标为取消。先核实实际状态，核实不自动放行。停止、取消、失去授权均保留已发记录。SSH 任务中断时保留已完成回执，未完成派发的目标需核查，其余未放行项取消。重启不会重做已发送操作。
4. 预览的 `batches` 和任务详情的 `nodeBatches` 使用从 1 开始的序号及起始位置。已决批次保存决定时的分子、分母、时间与原因。后续核实只更新逐项目标及任务结果。`node.action.batch.opened` 和 `node.action.batch.decided` 记录审计。设备显式失败项重试在选中子集上沿用策略并重新排批。SSH 使用原任务的逐台重试，只允许有明确失败退出码且 SSH 身份未变的目标，未放行或结果未知均不可重试。

### 动态群控

节点管理的「动态群控」使用单独的范围表单，不采纳当前列表的分页、搜索、勾选和状态过滤。相同的预览接口也支持以下请求。

```json
{
  "target": {"dynamic":{"typeId":"plug","groupId":"<同类型节点组 ID>","tags":["机房","A"]}},
  "capability":{"key":"power.set","version":1},
  "parameters":{"on":true}
}
```

- 类型必填，最多 20 个标签，按全包含匹配。指定组时先核对整组类型，再按组内次序匹配。全局操作员可省略组，结果按节点 ID 排序。使用项目授权时必须指定已授权的同一节点组，扩组后需重新授权。
- 范围内所有节点均须支持所选的已发布批量动作及版本，并通过绑定、参数交集和权限复核。未启用、暂停或版本不同均会阻止操作。0 个或超过 100 个匹配时拒绝，返回完整计数。可定位的阻塞项带有 `blockedTarget` 和从 1 开始的 `position`。
- 预览来源 `DYNAMIC` 记录规范化条件。确认时重算名单，核对节点、组及线路修订，生效后任务仅按本次有序快照执行。任务详情可回看当时条件。失败项重试始终按原任务的操作 ID 核对具体节点和设备身份。

## 网关派发、回执与核实

独立 Go Worker 就绪后才能受理设备动作。平台在发送前锁定任务租约、复核当前操作者、绑定、凭据和网关映射，写入 `DISPATCHING` 后向登记的网关 POST `/actions`。同一设备串行，单网关每分钟至多 240 个下发。网关需以 `operationId` 去重。以下请求将 `on` 映射为 `enabled`。

```json
{
  "operationId":"<本次操作 ID>", "gatewayId":"<网关 ID>", "nodeId":"<插座 ID>",
  "externalId":"slot-a", "operation":"relay.set",
  "capability":{"key":"power.set","version":1}, "parameters":{"enabled":true}
}
```

同步响应使用 2xx 并返回 `{"operationId":"<原操作 ID>","status":"SUCCESS","result":{}}`。明确失败填 `FAILED`。成功结果按能力的 `result` 校验。异步受理只返回 `{"operationId":"<原操作 ID>","status":"ACCEPTED"}`，然后使用本节点、本能力的回执令牌 POST `/node-actions/{operationId}/receipt`。

```json
{
  "gatewayId":"<网关 ID>", "nodeId":"<插座 ID>", "externalId":"slot-a",
  "capability":{"key":"power.set","version":1}, "status":"SUCCESS", "result":{}
}
```

- 相同结果幂等，矛盾结果返回 409 并留证。超时后的回执记录为 `LATE`。HTTP 错误、响应不完整、超时或进程中断后无法确定是否已生效，标为 `NEEDS_ATTENTION`，不会自动重发。
- 取消只停止未发送目标。恢复时仅 `PENDING` 且尚未发送的目标可被重新领取。已完成的目标保留实际结果。发出但未确认的目标保留核查提示。
- `GET /tasks/{id}` 的 `nodeAction`、`nodeTargets` 提供当时来源及逐节点记录。`GET /tasks/{id}/targets` 同样按原顺序返回。查看通知或任务中心了解汇总。已完成任务的未核实目标，管理员可在核对现场后 POST `/node-actions/{operationId}/resolve`，例如 `{"outcome":"FAILED","note":"现场确认继电器未闭合"}`。核实结论为 `SUCCESS` 或 `FAILED`。请勿在说明中粘贴凭据。
- 异常排查先核对任务和操作 ID。若接入信息失效，请检查凭据、设备编号和回执身份。待核实期间同一设备的新操作会被阻断。使用 `tools/node-management/worker.cjs` 验证隔离 TLS 网关、逐目标回执和独立运行交接。

## 找回确认结果和重试失败目标

确认请求超时后，页面只在当前标签页的会话存储中保留预览和确认编号。点击「查询原结果」会向 `POST /node-actions/confirmation` 提交与 `execute` 相同的两个编号。它不会创建任务。已受理时返回原 `taskId` 和 `taskType`，有效期内尚未受理返回 `{"taskId": null}`。若要继续提交，请复用原确认编号。确认号冲突、预览过期或原任务被删除时返回 409，先检查任务中心。

`GET /tasks/{id}` 与 `GET /tasks/{id}/targets` 在设备任务中按当前权限标识 `canRetry`。仅管理员或仍具有动作权限的全局操作员本人可重试。任务结束后，在「逐节点结果」勾选失败项并预览。也可 POST `/node-actions/retry-preview`。

```json
{
  "sourceTaskId": "<已结束的设备任务 ID>",
  "nodeIds": ["<原任务中明确失败的节点 ID>"]
}
```

- 只接受来源任务和明确选择的目标。服务端读取原来的加密参数、动作版本和策略，按原目标顺序重新核对当前绑定、参数约束和接入身份。原组改名、换人或后来成为混合组，均不会扩展这个名单。
- 有冲突的成功证据、已换绑到其他网关或设备、成功、取消、尚未核实、已被重试的目标都不能直接重试。名单含不合格项时整批拒绝。需要核实的目标应先由管理员检查现场结果。
- 核对预览后用新的一对编号确认。新任务的 `sourceTaskId` 指向来源任务，原失败目标的 `retryTaskId` 指向新任务。即使同时确认两份不同预览，同一条失败记录也只会产生一个后续任务。如果再次失败，从新任务继续操作。服务器命令沿用现有命令目标重试流程。
