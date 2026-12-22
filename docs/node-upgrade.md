# 节点管理的存量升级与回退

## 升级前

1. 按 [Go 安装与回退](go-install.md) 排空任务和执行流，停掉所有会写入的 API、Worker、定时器及旧进程。保留原镜像、前端、配置和主密钥。核对目录和数据库地址。升级过程只在断开外部执行通道的副本进行。
2. 使用原安装的 `./start.sh backup create /srv/backups/before-nodes`、`./start.sh backup verify /srv/backups/before-nodes`，另存主密钥。按 [备份与恢复](BACKUP.md) 还原到空目录和独立库，禁止覆盖原库。SQLite 要使用一致的在线备份或停机备份。PostgreSQL 使用与服务端主版本一致的客户端和独立 schema。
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
- 比对升级前盘点。下列前两条查询应为空，第三条应对应原组中所有启用服务器。核对历史与引用后执行 `./start.sh check-standalone`。核清在途任务和远端实际结果后，才允许一个执行端上线。

```sql
select s.id from servers s left join nodes n on n.server_id=s.id
where n.id is null or s.id<>n.id or n.type_id<>'server' or (s.is_active=0 and n.state<>'REMOVED');
select m.node_id from node_group_members m join nodes n on n.id=m.node_id where n.state='REMOVED';
select group_id,node_id,sort_order,created_at from node_group_members order by group_id,sort_order,created_at,node_id;
```

## 故障与回退

升级报错先保留日志、版本号与失败副本。磁盘或权限问题修复后在副本重试。指纹或版本不符时查明实际部署和备份来源，禁止篡改账本、修改期望摘要或跳过校验。需要回退时停掉新版进程，保留新版数据和执行记录。对上线后新建的任务、设备侧效果和配置逐项对账，使用原二进制和主密钥验证升级前的独立恢复副本，再切换旧服务。禁止在新版库直接降级。旧备份不含切换后的新数据，未核实的远端动作不可重复下发。
