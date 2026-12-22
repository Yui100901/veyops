# 原生设备 WSS 协议 v1

仅需设备主动连入维序。协议端口使用原生 JSON 文本帧，与 [MQTT](mqtt.md) 的 Broker 地址分别配置。

## 部署与授权

启用 `wss`、`nodes`、`credentials` 和它们的前置模块。控制需要 `actions`，属性需要 `telemetry`。独立模式按需设置以下环境变量。

```sh
export VEYOPS_WSS_ADDR=10.12.0.5:9443
export VEYOPS_WSS_CERT=/run/veyops/tls/fullchain.pem
export VEYOPS_WSS_KEY=/run/veyops/tls/server.key
veyops serve --standalone
```

这三个变量全部留空时不开专用端口，部分缺失时启动报错。监听地址只暴露设备连接路径，要求 TLS 1.2 或更新版本。设备必须校验证书和域名。应用的普通 HTTP 端口拒绝明文握手，也不接受代理转发的协议标头作为 TLS 证明。

1. 在凭据中心生成或保存每台设备独有、至少 24 个可见 ASCII 字符的高熵 API Key。通过受信任的保密通道将同一值配置到设备。轮换需要双方同时更新。
2. 在节点管理的「协议接入」选择「原生 WSS」，登记设备编号和最小用途。到目标节点的接入线路选择端点，逐项绑定上报、下发与回执。每台设备只使用自己的凭据。
3. 设备连接 `wss://devices.example.com:9443/api/v1/node-wss/<端点ID>/connect`。只允许在单个 `Authorization: Bearer <API Key>` 请求头中发送凭据。拒绝 URL 查询串、浏览器 Cookie 与 Origin。不记录明文凭据。

## 会话

在 5 秒内发送首帧。下例需要提前为该设备绑定 `climate.report@1` 和 `light.dim@1`。一个能力只声明一次，最多 64 个能力。用途、能力键、版本或设备编号有一项越界就拒绝整次协商。

```json
{"type":"HELLO","protocolVersion":1,"externalId":"lamp-a","capabilities":[{"key":"climate.report","version":1,"purposes":["REPORT"]},{"key":"light.dim","version":1,"purposes":["DISPATCH","RECEIPT"]}]}
```

回复 `WELCOME` 给出 `protocolVersion`、本次 `generation`、`capabilities`、`heartbeatSeconds` 和 `pending`。设备无需回传连接代次。只有新连接通过验证并收到欢迎帧，同节点旧连接才会被替换。被替换的连接不能下发、上报或回执。用途与声明取交集，少声明的用途不可用。

* 每 10 秒发送 `{"type":"HEARTBEAT"}`。回复 `PONG` 和 `serverTime`。30 秒没有心跳将断开。心跳和业务采样分别计时。
* 收发 [设备消息](device-messages.md)，单帧 32 KiB，每个会话每分钟最多 240 帧。每个写入最多等待 2 秒。有效消息返回带 messageId 的 ACK，错误只返回 ERROR 与状态码，避免回显错误内容或敏感值。
* 重新连接时重新声明能力。`pending` 仅包含该连接获准回执的未决操作编号、能力、状态、截止时间，至多 100 条。设备根据已持久化的执行记录对账，绝不能将它当作新命令。进入待核实的操作即使补交成功回执也只新增证据。
* 示例程序只模拟调光。生产设备需要持久化操作编号和业务结果，断电后仍能去重。凭据停用、能力变更或角色变化后，平台会再次校验绑定并阻止未获授权的动作。

## 恢复未决操作

重连后先检查 `WELCOME` 的 `pending`。以下是一项未决记录的示例，时间和 ID 由服务器生成。

```json
{"operationId":"op-7","status":"ACCEPTED","deadlineAt":1797948030000,"capability":{"key":"light.dim","version":1}}
```

用 `op-7` 查询设备自己的持久记录。若有可核实的最终结果，在新连接上按[回执格式](device-messages.md)补交原操作的结果。没有记录时请保留待核实状态，切勿把列表当成下发队列。回执只能来自当前连接及授权范围。即使同一密钥仍有效，已替换连接排队中的帧也无法结算后来的操作。超期或已进入待核实的结果按迟到证据处理。

## 最小客户端与演练

用保密方式注入 `VEYOPS_DEVICE_TOKEN`。设置 `VEYOPS_DEVICE_URL` 为上面的完整 WSS 地址，`VEYOPS_DEVICE_EXTERNAL_ID` 为设备编号。运行 `go run ./tools/platform/wssclient`。示例主动协商、上报温度、发送心跳，在命令未过期时模拟受理、进度与最终回执。`VEYOPS_DEVICE_MANUAL=1` 时改从标准输入逐行读取发送内容，适合联调。

构建维序后运行 `VEYOPS_BINARY=/tmp/veyops node tools/platform/wss.cjs`，测试需要可创建临时库的 `VEYOPS_TEST_POSTGRES_URL`。会启动真实 TLS 监听和两个客户端，演练带未决操作的停机、再次启动、迟到结果、心跳超时及日志脱敏。
