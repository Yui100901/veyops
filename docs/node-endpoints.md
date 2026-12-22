# 能力版本与实例接入

在节点的“类型与能力”定义字段、方向、单位与范围。类型表单保存静态参数。上报能力定义运行值，动作定义输入和可选结果。在节点详情展开“接入线路”查看每个用途的协议、设备编号和修订。发布新版本不升级已有实例。切换版本需要重新授权、绑定和预览。

## 动作约束

自定义能力可以省略 `adapter` 或传 `INSTANCE`。保留旧客户端的 `HTTPS` 上报与 `GATEWAY` 动作写法，实际线路按实例决定。内置 `server.exec@1` 只使用服务器 SSH、既有凭据、指纹与命令队列。`batch` 控制是否允许同类型群控。`policy` 只适用于自定义动作。

| 属性 | 语义 |
| --- | --- |
| automation | 默认 false，允许后还需项目为特定规则和入口授权 |
| approval | NONE 沿用项目权限，INDEPENDENT 要求独立审批 |
| timeoutSeconds | 业务回执时限上限，1 至 300 秒 |
| receipt | REQUIRED，传输确认不等于业务成功 |
| retry | NEVER 或 MANUAL_FAILED，旧版本保留手动重试明确失败项，待核实状态禁止重发 |

## 管理 API

下列路径以 `/api/v1` 开头，要求管理员。端点来自已启用模块注册的适配器，字段映射仅支持一对一改名。外部编号在同一端点只能指向一个节点。

1. `GET /nodes/{id}/routes` 返回当前节点修订、可选端点、按能力版本和用途分列的线路。`legacy` 为真表示保留原入口。已有 SSH、直报和网关从原记录动态解析，令牌摘要不会暴露给浏览器。
2. `POST /nodes/{id}/routes/preview` 提交下面的示例。上报能力只传一条 REPORT。动作必须各有一条 DISPATCH 和 RECEIPT。可使用另一条上报线路。由端点适配器校验其支持的用途。
3. 核对 `revokedIdentities`、`blockedTargets`，将返回的 `stamp` 加入原请求，用 `PUT /nodes/{id}/routes` 保存。若修订或影响改变，请重新预览。切换停用该能力的旧令牌，已发操作未决时禁止替换。恢复原入口需传 `legacy: true` 和空数组，再从节点详情发放新令牌。

```json
{
  "id": "lamp.set",
  "version": 1,
  "expectedRevision": 3,
  "routes": [
    {"purpose":"DISPATCH", "endpointId":"已登记端点 ID", "externalId":"lamp-01", "fields":{"on":"enabled"}},
    {"purpose":"RECEIPT", "endpointId":"已登记端点 ID", "externalId":"lamp-01"}
  ]
}
```

## 升级复验

按 [节点 API](node-api.md) 配置测试数据库，执行 `node tools/node-management/test-database.cjs go test -race ./internal/control -run 'TestNode(Endpoints|GatewayBindings|ActionConfirmation|Reports)'`。从 `90e8a404` 的干净检出构建旧二进制，设置 `VEYOPS_BASE_BINARY` 指向它，`VEYOPS_BINARY` 指向当前构建。执行 `node tools/platform/upgrade-nodes.cjs`。脚本分别创建独立 SQLite、PostgreSQL 数据库，保存指纹与历史操作，两次启动新版本并验证受控 TLS 网关、上下行用途隔离和历史回执。
