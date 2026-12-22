# 节点管理的存量升级与回退

## 升级前

1. 按 [Go 安装与回退](go-install.md) 排空任务和执行流，停掉所有会写入的 API、Worker、定时器及旧进程。保留原镜像、前端、配置和主密钥。核对目录和数据库地址。升级过程只在断开外部执行通道的副本进行。
2. 使用原安装的 `./start.sh backup create /srv/backups/before-nodes`、`./start.sh backup verify /srv/backups/before-nodes`，另存主密钥。按 [备份与恢复](BACKUP.md) 还原到空目录和独立库，禁止覆盖原库。SQLite 要使用一致的在线备份或停机备份。PostgreSQL 使用与服务端主版本一致的客户端。还原到独立数据库中的同名空 schema，确认连接的第一个可用 schema 正确。
3. 在副本执行下列只读盘点，记录结果到仅管理员可读的位置。另核对任务及目标快照、SSH 指纹和凭据引用、发布审批、定时计划、基线、应用包和运行中的任务。不要导出密钥、凭据密文或命令正文。

```sql
select is_active, count(*), count(automatic_execution_credential_nonce) from servers group by is_active;
select g.id,g.name,g.created_at,m.server_id,m.sort_order,m.created_at,s.is_active
from server_groups g left join server_group_members m on m.group_id=g.id
left join servers s on s.id=m.server_id order by g.id,m.sort_order,m.created_at,m.server_id;
select group_id,version,interval_minutes,next_at from configuration_baselines where current_version=1;
select task_type,status,count(*) from tasks group by task_type,status;
select status,count(*) from operation_schedules group by status;
```

## 执行与核对

- 早期数据库先补齐到冻结的 Kysely 基线。使用新版 Go 二进制执行 `./veyops migrate`，再执行一次检查可重复启动。命令不启动 Worker。SQLite 使用立即写事务，PostgreSQL 按当前数据库和 schema 加事务锁。迁移器先核对 Kysely 全部历史，再逐项检查连续、已应用的 Goose 版本和该版本的结构指纹。无 Goose 账本时仅接受原冻结结构。缺失、乱序、未知版本或结构异常时整笔回滚。
- 版本 2 保留原 `servers` 和 `server_groups` 主键。旧服务器写入通过同事务触发器维护同 ID 的 `nodes` 记录。SSH 配置、指纹、Docker 路径和自动授权以原服务器记录为准。常规采样不改变节点修订。系统登记的 `server.exec@1` 仍须通过原授权与凭据校验。
- `node_group_members` 是唯一的成员表，保留原顺序和成员时间。已移除服务器有历史身份，不再参与现行分组。原 `server_group_members` 名称由可读写兼容视图承接，混合组不会投影出服务器子集。部署先切换存储，再切换完整组校验和所有调用方，最后开放跨类型编辑。只使用新版独立 Go 服务写入，禁止旧执行器与其共用数据库。
- 版本 3 区分暂停与移除。暂停的服务器在 `servers` 中为停用，在 `nodes` 中为 `PAUSED`，保留成员关系。版本 4 登记网关、外部设备和独立的上报及回执身份。版本 5 保存历史读数和各版本最新值。版本 6 保存加密预览、逐目标操作及回执证据。版本 7 将失败目标与后续重试任务关联。
- 版本 8–21 记录协议端点、授权和线路、属性与事件、批次、项目场景、操作调用和模块变更。继续按[平台升级与故障接管](platform-upgrade.md)核对默认安装清单、在线修订、规则和设备侧事实。升级不会为历史节点添加项目控制权。
- 比对升级前盘点。下列前两条查询应为空。第三条在首次迁移后应对应原组中所有启用服务器。之后再执行时应包括新增设备与暂停成员。第四条应显示从 1 到 21 的连续已应用版本，另有初始账本记录。核对历史与引用后执行 `./start.sh check-standalone`。核清在途任务和远端实际结果后，才允许一个执行端上线。

```sql
select s.id from servers s left join nodes n on n.server_id=s.id
where n.id is null or s.id<>n.id or n.type_id<>'server' or
      (s.is_active=0 and n.state not in ('PAUSED','REMOVED')) or
      (s.is_active=1 and n.state<>'ACTIVE');
select m.node_id from node_group_members m join nodes n on n.id=m.node_id where n.state='REMOVED';
select group_id,node_id,sort_order,created_at from node_group_members order by group_id,sort_order,created_at,node_id;
select version_id, is_applied from goose_db_version order by id;
```

## 恢复时先核对已发出的操作

1. 恢复副本与原实例隔离，关闭设备、SSH、Webhook 和定时任务的外部通道，原实例停写。切勿让两个实例同时持有到真实目标的连接。离线执行迁移和交接检查后，先查原任务、回执和网关操作记录。交接检查只验证队列是否能由新版接管，无法证明远端操作是否已经生效。
2. 下列查询只输出待处理操作的编号和状态。按 `operation_id` 核对网关日志及现场。备份只反映快照时间，快照之后可能已经发生新的下发。尤其要核实快照仍显示 `PENDING` 的目标，再决定是否恢复执行通道。

```sql
select task_id, operation_id, node_id, status, sent_at, deadline_at
from node_action_targets
where status in ('PENDING','DISPATCHING','ACCEPTED','NEEDS_ATTENTION')
order by task_id, position;
```

3. 待旧租约到期后由一个独立 Go Worker 接管。未派发目标仍须通过权限、绑定和身份校验。已开始发送或等待回执的目标若结果未知，将进入待核实状态。迟到回执只追加证据。由管理员逐项核实实际结果，明确失败后再选择可重试项。保留原任务与后续任务的关联，禁止手动清空租约或重写回执。
4. 核对快照之后变更的用户授权、网关凭据和设备身份。旧副本可能包含已停用的身份摘要，需在放开入口前停用或轮换。对暂停的运维计划和基线任务重新预览，确认成员和权限后再启用。

## 故障与回退

本仓库的 TypeScript 数据库服务检测到节点成员表会拒绝启动。更早的二进制可能没有该保护，务必停掉并隔离其数据库访问。回退必须另行恢复升级前的备份。

升级报错先保留日志、版本号与失败副本。磁盘或权限问题修复后在副本重试。指纹或版本不符时查明实际部署和备份来源，禁止篡改账本、修改期望摘要或跳过校验。需要回退时停掉新版进程，保留新版数据和执行记录。对上线后新建的任务、设备侧效果和配置逐项对账，使用原二进制和主密钥验证升级前的独立恢复副本，再切换旧服务。禁止在新版库直接降级。旧备份不含切换后的新数据，未核实的远端动作不可重复下发。
