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
