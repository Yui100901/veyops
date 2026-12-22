# 五种安装组合的联合验收

对应 [#484](https://github.com/Yui100901/veyops/issues/484)。从同一份源码构建应用，在五种[安装预设](install-modules.md)上跑五个场景。每个场景先用专用预设，再用完整平台，分别运行 SQLite 和 PostgreSQL。自定义客户端与机房都用物联预设做精简安装对照。

## 运行

使用一次性 Linux 工作目录。需要仓库 go.mod 声明的 Go 版本、Node.js 24、Git 及其 HTTP 后端、GNU tar、find、realpath、flock、OpenSSL、Chromium 和可创建临时数据库的 PostgreSQL 测试账号。需有本机私网 IPv4 接口，供网关及 Broker 的固定地址校验。不要指定生产集群、主机或设备。

```bash
npm ci
export VEYOPS_CHROMIUM_EXECUTABLE=/usr/bin/chromium
# 由测试环境提供 VEYOPS_TEST_POSTGRES_URL，指向可丢弃的集群。
bash tools/platform/scenarios/acceptance.sh
```

脚本输出 `Evidence` 目录。每次在 `artifacts/scenarios-*` 下新建独立目录。每个成功组合产生一份 `数据库-预设-场景.json`，含实际模块、角色与对应的证据编号。任一断言失败、跳过导致缺文件、文件数不等于 20 或相同预设的模块不一致，验收失败。[CI 作业](../.github/workflows/platform-scenarios.yml)成功后保留这些记录 14 天。记录使用临时资源 ID，不能作为生产凭据或恢复数据使用。

测试在临时目录、独立数据库或独立 schema 中运行。退出时关闭客户端和监听端口，删除临时库及设备工作目录，仅保留构建产物与验收记录。强杀发生在测试创建的进程内。SQLite 等待原租约自然过期，测试不会强占仍有效的租约。耗时主要取决于编译和等待接管的时间。

## 场景与角色

| 场景 | 精简预设 | 允许操作 | 预期拒绝与现场校验 |
| --- | --- | --- | --- |
| [构建部署](../internal/control/platform_delivery_test.go) | `delivery` | 管理员配置仓库和触发器，开发操作构建环境，测试部署到 QA，发布人申请并执行，独立审批人决定，值班人员查看历史 | 错误签名、自批、已过期批准和越权回滚均失败。重复推送只生成一个构建。核对 Git 提交、产物及审批审计。 |
| [百台服务器](../tools/platform/scenarios/ssh.cjs) | `operations` | 管理员接入 100 个端口和主机密钥均不同的 SSH 端，操作员预览和确认，查看者只能查看 | 混合组按服务器过滤后仍不能整组执行。首台后撤权阻止余下 99 台。已派发后杀进程，重启保留待核实，重复确认不重发。 |
| [服务监控](../tools/platform/monitor.mjs) | `monitor` | 管理员经浏览器选择 systemd 服务，查看者查日志和通知 | 关闭项目和执行链后仍能采样、停止告警、恢复及按维护窗口抑制通知。查看者界面无控制按钮，直接写请求失败。 |
| [双机房](../tools/platform/scenarios/room.cjs) | `iot` | 温度计授予 READ 和 SUBSCRIBE，空调、插座按机房分别授予绑定规则和入口的 AUTOMATE | 禁止手动入口、重复绑定同一温度计、查看者编辑触发规则和跨设备回执。重复样本和历史补传不触发额外运行。 |
| [信息屏集群](../tools/platform/scenarios/clients.cjs) | `iot` | 项目操作员仅可更新指定组的版本 2、3，管理员管理模块 | 直接调用全局控制、跨项目预览或执行、跨项目任务查看、越界版本、查看者控制和设备代签均被拒。 |

完整平台均使用 `full`，覆盖所有模块共存。实现中按以下步骤交叉核实。

1. Gitea 推送报文用临时密钥签名。Git HTTP 服务和两个临时 SSH 工作目录实际检出、构建、传递目录并部署。入口将受限参数 `RELEASE` 固定为 `v1`。生产 `v2` 的 `/health` 返回 200，业务 `/orders` 返回 503。经独立批准恢复已验证的 `v1`，业务检查恢复 200。核对回滚关系、原产物 ID、摘要及申请、审批、执行三类审计。另测产物变更、权限撤销、写入结果不明和人工核实。过期用例只移动测试库中一张已批准申请的期限。
2. SSH 批次为 1、20、20、20、20、19。峰值并发不超过 4。第 4 台返回非零退出码，所属批次达到 95% 后放行。任务保留 99 个成功和 1 个失败，只有失败目标可重试。每次检查任务目标顺序、下发次数和确认审计。
3. 服务监控分别核对日志内容、停机与恢复事件 ID、两条站内通知和只读权限。切回精简预设时不轮询项目关联实例，重新启用项目后原关联仍存在。
4. 两间机房共用一个图和一个温度订阅。温度高于 30 °C 时，按来源选中房间，读取当前值、发送站内告警、开启 WSS 空调，再控制 HTTPS 插座。用回执、独立空调状态上报和插座实测字段逐一核对。回到 26 °C 后，再补传一小时前的高温样本。每轮合计两次事件启动、四个设备动作、两条告警。物联预设走原生 MQTT over TLS，完整预设走 MQTT over WSS。两种传输均独立于设备原生 WSS。
5. 三台信息屏回报 25% 和 80% 进度。在途强制断开一台，重连只对账。排空时三台继续提交已有操作的回执，禁止新动作，停用后连接退出。重新启用后使用新连接确认下一次配置及实际版本。每轮共六个独立操作。

## 结果范围

本地复验使用 Debian 13 amd64、Go 1.27.5、Node.js 24.22.3、Git 2.56.1、Chromium 156 和 PostgreSQL 16.16。SQLite 使用随 Go 应用编译的驱动。逐项结果和对应提交记录在工单及 PR 的检查日志中。

使用实际 Go 处理器、队列、协议和数据库。构建部署用进程内 HTTP 路由和受控 Worker，其余四项启动独立 Go 进程。模拟 Gitea 发件端、SSH 目标、系统服务、Broker、网关和终端均为临时测试设施。未接入生产仓库、实体设备或公网服务。节点状态证据来自模拟设备，不能证明真实断电、物理制冷、厂商固件行为、网络跨区延迟或生产容量。

另外在本地非 root 临时实例上按[迁移试点](jenkins-migration-pilot.md)校验 Gitea 1.24.6 程序，复跑真实签名 Hook 和私有 Git LFS，双库均通过。OpenSSH 回环连接也通过。下列专项独立于 20 份场景记录，未提供指定程序时测试框架可能跳过。

```bash
# VEYOPS_TEST_GITEA 指向按试点文档核过摘要的程序，另需 git-lfs。
node tools/node-management/test-database.cjs go test -race -count=1 -v \
  -run '^TestGitea(Migration|LFS)$' ./internal/control
VEYOPS_TEST_SSHD=/usr/sbin/sshd go test -count=1 -v -run '^TestOpenSSH$' ./internal/transport
```

更多说明见[节点验收](node-acceptance.md)、[项目授权](project-grants.md)、[机房角色](project-scenes.md)、[设备 WSS](device-wss.md)、[MQTT](mqtt.md)和[在线启停](module-lifecycle.md)。
