# 执行链步骤

项目执行图的 `GET /projects/{project}/execution-graph/catalog` 返回 `steps`。步骤由编译进 Go 二进制的提供方按类型和整数版本注册。旧画布未写 `stepVersion` 时按 1 读取，`FUNCTION.operation` 在编译后仍为原来的类型。历史模块字段 `moduleVersion` 属于旧端口协议，不能充当步骤版本。

| 约定                                   | 使用方式                                                                               |
| -------------------------------------- | -------------------------------------------------------------------------------------- |
| `provider`、`type`、`version`          | 旧实现和新版本可同时保留，严格匹配，缺失时标出步骤 ID 和版本                           |
| `inputs`、`outputs`、`editor`          | 原生表单继续使用原节点字段，通用表单仅接受 `settings` 内声明的普通标量                 |
| `modules`、`permissions`、`resources`  | 模块装配决定可用性，入口与资源授权仍由服务端校验                                       |
| `effect`、`timeoutSeconds`、`recovery` | 事务内计算、按时间唤醒、等待决定或观察已绑定任务。时间为协议上限，0 表示使用执行链期限 |
| `historical`、`unavailable`            | 历史动作由原协议处理。缺失提供方的配置可查看，不能保存、发布或用受影响入口发起运行     |

## 添加提供方

普通值计算使用 `internal/flowsteps.RegisterPure`。声明字段类型、必填状态并提供同步、确定、有界且不做外部 I/O 的 Go 函数。该函数只接收声明过的普通参数，结果在同一事务内校验并保存。重复注册、敏感字段、额外返回值或错类型会被拒绝。没有从 HTTP、数据库、脚本或插件装载实现的接口。

需要远端执行的步骤使用受信任的专有协议。服务器命令和交付提供方生成规范化程序，已有指纹、命令摘要、任务领用、重试、工作区清理和产物核对继续生效。缺少提供方不能将动作当作已完成。运行器只读取所选入口的发布快照，恢复时再次核对协议。

## 验证

`TestRegisteredSteps` 在测试二进制中单独注册 v2 数值步骤，通过真实 HTTP 路由保存、发布和运行，再查历史。测试同时覆盖错误版本、关闭交付模块、恢复原配置以及同图独立入口。`TestTemplatesMatchTypeScript` 用固定样本逐字段比对多入口模板。

## 执行位置

每个入口只读取自己的编译结果。控制、普通值、日志、等待和资源操作都可在平台执行。开始节点显式选择服务器、指定源码或交付资源、读取目标系统信息、执行命令和构建等场景仍解析远端身份。未配置远端资源的入口直接显示“平台运行”。空的资源列表不会申请工作区。

平台运行的 `execution_server_id` 为空。保留项目内编号、配置摘要、幂等键、入口并发策略和整链截止时间，等待状态只保留运行记录。恢复时检查执行位置与冻结版本，不能用平台快照绕过远端任务的目标核验。已经绑定目标的旧版本沿用原队列和摘要格式。

双库用例 `TestPlatformEntry` 覆盖空服务器、独立构建入口、FIFO 排队、等待恢复、取消、超时及 API 触发。浏览器验收脚本位于 `tools/platform/flows.cjs`。

## 运行时引用

节点的 `reads` 数组最多声明 16 个标量。每项包含 `as`、`from`、`key`、`type` 和 `onMissing`。引用步骤还需提供 `nodeId`。来源只读，名称必须唯一，不允许保留变量、密钥、任意 JSON 路径或跨入口引用。

| 来源      | 数据范围                                                                    |
| --------- | --------------------------------------------------------------------------- |
| STEP      | 本入口上游步骤声明的普通输出。并行分支需先建立汇合依赖                      |
| EVENT     | 可信触发记录提供的事件字段，手动运行时未提供的字段视为缺测                  |
| PROJECT   | 当前项目未关联凭据的普通变量原值，声明类型为 TEXT                           |
| PARAMETER | 当前入口已声明的运行参数，单选项按 TEXT 读取，数值和布尔保留原类型          |
| SYSTEM    | 平台提供的项目 ID 和项目标识，使用 VEYOPS_PROJECT_ID 或 VEYOPS_PROJECT_SLUG |

条件节点将单个引用绑定到 `value`，使用多路规则的 `op` 选择 EQ、NE、GT、GTE、LT、LTE 或 QUALITY。只有数值能比较大小。默认出口仅接收有效且未命中规则的值。FAIL 立即停止，ROUTE 按 MISSING、STALE、SKIPPED、FAILED 或 UNKNOWN 明确分流，没有匹配的异常出口时停止。日志、结束输出和可选的普通步骤输入可选择 OMIT 省略缺值。日志不插入凭据，运行时引用不能拼入远端脚本。

