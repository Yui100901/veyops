# 资源事件

启用 `events` 后，节点详情可展开事件时间线。设备可以主动报告按钮、故障或恢复，不需要先修改属性。首次接入先在节点上绑定已发布的上报能力，配置 HTTPS 身份或 MQTT、WSS 上报线路。关闭交付模块不影响设备事件。所有 URL 都相对 `/api/v1`。

## 写入事实

`POST /nodes/{id}/events` 使用该节点及能力版本的上报身份。MQTT 的 EVENT 主题和原生 WSS 连接使用相同内容，另加 `"type":"EVENT"`。下面是按钮事件，实际设备需要生成独立编号并替换采集时间。

```json
{
  "capability":{"key":"climate.report","version":1},
  "messageId":"press-17",
  "observedAt":1797948002200,
  "eventType":"device.button",
  "typeVersion":1,
  "level":"INFO",
  "data":{}
}
```

- `eventType` 使用 `device.` 前缀和小写标识，版本为正整数，级别为 `INFO`、`WARNING`、`ERROR` 或 `RECOVERY`。`data` 可为空，也可携带上报版本允许的部分字段，仍受类型、取值范围和字段映射约束。不能指定其他节点、项目、因果链或操作。单帧上限 32 KiB，沿用每节点每上报能力每分钟 120 次的入口限制。
- 按来源和消息编号去重。重试原文返回原先的 `id`、`traceId`、`receivedAt`。改用相同编号提交不同内容返回 409。不同编号、相同内容算两次。事件独立于属性和任务，不修改实测值。
- 仅采集时间不晚于接收且相差不超过 120 秒、非保留且未标注 `historical:true` 的消息可成为实时事件。补传和迟到消息仍可查询。时间单位为毫秒，允许 30 天内记录及最多 2 分钟的未来时钟偏差。
- `node.online` 和 `node.offline` 按节点和能力版本发布。设备活动至少稳定 5 秒后确认状态变化。原生 WSS 使用当前会话和心跳。HTTPS、MQTT 使用有效实时流量，静默超时为三个期望周期且至少 30 秒。Broker 故障时暂停推断 MQTT 设备离线。连接健康、设备状态和各字段的新鲜度分别展示。
- 监控事件沿用原有状态变化。维护窗口里的事实保留，实时处理受抑制。构建、发布、回滚及顶层执行链由 Worker 从已完成记录增量补齐，保留运行及步骤编号。事件类型包括 `service.stopped`、`service.recovered`、`build.failed`、`build.succeeded`、`release.failed`、`rollback.succeeded`、`flow.failed` 等。原有通知机制不变，未订阅时不会多发通知。

## 查询和订阅

| 入口 | 范围 |
| --- | --- |
| `GET /nodes/{id}/events` | 节点事件与在线依据 |
| `GET /service-monitors/{monitorId}/timeline` | 服务监控时间线，原有 `/events` 仍供监控页面使用 |
| `GET /projects/{projectId}/events` | 绑定此项目的业务和监控事件 |
| `GET /projects/{projectId}/resources/grants/{grantId}/events` | 本人的有效 READ 授权限定的节点、能力版本和字段 |
| `GET /projects/{projectId}/resources/grants/{grantId}/event-subscriptions` | 本人的有效 SUBSCRIBE 授权下的订阅 |

前四个列表均可追加 `/{eventId}` 获取一条记录。支持 `level`、`eventType`、`typeVersion`、`sourceId`、`capability`、`version`、`from`、`to`、`live` 筛选。按接收时间、存储 ID 倒序分页，`limit` 最多 200，下一次携带同样条件和 `cursor=上一页的 nextCursor`。事件和各消费者状态保留 30 天。因果标识来自平台，项目授权视图不公开原始证据或隐藏字段。

在项目资源授权中给账号授予订阅权限。受限账号可以在授权工作台选择「管理事件订阅」。也可向最后一个入口 POST 下例，接收创建之后的事件。

```json
{"eventType":"device.button","typeVersion":1,"destination":"INBOX"}
```

`INBOX` 保留独立的投递记录。全局账号还可在启用通知时选 `NOTICE`，仅推送新鲜事件的站内提示，不复制原文。通过 `GET .../event-subscriptions/{id}/deliveries` 查看状态、处理次数和原因。用 `DELETE .../event-subscriptions/{id}` 取消。授权撤销、项目失效、成员变化、主体权限变化均会阻止后续投递。订阅权限无法读取订阅前的全部历史。

事件和匹配的每个消费者待办在同一事务提交。Worker 按事件、消费者和版本串行处理单个待办。处理失败先回滚该次副作用，再独立记录退避重试，连续五次失败后保留失败状态。已完成项不会重投。同一接收者对同一事件至多一条通知。这里仅记录事实与投递，不启动执行链。

## 验收

运行 `go test -race -count=1 ./internal/control -run 'TestResourceEvent'`。使用 `VEYOPS_TEST_POSTGRES_URL` 覆盖 PostgreSQL。`node tools/platform/events.cjs` 使用隔离的 TLS MQTT Broker、模拟按键设备和 Chromium，验证项目授权、两次按键及重传、通知、窄屏和数据库重启。环境设置同 [MQTT 联调](mqtt.md)。
