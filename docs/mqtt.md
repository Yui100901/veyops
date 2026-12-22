# 连接外部 MQTT Broker

需要 MQTT 5、TLS 1.2 以上、独立平台账号和按设备划分的 Broker 权限。服务端使用系统 CA 验证域名，实际连接固定单播 IP，允许内网地址。私有 CA 可通过进程的信任库配置。测试程序使用独立证书与私网地址。服务端不会启动 Broker。

1. 在凭据中心新建独立 API Key，值填平台账号的 Broker 密码，至少 8 个可见 ASCII 字符。不要将密码写入主题、名称、地址或查询参数。
2. 在节点管理的「协议接入」中登记 MQTT 连接器，填写 `mqtts://broker.example.com:8883`、固定 IP 和平台用户名。保存后测试连接。测试通过临时会话检查认证和订阅，实际连接独立维护。变更凭据或接入配置会中断旧会话，等待重连，旧确认失效。
3. 在节点详情绑定已发布能力。上报选择 REPORT，动作分别绑定 DISPATCH 与 RECEIPT，外部编号与 ACL 一致。网关下的子设备可使用 `gw01.lamp-a` 这类分层编号，一个编号仍只占一个主题段。网关账号只允许指定子设备的主题。
4. 在节点详情预览并确认调光，查看设备进度和最终回执。断线后先核实实际结果。若 Broker 已收到而业务结果未知，等待超时后由管理员核实。切勿在断线时自动重发。

## 主题与最小权限

默认格式 `veyops/v1/<外部编号>/<消息名>`。可替换前缀的 1 至 4 段固定名称以及末段的消息名，消息名必须互异，不可移动或增加通配符。修改前同步更新 Broker ACL 和设备端映射。平台没有订阅控制主题，也未获设备回执发布权。以下为 Mosquitto ACL 文件样例，需配合 `allow_anonymous false`、`password_file`、`acl_file` 和 TLS 证书。Broker 必须阻止设备冒用其他账号或发布到他人主题。

```text
user platform
topic write veyops/v1/+/command
topic read veyops/v1/+/report
topic read veyops/v1/+/state
topic read veyops/v1/+/event
topic read veyops/v1/+/log
topic read veyops/v1/+/progress
topic read veyops/v1/+/receipt

user lamp-a
topic read veyops/v1/lamp-a/command
topic write veyops/v1/lamp-a/report
topic write veyops/v1/lamp-a/progress
topic write veyops/v1/lamp-a/receipt

user lamp-b
topic read veyops/v1/lamp-b/command
topic write veyops/v1/lamp-b/report
topic write veyops/v1/lamp-b/progress
topic write veyops/v1/lamp-b/receipt
```

业务消息使用 [JSON 设备帧](device-messages.md)。按需为设备增加 state、event、log 主题写权限，仍限定到该设备。只收到主题订阅确认不表示对应业务模块已启用。消息类型必须匹配主题。使用 Clean Start 和短会话，重连按 1 到 30 秒退避并加入随机延迟。上报可保留快照，设备自行补发时必须设置 `historical:true`。传输保留标志和补传标志均不能产生实时控制。保留的回执、进度无效。控制仅使用 QoS 1，禁止 retain，带消息失效期与绝对截止时间。PUBACK 只确认传输，业务成功仍需设备回执。

## 经安全 WebSocket 连接 Broker

平台侧在编辑 MQTT 连接器时选择「MQTT over WSS」，分别填写 `wss://broker.example.com:9443` 和 `/mqtt`。固定 IP、证书主机名、账号、ACL 和主题映射仍然生效。服务端只接受 `mqtt` 子协议二进制帧，不跟随重定向，不降级到明文。连接测试分别报告证书、路径或子协议、MQTT 认证和订阅错误。更改传输方式会提高接入修订，需重新预览控制，能力、节点和执行图的定义无需变更。

设备侧单独选择直连 MQTT TLS 或经 WSS 连同一个 Broker。是否启用维序的原生 `wss` 模块不影响这两端。不同网络可选择不同的连接方式。WSS 演练中，平台和设备都只通过 Broker 的 WSS 监听连接，未开启维序原生 WSS。

[开发配置](../tools/platform/mqttlab/mosquitto-wss.conf) 仅保留 WebSocket 监听。准备好开发证书、凭据文件与上述最小 ACL 后，用 `mosquitto -c tools/platform/mqttlab/mosquitto-wss.conf` 启动。客户端路径以 Broker 或前置代理的实际设置为准。样例设备的 `LAB_CONFIG` 可填写以下配置。`LAB_HOST` 使用相同主机名，`LAB_ADDRESS` 为指定的 IP 与端口。

```json
{"transport":"WSS","origin":"wss://broker.example.com:9443","path":"/mqtt","prefix":"veyops/v1","username":"lamp-a"}
```

## 切换传输后的核对

例如 `lamp-a` 仍使用 `veyops/v1/lamp-a/report` 上报，`veyops/v1/lamp-a/receipt` 回执。当平台改走 WSS 时，先用对应的固定 IP、证书域名、路径及 ACL 验证连接和订阅。核对重连后同一条上报只入库一次。对已经发出的操作查询原 `operationId` 和设备状态，不要因更换传输重复发出。设备侧补传采样示例如下，实际发送时替换采样时间和消息编号。

```json
{"type":"REPORT","messageId":"sample-10","capability":{"key":"climate.report","version":1},"observedAt":1797948000000,"historical":true,"data":{"temperature":31,"humidity":46}}
```

消息只适用于已绑定 `climate.report@1` 的设备。补传可以查历史，不应启动高温动作。复验两种传输、隔离的灯与机房联动见[联合验收](platform-acceptance.md)。

## 演练

在已构建的前端和 Go 程序所在仓库运行。使用独立临时数据库、私网 TLS Broker 和两个单独的设备进程。设置 `VEYOPS_TEST_POSTGRES_URL` 为有权创建临时数据库的测试连接。测试会实际停止和重启它自己创建的 Broker。

```sh
go build -o /tmp/veyops ./cmd/veyops
VEYOPS_BINARY=/tmp/veyops node tools/platform/mqtt.cjs
VEYOPS_BINARY=/tmp/veyops node tools/platform/mqtt.cjs --wss
```

[设备示例](../tools/platform/mqttlab/main.go) 的 device 模式只连接 Broker。设 `LAB_CONFIG` 为含 username、prefix 和可选 topics 的 JSON，`LAB_HOST` 为证书域名，`LAB_ADDRESS` 为固定 IP 和端口，`LAB_PASSWORD` 从设备自己的凭据提供，`LAB_STORE` 指向该设备可写的操作记录。示例对照截止时间和持久化编号后模拟设置亮度，在标准输出给出结果。从标准输入逐行发送 `{"topic":"veyops/v1/lamp-a/receipt","body":{…}}`，将 body 替换为含原 operationId 的完整回执。自动化演练覆盖无 HTTP 回调的完整过程。真实执行器需原子保存操作编号与业务效果。
