# 执行链步骤

项目执行图的 `GET /projects/{project}/execution-graph/catalog` 返回 `steps`。步骤由编译进 Go 二进制的提供方按类型和整数版本注册。旧画布未写 `stepVersion` 时按 1 读取，`FUNCTION.operation` 在编译后仍为原来的类型。历史模块字段 `moduleVersion` 属于旧端口协议，不能充当步骤版本。

| 约定 | 使用方式 |
| --- | --- |
| `provider`、`type`、`version` | 旧实现和新版本可同时保留，严格匹配，缺失时标出步骤 ID 和版本 |
| `inputs`、`outputs`、`editor` | 原生表单继续使用原节点字段，通用表单仅接受 `settings` 内声明的普通标量 |
| `modules`、`permissions`、`resources` | 模块装配决定可用性，入口与资源授权仍由服务端校验 |
| `effect`、`timeoutSeconds`、`recovery` | 事务内计算、按时间唤醒、等待决定或观察已绑定任务。时间为协议上限，0 表示使用执行链期限 |
| `historical`、`unavailable` | 历史动作由原协议处理。缺失提供方的配置可查看，不能保存、发布或用受影响入口发起运行 |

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

| 来源 | 数据范围 |
| --- | --- |
| STEP | 本入口上游步骤声明的普通输出。并行分支需先建立汇合依赖 |
| EVENT | 可信触发记录提供的事件字段，手动运行时未提供的字段视为缺测 |
| PROJECT | 当前项目未关联凭据的普通变量原值，声明类型为 TEXT |
| PARAMETER | 当前入口已声明的运行参数，单选项按 TEXT 读取，数值和布尔保留原类型 |
| SYSTEM | 平台提供的项目 ID 和项目标识，使用 VEYOPS_PROJECT_ID 或 VEYOPS_PROJECT_SLUG |

条件节点将单个引用绑定到 `value`，使用多路规则的 `op` 选择 EQ、NE、GT、GTE、LT、LTE 或 QUALITY。只有数值能比较大小。默认出口仅接收有效且未命中规则的值。FAIL 立即停止，ROUTE 按 MISSING、STALE、SKIPPED、FAILED 或 UNKNOWN 明确分流，没有匹配的异常出口时停止。日志、结束输出和可选的普通步骤输入可选择 OMIT 省略缺值。日志不插入凭据，运行时引用不能拼入远端脚本。

预览保留所有可能出口。生产者完成后，运行器在一次事务内保存本次输入、质量和分支。恢复时只沿已记录的出口继续。节点详情的 `readEvidence` 可核对这次判断，结束节点的命名结果位于 `outputs`。浏览器脚本 `tools/platform/runtime-values.cjs` 验证高温、正常和缺测路径。

## 人工确认和有界检查

在开始节点设置整链超时，拖入控制节点并连好每个出口。执行记录里可查看当前事项、决定依据和每轮检查的时间。等待期间不占用任务执行槽位。取消整条执行链会停止后续派发，与选择某个控制出口的效果不同。

- `CONFIRM` 的 `confirmation` 必填 `prompt`、`role`（ADMIN 或 OPERATOR）和 `timeoutSeconds`（1 至 604800）。`independent` 排除本次发起人，`userIds` 是进一步限制的名单，管理员也须符合。出口为 `CASE:CONFIRM`、`CASE:REJECT`、`CASE:CANCEL`、`CASE:TIMEOUT`。超时由平台裁定。
- 处理人从本次步骤的输出取得 `scopeHash`，向 `POST /projects/{project}/execution-graph/runs/{run}/nodes/{node}/confirm` 提交 `expectedScopeHash`、`decision`（CONFIRM、REJECT 或 CANCEL）和不含凭据的 `reason`。服务端在事务内复查账号、事项、角色和期限，已处理或超时的请求返回冲突。普通决定只能选中出口，生产发布仍需单独审批。
- `ITERATE` 的 `iteration` 仅允许调用无副作用的只读检查。填写 1 至 20 次、1 至 3600 秒间隔及开始节点的整链截止时间。指定 `items` 时列表长度等于次数上限，每轮取一个普通标量。达到条件走 `CASE:MET`，耗尽走 `CASE:EXHAUSTED`。检查失败停止执行，图中仍禁止回边。重启读取已提交轮次和下次唤醒时间，不能用迭代复发外部动作。

例如，三次读数中第二次首次达到 30，输出 `matched=true` 和 `attempts=2`。

```json
{"iteration":{"probe":{"type":"NUMBER_VALUE"},"items":[26,32.5,33],"key":"value","op":"GTE","value":"30","maxAttempts":3,"intervalSeconds":1}}
```

`tools/platform/wait-controls.cjs` 在 SQLite、PostgreSQL 的临时实例上验证进程重启、确认、拒绝、超时及迭代恢复。
