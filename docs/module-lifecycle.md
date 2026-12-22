# 在线启停和接管

在[安装清单](install-modules.md)范围内，管理员可调整运行状态。`core` 和 `access` 始终保留。启用会补齐已安装的必需依赖，停用会包含依赖它的已启用模块。可选模块缺失时只关闭相应功能。例如关闭执行链会同时关闭构建与发布，独立服务采样仍然运行。

## 确认范围

以下请求使用同一管理员的登录会话。受限账号和其他角色看不到影响对象与审计信息。

1. 读取 `GET /api/v1/modules/manage`。`definitions` 是依赖与能力声明，`capabilities` 是本机状态，`current` 是最近一次变更，`progress` 是从当前工作记录统计的剩余任务、运行、待回执和待核实数量。`history` 显示最近 50 次变更。
2. 用 `POST /api/v1/modules/preflight` 提交 `{"module":"mqtt","action":"DISABLE"}`。预检只读。核对 `affected`、`items`、`counts` 和 `waiting`。任务数按任务统计，回执按已发未结算的目标统计。执行链按项目、入口和版本区分，另列草稿。项目角色按项目和角色统计。
3. 取消时不发下一次请求。确认时对 `POST /api/v1/modules/apply` 提交预检的 `module`、`action`、原样的 `affected` 数组、`token`，把 `revision` 作为 `expectedRevision`，附 `reason` 和可选的 `timeoutSeconds`。时限为 1–600 秒，默认 30 秒，不能延长原设备时限。原因会写入审计，勿填密码或密钥。依赖、引用、版本、任务进度或管理员会话发生变化时，收到 409 或权限错误后须重新核对。每个修订只接受一次变更。
4. 查询管理接口直到变更结束。`DRAINING` 和 `ENABLING` 是处理中。`DISABLED`、`ENABLED` 或 `FAILED` 为本次变更的最终结果。使用 `ENABLE` 再次预检和确认才能重新启用。`GET /api/v1/modules` 仅给登录用户返回能力、可用性和入口清单。

## 排空时的行为

- 先关闭新入口和队列领取，在同一事务里暂停相关定时任务、触发器、属性条件和订阅，抑制未消费的旧事件。未发送目标取消。在途设备操作仍使用原操作号、线路、能力版本、凭据和设备身份核对回执。停用协议时拒收一般状态和上报，不能用保留消息、补传、越权设备或过期身份代替回执。
- 已有行为继续结算，超时且无法证明结果的目标进入 `NEEDS_ATTENTION`。请按任务记录核对设备实际状态。已发送、未知或已取消的操作不会随启用自动补发。核实后只有设备明确失败项可按能力策略重新预览。中断的远端工作区保留现场。
- 在途状态保存在 `module_changes` 和 `module_drain_work`。重启时按原截止时间继续。SQLite 遵守原 45 秒所有权租约。PostgreSQL 独立主机在每个数据库的目标 schema 持有一把会话级锁，需直连或使用会话池。第二个主机不能同时接管。交接检查只放行该修订明确托管的已运行任务，其他不兼容工作仍阻止切换。
- 启用前复核依赖、当前管理员、版本、授权与暂停状态。已配置的 MQTT 接入测试凭据、连接和订阅，WSS 重新绑定 TLS 监听器。失败时保留原运行集合。检查 `current.problem`、Broker、网络、端口、证书或凭据，修复后重新预检。没有配置接入时可以先启用模块，随后再配置。授权失效不会被启用操作恢复。已暂停的自动化须由有权限的用户核对后重新保存并启用。
- 相同安装清单下的重启沿用上次在线选择。变更进行中请使用原清单恢复。结束后可离线切换安装清单，已显式停用的模块继续保持停用。操作前请按备份说明保留现场，勿手工删除租约或修改变更记录。

## 隔离复验

使用专用 PostgreSQL 测试账号和库，设置 `VEYOPS_TEST_POSTGRES_URL`，安装开发依赖并把 `VEYOPS_BINARY` 指向本次编译的 Go 二进制。以下测试只对临时数据库、独立子进程和模拟端操作。

```sh
go test -race ./internal/modules ./internal/bootstrap -run 'Module|Runtime'
node tools/node-management/test-database.cjs go test -race ./internal/control -run '^TestModule'
node tools/platform/module-lifecycle.cjs
node tools/platform/wss.cjs
```

MQTT 用例会强制终止自己的临时服务，在 SQLite 等待真实租约过期。WSS 用例验证已发回执、端口释放、占用端口时启用失败及修复后重新监听。两项均不连接真实硬件。
