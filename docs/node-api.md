# 节点 API

独立 Go 服务使用 `/api/v1` 前缀。用户请求沿用登录会话，响应为 `{ "data": ... }`。失败时读取 `error.message`、`error.details.field` 或 `error.references`。写操作发送 JSON 对象，未填写的可选项请省略。重复键、空值、未知结构及越界参数会被拒绝。指定范围账号继续通过授权工作台访问获准资源。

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

能力通过 `id` 和 `version` 标识。如下两个示例分别 POST 到 `/node-capabilities`。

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

实例自定义能力时，可以在 `bindings` 中单独追加已发布的版本。下例将定时关闭的范围从 1–60 分钟收窄到 1–30 分钟。

```json
{
  "expectedRevision": 1,
  "bindings": [{ "id": "power.offAfter", "version": 1, "limits": { "minutes": { "min": 1, "max": 30 } } }]
}
```

## 节点组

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

## 节点目录与旧链接

- `#/nodes` 使用 `q`、`categoryId`、`typeId`、`groupId`、`state`、可重复的 `tag`、`page` 和 `pageSize`。各条件取交集。未分组用 `groupId=ungrouped`。
- `#/nodes?tab=groups` 管理节点组。组的 `members` 与 `nodeIds` 同序，包含暂停节点。筛选只影响目录。整组构成、数量和共同动作以组接口为准。
- `#/nodes?nodeId=…` 打开节点详情，`#/nodes?tab=catalog` 查看类型与能力。服务器原详情、指标、创建和项目返回地址继续有效。旧组已变为混合组时跳转到完整组。
- 全局检索支持 `NODE`、`NODE_GROUP`、`SERVER`、`SERVER_GROUP`。默认搜索每个对象只返回一次。指定范围账号依旧仅能访问授权工作台。

沿用浏览器验收环境运行 `node tools/node-management/directory.cjs` 以复现五节点机房、分组编辑、暂停计划、网络重试与旧链接验证。
