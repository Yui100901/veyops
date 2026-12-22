# 产品模块依赖与扩展点

由 `go run ./tools/modules` 生成。实线指向必需模块，虚线指向可选模块。可选模块缺失时，只停用所列模块提供的相应能力。

```mermaid
graph LR
  core[基础平台]
  access[账号与权限]
  credentials[凭据]
  resources[资源目录]
  nodes[节点与分组]
  servers[服务器接入]
  https[HTTPS 网关]
  wss[设备 WSS]
  mqtt[MQTT 接入]
  telemetry[属性与数据]
  events[事件]
  actions[节点控制]
  operations[服务器运维]
  projects[项目]
  flows[执行链]
  containers[容器与镜像]
  delivery[构建与发布]
  monitor[服务监控]
  logs[日志]
  notifications[通知]
  ai[AI 助手]
  access --> core
  credentials --> access
  resources --> access
  resources -.-> nodes
  resources -.-> projects
  resources -.-> delivery
  resources -.-> containers
  resources -.-> monitor
  nodes --> resources
  servers --> nodes
  servers --> credentials
  https --> nodes
  https --> credentials
  wss --> nodes
  wss --> credentials
  wss -.-> actions
  wss -.-> telemetry
  wss -.-> events
  mqtt --> nodes
  mqtt --> credentials
  mqtt -.-> actions
  mqtt -.-> telemetry
  mqtt -.-> events
  telemetry --> nodes
  telemetry -.-> https
  telemetry -.-> mqtt
  telemetry -.-> wss
  telemetry -.-> events
  telemetry -.-> projects
  events --> resources
  events -.-> nodes
  events -.-> mqtt
  events -.-> wss
  events -.-> https
  events -.-> monitor
  events -.-> projects
  events -.-> flows
  events -.-> delivery
  events -.-> notifications
  actions --> nodes
  actions -.-> https
  actions -.-> mqtt
  actions -.-> wss
  actions -.-> servers
  operations --> servers
  operations -.-> actions
  operations -.-> notifications
  projects --> resources
  projects -.-> nodes
  flows --> projects
  flows -.-> delivery
  flows -.-> operations
  flows -.-> actions
  flows -.-> events
  flows -.-> telemetry
  flows -.-> logs
  flows -.-> notifications
  containers --> servers
  delivery --> flows
  delivery --> servers
  delivery -.-> containers
  monitor --> servers
  monitor -.-> notifications
  monitor -.-> projects
  monitor -.-> delivery
  monitor -.-> logs
  monitor -.-> operations
  monitor -.-> containers
  logs --> resources
  logs -.-> monitor
  logs -.-> nodes
  logs -.-> https
  logs -.-> mqtt
  logs -.-> wss
  logs -.-> events
  logs -.-> telemetry
  notifications --> access
  notifications -.-> credentials
  ai --> credentials
  ai -.-> operations
  ai -.-> flows
  ai -.-> delivery
  ai -.-> containers
```

| 标识 | 模块 | 提供能力 | 消费必需模块 | 消费可选模块 |
| --- | --- | --- | --- | --- |
| core | 基础平台 | health、settings、queue、audit、history、backup |  |  |
| access | 账号与权限 | session、authorize | core |  |
| credentials | 凭据 | vault | access |  |
| resources | 资源目录 | resolve、search | access | nodes、projects、delivery、containers、monitor |
| nodes | 节点与分组 | nodes、groups、capabilities | resources |  |
| servers | 服务器接入 | ssh | nodes、credentials |  |
| https | HTTPS 网关 | https.ingress、https.dispatch | nodes、credentials |  |
| wss | 设备 WSS | wss.ingress、wss.dispatch | nodes、credentials | actions、telemetry、events |
| mqtt | MQTT 接入 | mqtt.ingress、mqtt.dispatch | nodes、credentials | actions、telemetry、events |
| telemetry | 属性与数据 | report、history.read | nodes | https、mqtt、wss、events、projects |
| events | 事件 | event.publish、event.consume | resources | nodes、mqtt、wss、https、monitor、projects、flows、delivery、notifications |
| actions | 节点控制 | preview、dispatch、receipt | nodes | https、mqtt、wss、servers |
| operations | 服务器运维 | command、operation.schedule、files | servers | actions、notifications |
| projects | 项目 | project | resources | nodes |
| flows | 执行链 | compile、run、trigger、decision | projects | delivery、operations、actions、events、telemetry、logs、notifications |
| containers | 容器与镜像 | inventory、image | servers |  |
| delivery | 构建与发布 | git、build、release、approve、rollback | flows、servers | containers |
| monitor | 服务监控 | sample、alert、maintenance | servers | notifications、projects、delivery、logs、operations、containers |
| logs | 日志 | logs.read、logs.collect | resources | monitor、nodes、https、mqtt、wss、events、telemetry |
| notifications | 通知 | inbox、mail | access | credentials |
| ai | AI 助手 | agent | credentials | operations、flows、delivery、containers |

[入口及旧开关](../internal/modules/routes.tsv) · [任务、计时器、订阅、界面、工具与表](../internal/modules/entries.txt) · [耦合清单及替代接口](../tools/modules/edges.tsv) · [装配与检查](modules.md)
