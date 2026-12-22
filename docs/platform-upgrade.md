# 平台升级、故障接管与隔离回退

本指南适用于 [#452](https://github.com/Yui100901/veyops/issues/452) 的模块化版本。当前数据库版本为 21。部署时使用同一修订的 Go 主机与 Web 文件。生产切换与实验室演练使用不同的数据库、数据卷、端口和外部连接。**在放开任何真实通道之前，先核对快照之后发生的操作。**

## 选择升级路径

| 起点 | 在隔离副本上执行的步骤 |
| --- | --- |
| 空目录、空库 | 按[安装步骤](go-install.md)生成新密钥，选择[安装组合](install-modules.md)，迁移并检查 |
| 早于冻结基线 | 按[旧版交接](go-install.md#早期数据库升级至冻结基线)在原版副本补齐 Kysely 迁移。`v1.0.0` 不能直接交接 |
| 冻结版 `4757176a` | 核对 92 条 Kysely 记录、末项 `093_git_sources` 及结构。使用当前 Go 迁移器接管 |
| 服务器版 `31f7fb25` | 按[节点升级](node-upgrade.md)比对服务器 ID、SSH 指纹、分组顺序、项目引用、采样和计划 |
| 节点版 `90e8a404` | 保留 1–7 版及当前令牌、历史操作和重试关系，追加 8–21 版，再核对下表 |
| 已有模块化安装 | 使用相同安装清单和环境，先恢复在途变更。数据库只允许向前迁移 |

在每版迁移后，Go 会按当前数据库类型核对结构指纹。缺项、版本未知、顺序错误或结构漂移都会中断迁移。保留失败副本和版本记录，查明来源后再处理。禁止修改账本、重算已发布摘要或直接降级。SQLite 两个迁移进程争用同一写锁时，后到者会有限等待并响应取消。只有尚未执行任何迁移语句时才重试取得锁。PostgreSQL 按数据库和 schema 持有事务锁。

| 追加版本 | 新增记录 | 需要对照的事实 |
| --- | --- | --- |
| 8–10 | 端点与线路、项目授权、目标发送和回执线路 | 旧 SSH 与 HTTPS 凭据用途不变。不得新增控制或自动执行授权。按操作 ID 核对原目标、原网关和回执 |
| 11–13 | 属性样本、事件投递、资源日志 | 最新值、采样时间、事件来源、消费记录及日志游标。补传不触发现场联动 |
| 14–17 | 分批记录、告警、属性条件、事件启动 | 名单、首台决定、阈值窗口、恢复点、事件与运行的对应关系 |
| 18–21 | 项目功能、场景、项目操作、模块修订 | 旧项目的图与交付记录、角色绑定、父子运行、待审批项及排空截止时间 |

## 停写和备份

1. 暂停入口写流量、自动化、Webhook 和定时投递，阻止新的派发。记录版本、数据库与 schema、数据目录、进程及任务归属。排空或逐项登记在途操作，保存各执行端的最后一条记录。停掉所有写入端并防止旧容器自动重启。
2. 使用原版本的备份命令创建并验证一份独立备份，另存主密钥、原二进制、前端、部署配置、证书、外部凭据和设备执行记录。远端 Git、镜像、SSH 主机文件和实体设备状态不随数据库恢复。将升级前的快照保留为只读副本。
3. 默认 `DATA_DIR/modules.json` 存在时，当前 Go 备份按原始字节保存。备份时只接受有效的常规清单文件，恢复时拒绝覆盖同名文件。外部清单及部署环境须独立备份。旧格式没有安装文件时，先还原当时的选择，避免无清单、无环境选择时按 `full` 启动。
4. 不要把配置选择当成运行状态。`modules check` 解析安装文件与依赖，数据库中另有在线停用、排空及变更历史。保留两者。重复运行 `modules install` 只报告已有清单的差异，不能替代找回原清单。演练期间禁止连接生产设备、Broker、SSH 主机、仓库和通知渠道。

## 在独立目标核验

先阅读[备份与恢复](BACKUP.md)。下面适用于支持 Go 备份的版本。将 `DATA_DIR` 和 SQLite 的 `DATABASE_PATH`，或 PostgreSQL 的 `DATABASE_URL`，指向**新的隔离目标**。SQLite 目标文件须不存在。PostgreSQL 使用独立空库、与原库同名的首个可用空 schema、与服务端主版本相同的客户端。主密钥从原安装的独立保管位置注入。

```sh
set -eu
./veyops backup verify /srv/backups/before-platform
./veyops backup restore /srv/backups/before-platform
# 先核对清单及外部配置，再检查依赖和数据库。
./veyops modules check
./veyops migrate
./veyops migrate
./veyops check-standalone
```

上述命令不启动 Worker。对旧版已有的表，在停机原库和副本上分别运行只读盘点。以下附加查询供 21 版使用，结果只供授权人员核对。用户的命令范围、凭据用途、项目引用和运行历史还要用原登录角色在隔离网络中查验。

```sql
select version_id, is_applied from goose_db_version order by id;
select group_id, node_id, sort_order from node_group_members order by group_id, sort_order;
select project_id, purpose, status, count(*) from project_resource_grants
group by project_id, purpose, status;
select t.task_id, t.position, t.operation_id, t.node_id, t.status, t.sent_at,
       r.protocol, r.receipt_protocol, r.transport_acked_at
from node_action_targets t left join node_operation_routes r on r.operation_id=t.operation_id
where t.status in ('PENDING','DISPATCHING','ACCEPTED','NEEDS_ATTENTION')
order by t.task_id, t.position;
select task_id, sequence, planned, status, uncertain, decided_at
from node_action_batches order by task_id, sequence;
select run_id, parent_run_id, operation_id, revision, graph_version from project_operation_calls;
select consumer_id, revision, event_id, run_id from flow_event_starts order by started_at;
select revision, module_id, phase, deadline_at from module_changes order by revision;
```

- 账本从初始记录 0 连续到 21，均为已应用。重复迁移和重启不新增记录。比对原节点、成员顺序、图版本、审批与运行 ID、产物摘要和实际存放位置、任务、目标和回执。按账号复核查看、日志、订阅、控制、自动化及审批角色。混合组仍不可整组执行。
- 开始核对快照后的差异时，按 `task_id`、`operation_id`、目标、时间、授权修订建立记录。对照停止时的原库、审计、网关或设备操作日志及实际状态。**恢复库中的 PENDING 只表示备份时尚未发送**。若后来已发送或无法判断，不要把该副本直接接入现场。保持隔离，取消仍未发的旧目标，保留真实结果和核实记录，再决定是否向前修复或重建副本。
- 重做备份后撤销的授权，停用或轮换过期凭据和上报身份，复核设备编号、网关、线路及接入修订。数据库不会从后续现场自动合并这些变化。核对仍在等待的人工确认、生产审批期限、发起人与审批人，以及调用的项目和版本。
- 原执行端退出后等待租约自然结束。SQLite 的执行端所有权租约为 45 秒，任务租约通常为 60 秒，以记录的截止时间为准。PostgreSQL 独立主机持有 schema 级会话锁，使用直连或会话池。锁冲突时核查原进程，禁止清除租约或强行改状态。两个独立数据库的锁无法互相保护，必须保证只有一个副本能接触真实目标。

## 接管后与排障

在仍隔离外部通道的环境中，以一个 Go 独立主机启动，检查 `/readyz/worker`、`/readyz/modules`、登录后的 `GET /api/v1/modules` 和管理员的 `GET /api/v1/modules/manage`。核对已装、已启用、可用性、定时器、订阅和任务类型。做两次有序重启，确认清单、权限、历史和运行数量稳定。核验后逐类开放真实通道，最后恢复自动化。

| 现象 | 检查与处置 |
| --- | --- |
| 备份或启动提示 `modules.json` 无效 | 保留原件，核对文件权限、重复字段、版本、依赖和外部选择冲突。遇到校验失败使用已验证的独立副本 |
| 任务已发，设备结果未知 | `NEEDS_ATTENTION` 保留现场。迟到回执仅作证据。核实真实效果，明确失败且允许重试时重新预览。暂停的批次不会因人工核实自动继续 |
| 恢复后组内多出新成员 | 任务目标以原快照为准，查看批次与原始操作 ID。新成员只可通过新预览加入后续任务 |
| 温度没有再次触发 | 检查样本质量、持续时间、恢复阈值、重入间隔、补传标记、授权及订阅修订。对同一事件核对同一追踪与父子运行，避免重复启动 |
| 模块停在 `DRAINING` 或启用失败 | 使用原安装选择重启，按原截止时间核对在途回执。查订阅权限、证书、端口和 `current.problem`。修复后重新预检，手动核对已暂停的规则 |
| Broker 已确认但任务未完成 | 传输确认不能证明设备已执行。核对[MQTT 主题与 ACL](mqtt.md)、设备结果和独立测量。MQTT over WSS 还要检查路径及 `mqtt` 子协议 |
| 原生 WSS 连接被替换 | 新连接重新协商。`WELCOME.pending` 用于对账，旧连接无法结算新操作。核对[连接代次与身份](device-wss.md) |
| HTTPS 回执被拒或 SSH 无权限 | 检查用途、节点、能力版本、线路与操作号。SSH 另核对指纹、凭据和命令授权。不要通过换发另一线路绕过待核实状态 |

## 必须回退时

1. 再次关闭外部入口，停止新版并保留现场。将新版数据库、目录、审计、模块记录、备份后新增授权和操作与升级前快照分开保存。
2. 只在另一个空目录、独立库中用原版本恢复**升级前**的备份，配套原密钥、原版文件与当时配置。禁止将旧程序指向新版库或用新版快照直接降级。
3. 按前述差异记录处理撤权、换绑、令牌轮换、变更后的目标和外部操作。验证原系统可登录、原图可查、审批与产物匹配，且没有新增派发。无法核实就保持隔离，使用保留的新版现场继续排查。
4. 确认只有选定的一个实例拥有实际连接，分批恢复。回退不会撤销已经在设备上发生的操作，也不会把新版本产生的记录写回旧库。

实际测试版本、故障点、复验命令和覆盖边界见[逐项验收记录](platform-verification.md)与[五种安装组合](platform-acceptance.md)。
