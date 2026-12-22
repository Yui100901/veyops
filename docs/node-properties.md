# 设备属性和操作核实

## 定义与接入

节点模板的接入字段仍用于地址、凭据引用等静态配置。它们与每次变化的实测属性分开维护。进入节点管理的能力定义，新建上报能力版本，选择整包快照或增量更新。已发布版本的字段不能原地变更。设备升级时先在新版本验证线路和映射，再切换绑定和对应身份。

下面的上报能力使用已有的 `light.dim` v1。先发布该动作，输入为整数 `level`、单位 `%`、取值范围 0–100。设置项只接受同类型、同单位、取值范围兼容的非敏感数值、枚举或布尔参数。设备文本和秘密值不能成为设置项。

```json
{
  "id":"light.readings", "name":"灯具状态", "state":"PUBLISHED",
  "direction":"REPORT", "adapter":"INSTANCE", "permission":"DEVICE",
  "policy":{"reportMode":"DELTA"},
  "fields":[
    {"key":"power","label":"电源","type":"boolean","property":"STATE"},
    {"key":"temperature","label":"温度","type":"number","unit":"°C","property":"METRIC","intervalSeconds":30},
    {"key":"brightness","label":"亮度","type":"integer","min":0,"max":100,"unit":"%",
      "property":"SETTING","setBy":{"key":"light.dim","version":1,"parameter":"level","withinSeconds":120}}
  ]
}
```

## 读数规则

- 未配置模式或旧版本使用 `SNAPSHOT`。必填字段必须出现，可选字段缺失即 `MISSING`。`DELTA` 仅更新给出的字段，单次可省略其他所有字段，包括整包必填项。显式清除用 `"data":{},"clear":["temperature"]`。同一字段不能在数据与清除列表中同时出现。
- 时间均为 Unix 毫秒。按节点、能力、版本和字段分别比较采集时间。同毫秒用字典序较大的消息编号决定当前值，后到的同毫秒消息不产生第二次实时输入。重复原文返回第一次的接收时间，编号相同而采集时间、值或质量等内容不同则冲突。
- `quality` 可逐字段给出 `GOOD`、`UNCERTAIN` 或 `BAD`。清除、缺测、质量不良和过期都有独立标记。超过两个采样周期即过期。字段周期 1–86400 秒，未填沿用能力绑定周期。只更新温度不会延长湿度的有效期。
- `GET /nodes/{id}/reports` 的 `series[].properties` 给出各字段的来源、采集和接收时间、质量和新鲜度。`items[].advanced` 列出推进的字段，`live` 仅包括时间严格推进、采集不晚于接收且仍新鲜、质量良好、非保留及非历史的字段。补传可以更新展示，不能驱动实时操作。包时间不能代替字段时间。
- 通过 [HTTPS](node-api.md)、[MQTT](mqtt.md) 或 [WSS](device-wss.md) 使用相同的字段规则。以 HTTPS 为例，将下例的操作编号换为实际下发的编号，采集时间换为设备实测时间。MQTT 或 WSS 还需发送 `"type":"REPORT"`。

```json
{"messageId":"light-932","observedAt":1797948002200,"capability":{"key":"light.readings","version":1},"operationId":"op-7","data":{"brightness":80},"quality":{"brightness":"GOOD"}}
```

## 从 50% 调到 80%

提交控制时，在同节点已绑定的设置项记录 80% 的期望值和逐目标操作编号。等待下发、设备受理、执行进度和成功回执都不改写 50% 的实测值。节点详情在对应字段下展示最近的期望与核实结果，展开可看同一版本每项至多十次记录和对应操作。

核实要求同一节点、同一报告版本和字段、明确关联已发操作编号、符合实时样本条件、采集和接收均在发送后且未超过核实时限。只采信第一次符合条件的实测。等值为 `VERIFIED`，异值为 `MISMATCH`。未收到合格样本时区分等待实测、已被新下发覆盖和超时。历史操作保留自身证据。核实不覆盖真实任务结论，失败、不一致或超时均不自动重发。

## 在上报时判断属性规则

在项目授权中，持有“订阅事件”授权的账号可展开“属性触发规则”。从已授权的上报字段中选择一个，按值变化或数值的高、低阈值判断。节点组沿用授权时固定的成员与能力版本，每个成员单独计时。按项目和授权隔离，撤权、成员变化、角色失效后停止判断。需要同时启用属性、事件和项目模块。

例如为冷库温度配置如下条件，提交到 `POST /api/v1/projects/{projectId}/resources/grants/{grantId}/property-rules`。

```json
{
  "enabled": true,
  "condition": {
    "field": "temperature",
    "mode": "HIGH",
    "threshold": 30,
    "recovery": 28,
    "durationSeconds": 180,
    "reminderSeconds": 1800,
    "reentrySeconds": 120
  }
}
```

| 条件 | 判断与结果 |
| --- | --- |
| 高温 | 首次高于 30 ℃ 开始计时，后续样本不高于 30 ℃ 会打断计时。连续满 180 秒的第一条高温样本发出 `property.triggered`。 |
| 恢复 | 仅在低于 28 ℃ 时发出 `property.recovered`。等于 28 ℃ 仍在告警周期内。恢复后需满足 120 秒重入间隔和新的持续条件。 |
| 提醒 | 未恢复且高温持续，距上次触发或提醒至少 1800 秒时，发出 `property.reminder`。采样时间和接收时间都要达到间隔。设为 0 可关闭。 |
| 低温 | `LOW` 使用严格小于和严格大于判断，恢复值必须高于触发值。 |
| 变化 | `CHANGE` 不填两个阈值，提醒为 0。首个值作基准，新值连续保持指定时长后发出 `property.changed`，以最后一次确认的值为新基准。 |

同值且采样时间推进的样本可以延续计时。重复或乱序不能延长时间。每次判断只接受质量良好、采样不晚于接收且在两个采样周期和 120 秒实时窗口内的样本。整包缺测、显式清除、时钟超前、保留快照、历史补传、无效质量及超时会中断当前计时。增量包省略字段不会刷新它。超过两个采样周期的沉默会失效，保留未恢复的告警，不推断恢复或补发提醒。下一次检查时间只表示可检查的时间点，触发和恢复都必须由新样本确认。

同一路径 `GET` 返回字段、修订和成员状态，包括最近消息、持续起点、周期、最近事件、下次检查时间和原因。`PUT /{ruleId}` 需另带 `expectedRevision`，修改或启停会增加修订并重置计时，不追算旧样本。停用后可用 `DELETE /{ruleId}` 删除。已发出的事件保留原规则编号、修订、周期、字段和来源消息，可在事件时间线查看。规则判断、事件和投递记录与上报一起提交。

## 复验

- `TestPropertyRuleSynthetic` 在每个数据库中用可控时钟写入 1 万条正常上报，再注入四次持续超限和一次恢复，检查无多余事件、运行或任务。`node tools/platform/property-rules.cjs` 检查受限账号、阈值、变化、停用和撤权。

- `go test -race -count=1 ./internal/control -run 'Test(Property|NodeReport)'`，配置 `VEYOPS_TEST_POSTGRES_URL` 以同时验证 PostgreSQL。
- 构建前端及 Go 主程序，将绝对路径传给 `VEYOPS_BINARY` 并设置 Chromium 和 Playwright 路径，运行 `node tools/platform/properties.cjs`。在两个隔离数据库上使用 TLS Broker 和独立模拟灯进程，验证命令、回执、旧样本、真实上报、桌面与窄屏显示以及重启。原温湿度样例由 `node tools/node-management/reports.cjs` 复验。