预览保留所有可能出口。生产者完成后，运行器在一次事务内保存本次输入、质量和分支。恢复时只沿已记录的出口继续。节点详情的 `readEvidence` 可核对这次判断，结束节点的命名结果位于 `outputs`。浏览器脚本 `tools/platform/runtime-values.cjs` 验证高温、正常和缺测路径。

## 人工确认和有界检查

在开始节点设置整链超时，拖入控制节点并连好每个出口。执行记录里可查看当前事项、决定依据和每轮检查的时间。等待期间不占用任务执行槽位。取消整条执行链会停止后续派发，与选择某个控制出口的效果不同。

- `CONFIRM` 的 `confirmation` 必填 `prompt`、`role`（ADMIN 或 OPERATOR）和 `timeoutSeconds`（1 至 604800）。`independent` 排除本次发起人，`userIds` 是进一步限制的名单，管理员也须符合。出口为 `CASE:CONFIRM`、`CASE:REJECT`、`CASE:CANCEL`、`CASE:TIMEOUT`。超时由平台裁定。
- 处理人从本次步骤的输出取得 `scopeHash`，向 `POST /projects/{project}/execution-graph/runs/{run}/nodes/{node}/confirm` 提交 `expectedScopeHash`、`decision`（CONFIRM、REJECT 或 CANCEL）和不含凭据的 `reason`。服务端在事务内复查账号、事项、角色和期限，已处理或超时的请求返回冲突。普通决定只能选中出口，生产发布仍需单独审批。
- `ITERATE` 的 `iteration` 仅允许调用无副作用的只读检查。填写 1 至 20 次、1 至 3600 秒间隔及开始节点的整链截止时间。指定 `items` 时列表长度等于次数上限，每轮取一个普通标量。达到条件走 `CASE:MET`，耗尽走 `CASE:EXHAUSTED`。检查失败停止执行，图中仍禁止回边。重启读取已提交轮次和下次唤醒时间，不能用迭代复发外部动作。

例如，三次读数中第二次首次达到 30，输出 `matched=true` 和 `attempts=2`。

```json
{
  "iteration": {
    "probe": { "type": "NUMBER_VALUE" },
    "items": [26, 32.5, 33],
    "key": "value",
    "op": "GTE",
    "value": "30",
    "maxAttempts": 3,
    "intervalSeconds": 1
  }
}
```

`tools/platform/wait-controls.cjs` 在 SQLite、PostgreSQL 的临时实例上验证进程重启、确认、拒绝、超时及迭代恢复。

## 在执行链中控制资源

`RESOURCE_ACTION` 使用项目授权。画布目录的 `actionGrants` 只列出当前主体在该项目可用的能力版本、字段和值域。手动入口使用 `CONTROL`，自动规则使用已批准的 `AUTOMATE`，后者必须同时匹配规则、入口和执行主体。可以先保存停用的规则获得规则 ID，申请授权并独立审批，发布画布后再启用规则。更改规则或资源绑定后需要重新核对运行计划。

```json
{
  "id": "light",
  "name": "开启照明",
  "type": "RESOURCE_ACTION",
  "stepVersion": 1,
  "resourceAction": {
    "grantId": "c2690eaf-48ca-4e9c-8088-5fb3913a23df",
    "target": { "dynamic": { "typeId": "light", "groupId": "hall", "tags": ["floor1"] } },
    "capability": { "key": "power.set", "version": 1 },
    "parameters": { "on": true },
    "timeoutSeconds": 180,
    "policy": {
      "strategy": "BATCHED",
      "failurePolicy": "STOP",
      "canary": true,
      "successPercent": 100,
      "batchSize": 5,
      "maxParallel": 2,
      "receiptTimeoutSeconds": 20
    }
  }
}
```

- `target` 也接受单个 `nodeId` 或完整 `groupId`。动态条件只能缩小指定同类型组的授权范围。运行预览冻结完整清单、授权修订、身份和绑定。协议、地址和凭据不进入画布。服务器命令沿用原 SSH 步骤，生产边界审批仍由入口校验。
- 通过 `reads[].as` 绑定动作参数时，删除该参数的常量并选择 `onMissing=FAIL`。运行时重新校验实际类型和值域。单台可指定 `outputField`，按声明类型从 `number`、`text` 或 `boolean` 读取结果。每次运行均记录 `status`、`total`、`success`、`failed`、`cancelled`、`uncertain`、`allSucceeded`、批次、失败目标和操作 ID。
- 父运行在同一事务创建并关联唯一任务，步骤进入等待，不占用 Worker 槽位。现有流程的动作每步执行一次，迭代号为 1。有界循环仅接纳纯计算探针。重启只观察已关联任务，已发未明的操作必须核实。
- 动作超时和整链时限取较早值。取消和到期会拦截未发送的目标，已发待确认的操作保留证据，优先显示待核实。禁止默认快速运行、整链失败重试和多服务器展开导致的重复下发。手动链结束后，仅原主体持有效控制授权可预览并确认明确失败且尚未重试的目标。规则任务不转为手动重试。

