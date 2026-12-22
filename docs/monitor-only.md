# 单独运行服务监控

服务监控保存独立的名称、匹配规则和节点位置。主机仅需可验证的 SSH 连接和所需的只读权限。systemd 需要读取服务状态，采集日志另需读取 journal。Docker 通过远端 Engine 读取容器。不要为查看者提供 SSH 密码或 Docker Socket 访问权限。

## 配置与使用

在已设置持久数据目录、密钥和数据库的独立 Go 主机上运行以下命令。首次安装先迁移。切换现有实例前先备份并排空，保留原有数据、密钥和主机指纹。

```sh
export VEYOPS_MODULES=core,access,resources,nodes,credentials,servers,monitor,logs,notifications
./veyops migrate
./veyops check-standalone
./veyops serve --standalone
```

1. 在凭据中心创建 SSH 凭据。在节点管理中添加服务器，核对并接受主机指纹。
2. 打开「服务管理」并选择「接入服务」。添加位置、选择节点，再从已有实例选择 systemd 单元或容器。也可手工输入单元名、容器名或 Compose 项目和服务。
3. 打开状态监控、异常告警和所需位置的日志采集。保存后到运行状态页检查最近检查时间，在服务日志页按位置过滤。站内通知可直达故障位置，维护期间保留事件并抑制通知。
4. 全局搜索按监控名或运行名定位，API 使用 `GET /api/v1/resources/search?kind=MONITOR&q=…`。监控直达地址为 `#/service-management/{id}`，原链接继续有效。

仅查看者可以读取已登记状态、清单、日志和收到的告警。编辑、刷新和维护窗口需要运维权限。共享的只读清单接口只提供列表，额外的执行命令、实例控制、配置导出与发布入口仍按各自模块和角色校验。日志和站内通知分别可选，执行链、交付、容器管理和消息代理均非必需。

## 保留关联

全量安装中绑定到项目服务的监控，只有在项目与交付模块同时可用、项目与服务均未归档时才参与查询与采样。关闭模块会让这些位置休眠。原始关联、配置、采样进度与仍在保留期内的历史保留，不会改成全局可见的独立监控。恢复时沿用同一位置和游标，到下次到期再采样。独立监控继续工作。

## 隔离复验

准备已构建的 Web、Go 二进制、Playwright Core、Chromium、ssh2 和专用 PostgreSQL 测试实例。运行 `VEYOPS_BINARY=/path/to/veyops VEYOPS_CHROMIUM_EXECUTABLE=/path/to/chromium VEYOPS_TEST_POSTGRES_URL=… node tools/platform/monitor.mjs`。脚本同时覆盖 SQLite 与 PostgreSQL，使用本地 SSH 测试端返回 systemd 和 journal 数据，检查后台自动采样、浏览器请求与只读权限，再在同一数据库切换组合。无需真实主机或远程写操作。
