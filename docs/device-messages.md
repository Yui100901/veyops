# 设备消息与逐目标执行

接入先选择已启用的协议和端点，再为每个节点的每个能力版本指定用途。属性能力只有 REPORT。动作分别指定 DISPATCH、RECEIPT，可指向不同端点。外部编号只在该端点内有意义，同一端点和编号只能属于一个节点。映射为能力键到协议字段的逐项重命名。没有表达式、动态 URL 或脚本。预览后保存会撤销该能力以前的 HTTPS 身份。恢复旧线路后需重新签发身份。

## 设备帧

字段采样细则见[属性和操作核实](node-properties.md)。设备主动事件使用 `EVENT` 帧，格式、时间线和订阅见[资源事件](resource-events.md)。运行日志使用 `LOG` 帧，详见[日志接入与提取](resource-logs.md)。

使用 UTF-8 JSON 对象，最大 32 KiB，嵌套不超过 16 层。拒绝重复字段、空值、额外字段、未声明的键、类型错误、敏感结果和超过约束的值。消息编号在该节点、消息种类内唯一，1 至 128 位字母数字、点、下划线、冒号、短横，首字符为字母或数字。每个节点、用途和能力每分钟最多 120 次有效输入。时间使用 Unix 毫秒，最多领先 2 分钟，最多补传 30 天。下列时间为示例，发送时需使用实际时间。

```json
{"type":"REPORT","messageId":"sample-9","capability":{"key":"climate.report","version":1},"observedAt":1797948000000,"data":{"temperature":22,"humidity":46}}
```

采样消息可带布尔值 `historical` 声明离线补传。平台保留协议的 retained 标记，设备不能覆盖。接入器根据已经验证的端点、设备编号、凭据代次和用途查找唯一的绑定，消息体不能指定节点、用户、项目或授权。

```json
{"type":"COMMAND","messageId":"op-7","operationId":"op-7","externalId":"lamp-a","capability":{"key":"light.dim","version":1},"deadlineAt":1797948030000,"parameters":{"level":80}}
```

客户端保存已处理的操作编号并检查截止时间，重复的命令仅可回送已有结果。受理可选，进度为 0 到 100 的整数。进度达到 100 仍需要最终回执。最终回执的状态为 SUCCESS 或 FAILED，结果必须符合该版本声明，失败可省略结果。每帧使用不同消息编号，网络重投沿用原编号和内容。

```jsonl
{"type":"RECEIPT","messageId":"m1","operationId":"op-7","capability":{"key":"light.dim","version":1},"observedAt":1797948000500,"status":"ACCEPTED"}
{"type":"PROGRESS","messageId":"m2","operationId":"op-7","capability":{"key":"light.dim","version":1},"observedAt":1797948000600,"progress":40}
{"type":"RECEIPT","messageId":"m3","operationId":"op-7","capability":{"key":"light.dim","version":1},"observedAt":1797948001000,"status":"SUCCESS"}
```

## 协议与故障定位

| 接入 | 核对项目 | 复验入口 |
| --- | --- | --- |
| [HTTPS 网关](node-api.md#网关派发回执与核实) | 地址、固定 IP、独立的上报和回执身份、网关与外部编号 | `node tools/node-management/examples.cjs` |
| [MQTT 5](mqtt.md) | TLS 及主题 ACL，核对传输确认与业务结果 | `node tools/platform/mqtt.cjs` |
| [MQTT over WSS](mqtt.md#经安全-websocket-连接-broker) | 连接到 Broker 的路径、TLS 和 `mqtt` 子协议 | `node tools/platform/mqtt.cjs --wss` |
| [设备原生 WSS](device-wss.md) | 设备连入独立监听器，确认能力声明、连接代次与未决操作 | `node tools/platform/wss.cjs` |
| [服务器 SSH](node-api.md#服务器专属入口) | 主机指纹、命令权限、实际退出与原任务目标 | `node tools/platform/ssh-batches.cjs` |

复验环境见[逐项记录](platform-verification.md)。恢复备份前先按[接管步骤](platform-upgrade.md)对照快照之后的真实执行记录。

## 故障与恢复

* 确认会冻结完整成员列表、能力版本、字段映射、端点与线路修订、外部编号和回执来源。凭据只参加校验。派发前重新检查权限、授权范围及冻结内容。跨端点操作仍在同一节点上串行。
* 适配器只能报告传输情况。Worker 落库派发标记后才调用网络发送。明确没有写出时标为未发送的失败。服务重启、超时或断线造成送达不明确时，目标进入 NEEDS_ATTENTION。管理员核实结果之前不允许另一次操作。不会自动改用其他线路或重发。
* 迟到回执与相互矛盾的结果保留为证据，不覆盖已结束的状态。仅明确失败且允许重试的目标可再次预览。任务详情分别展示传输确认时间、设备进度与回执。
* 原 [HTTPS 接口和 SSH 命令](node-api.md) 沿用原有 URL、字段、主机指纹、权限检查与队列。迁移为旧设备任务补全线路来源，原始回执、人工核实和重试关系继续可查。