## 从观测数据到站内告警

把查询接到判断步骤，在 `reads` 中引用查询输出。读取时按项目、主体、节点、能力版本和字段校验，运行前后都会检查授权。授权不足会阻断执行，不能按“缺测”继续。禁用模块后无法发布或运行依赖它的步骤。

| 步骤            | `resourceQuery` 中除 `grantId`、`nodeId` 外的字段                                      | 可用结果                                              |
| --------------- | -------------------------------------------------------------------------------------- | ----------------------------------------------------- |
| `READ_PROPERTY` | `field`，可用 `maxAgeSeconds` 缩短有效期                                               | `number`、`boolean` 或 `text`，以及单位、时间和新鲜度 |
| `QUERY_METRIC`  | 数值 `field`，`aggregate` 选 `AVG`、`MIN`、`MAX` 或 `LAST`，`windowSeconds` 和 `limit` | 最新一批实时样本的统计值和样本数                      |
| `QUERY_LOGS`    | `windowSeconds` 和 `limit`，可选级别 `level`、字面量 `contains`                        | 匹配数和有限的日志定位信息，不输出原文                |

- 属性和指标使用 `READ` 授权，日志使用 `LOG`。查询窗口为 1 至 86400 秒，最多取 100 条，步骤输出上限 8192 字节。无匹配日志是正常的零条结果。
- 选择 `onMissing=ROUTE` 并按 `QUALITY` 判断，分别处理缺测 `MISSING`、过期 `STALE` 和查询失败 `FAILED`。有效数据再按值比较。补传数据不参与实时指标。
- `OPEN_ALERT`、`RESOLVE_ALERT` 和 `NOTIFY` 均需在 `resourceSignal` 指定上游查询 `queryId`、规则键 `ruleKey` 和标题 `title`。例如高温和恢复分支使用同一个 `roomTemp` 规则键。相同项目、资源、能力版本和字段下的同一规则只保留一个未恢复周期，运行详情可回看触发和恢复证据。
- 默认通知执行人。管理员可在 `recipientIds` 选择有匹配授权且可查看运行的收件人，发送时重新检查。站内消息与处理记录在同一事务提交。同一证据或触发事件重复处理不会重发。维护窗口抑制时记录 `MAINTENANCE`，结束后不补发被抑制的消息。

## 开始节点的启动来源

`start.allowedSources` 属于开始节点，随版本保存。可选 `MANUAL`、`API`、`WEBHOOK`、`CRON`（定时和轮询）、`UPSTREAM`、`RESOURCE_EVENT`、`FLOW_CALL`。调用来源沿用既有子执行流的恢复能力。显式空数组暂停新启动，未设置时保留旧版来源，资源事件须显式授权。新建纯上游模板默认只允许 `UPSTREAM`，显式设置在克隆、应用模板和重新发布时保留。

- 项目快捷运行、表单提交、默认参数、手工批量、AI 代执行和人工重试均检查 `MANUAL`。通过 HTTP 提交普通表单仍属于手动。`API` 专指已启用 API 规则的调用，Webhook 单独验签。来源由服务端赋值，请求正文不能选择实际来源。
- 历史入口同时受原版本和当前同名 ID 入口的手动限制。收紧后旧链接与预览不能创建运行。取消、确认、已发回执和旧任务恢复不重新启动执行链。
- 启动来源不会授予资源权限。跟随最新版本的规则需在发布时重新通过预检。若与新来源冲突，请先暂停对应规则。

### 无副作用模拟

向 `POST /api/v1/projects/{project}/execution-graph/flows/{flow}/simulate` 提交版本号与测试数据。示例中的 `read` 是查询步骤 ID。

```json
{
  "version": 3,
  "inputs": { "parameters": { "input:MODE": "test" } },
  "event": { "number": 32 },
  "samples": { "read": { "number": 32, "quality": "GOOD" } }
}
```

模拟在只读快照中校验发布版本。表单参数、事件字段和样例使用声明的类型。只计算本地纯步骤和分支，无需手动启动权限，但需执行链操作权限。未提供样例时不查真实数据，外部命令、人工决定、通知和等待回执的动作标为不可模拟，受影响的后续步骤标为阻断。结果不生成运行、任务、消息、审批或可用于确认提交的摘要。请勿输入凭据。
