# 运行日志与受控提取

在节点详情展开「运行日志」，或在服务监控的日志页展开「日志提取与追溯」。支持级别和关键字过滤、按编号追溯、暂停、续读和向前翻页。展开一行可查看接收时间、提取结论和结果编号。服务采集仍使用已有的 SSH、Docker 或日志源游标，多个读者不会增加采集次数。

## 写入与读取

`logs` 可与节点接入独立安装。启用 `monitor` 后才注册服务采集器。写入设备必须有对应上报身份和启用的上报能力版本。设备可通过 HTTPS 的 `POST /api/v1/nodes/{nodeId}/logs` 提交以下内容。MQTT 的 LOG 主题和设备 WSS 额外提供 `"type":"LOG"`。用实际采集毫秒时间替换示例。

```json
{"messageId":"boot-1-line-411","capability":{"key":"climate.report","version":1},"level":"INFO","observedAt":1797948002200,"message":"temp=24.2"}
```

- 单帧不超过 32 KiB，正文只接受一行。级别为 TRACE、DEBUG、INFO、WARN、ERROR 或 FATAL。`historical:true`、保留消息或离线超过 120 秒的记录只作为历史。与同一节点及能力版本的上报共用每分钟 120 次配额。
- 先遮蔽接入密钥、令牌、常见凭据赋值和认证头，再入库或展示。单行超过 8192 字节会标明截断并跳过解析。不要主动记录敏感信息。服务日志仍按原有密钥集脱敏。规则、审计和错误记录不存样例或原始密钥。
- 相同节点及日志编号重试返回原始确认，改正文后重用编号返回 409。设备日志保留 7 天，每个资源最多 5000 条。服务日志索引随原服务条目删除。历史提取结果有独立保留期，原日志清理后可凭编号查到关系，不承诺恢复原文。
- 登录后使用 `GET /api/v1/nodes/{nodeId}/logs`。服务的提取视图路径是 `/api/v1/service-monitors/{monitorId}/logs/observations`，旧 `logs/entries` 和 `logs/stream` 继续可用。指定范围账号要有单独的 LOG 授权，在 `/api/v1/projects/{projectId}/resources/grants/{grantId}/logs?nodeId=...` 只读指定节点及能力版本的脱敏原文，不包含规则或关联资源内容。每次查询重新检查授权。
- 筛选参数有 `level`、`q`、`logId`，`limit` 最多 200。返回 `items` 按写入顺序倒排。携带 `before` 查看更早记录，用 `after` 断点续读。两者互斥，游标绑定用户、授权、来源和过滤条件。逐页处理新日志时按页内倒序还原到达先后，`hasMore` 为真时接续该页的新 `after`。重复读取不产生任何派生输出。

## 配置提取

仅管理员可维护规则。在上述节点或服务提取视图路径后追加 `/rules`。以下是设备温度规则预览体，向 `/rules/preview` 提交。确认样例后向 `/rules` POST 仅含 `spec` 的请求。修订时一并提交原 `id` 和 `expectedVersion`。每个资源最多启用八条规则。

```json
{
  "spec":{
    "name":"机柜温度","capability":{"id":"climate.report","version":1},
    "level":"INFO","pattern":"temp=([^ ]+)","output":"PROPERTY","field":"temperature"
  },
  "sample":"temp=24.2","sampleLevel":"INFO"
}
```

设备属性只写本节点已声明的增量上报字段。一个捕获组转换一个数值、整数、布尔、枚举或文本，验证实例约束。无操作编号，无法充当设备受理、控制回执或设置项核实。服务按监控资源派生事件。例如使用如下规则声明和匹配故障。

```json
{"spec":{"name":"连接失败","pattern":"connection failed","output":"EVENT","eventType":"log.connection","typeVersion":1,"severity":"ERROR"}}
```

设备也可用事件规则，需附 `capability`。`log.` 类型仅记录命中事实、不透传任意文本。管理员 可以按版本维护定义，不能执行脚本或访问外部资源。单个 RE2 模式最多 256 字节和 256 条编译指令，匹配前限制指令数乘输入字节数，匹配前后检查 20 毫秒预算。单个捕获值最多 256 字节。解析超限、值非法或来源失效均可独立诊断，不阻塞后续行。

Worker 从持久的原始行和待处理记录读取。每个日志、规则、版本至多写入一份结果，结果和状态原子提交。派生属性及事件保留日志编号与规则版本，不再进入采集器。人工回放使用 `POST .../rules/{id}/replay` 并传 `{"version":1,"limit":100}`，可追加 `logId`，每次最多 200 条。回放只处理本版尚未处理的原始行，输出不进入实时触发，重复请求返回新增条数 0。`DELETE .../rules/{id}` 停用规则。

## 验收

`go test -race -count=1 ./internal/logextract ./internal/control -run 'Test(BoundedMatcher|ResourceLog.*|Control|RuntimeLog.*|LogReaders.*|DockerLog.*)$'` 使用 `VEYOPS_TEST_POSTGRES_URL` 验证双库。`node tools/platform/logs.cjs` 使用与 [MQTT 联调](mqtt.md) 相同的隔离环境。通过真实的本地 TLS 连接、模拟设备和两个浏览器读者检查预览、发布、脱敏、恢复、重复读取、撤权和重启。
