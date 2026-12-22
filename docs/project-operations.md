# 项目操作

在已启用执行链的[项目工作台](project-workspaces.md)打开「项目操作」。一个操作固定一个已发布的开始节点和版本。管理员负责定义与停用操作。运行使用当前调用成员的权限。可见成员须为具备项目执行权限的管理员或操作员，范围受限的发布账号继续使用授权工作台。

## 配置和调用

1. 在开始节点声明允许来源和运行参数，在结束节点用「读取运行时值」导出需要给调用方的普通字段。发布执行图。若只允许其他流程调用，将开始节点来源设为「流程调用」。
2. 新建操作，选择已发布版本及入口，配置成员、来源、超时和并发上限。单独勾选手动调用或图内调用。图内调用逐条登记**调用项目、调用方开始节点 ID**，默认项目是当前项目。调用方可以是尚未发布的草稿入口。跨项目须明确选择另一项目。
3. 设备控制须另有实际成员的项目资源授权。手动执行用 `CONTROL`。图内调用用 `AUTOMATE`，授权的规则 ID 填 `op-` 加 UUID，入口 ID 填被调入口。可先预留操作标识，再发布带授权的入口，最后用相同标识创建操作。读取、场景、审批和成员授权分别核验。
4. 例如，给「会议模式」定义单选参数 `MODE`，在结束节点读取该参数、导出 `mode`。项目页点击「预览并调用」，选择会议类型及适用的[场景实例](project-scenes.md)，核对目标后确认。新发布版本不会改变该操作。
5. 在另一执行链的「更多节点」添加「调用项目操作」。选择获授权的操作，输入固定值或绑定上游同类型结果。下游可读取命名输出、`status` 与 `childRunId`。修改操作会生成新修订，旧调用保留诊断，需要重新选择和发布。停用也会递增修订，过期提交被拒，历史回执保留。

服务器操作固定单一环境及服务器。例如「部署指定版本」将版本号声明为受约束的运行参数。若有发布保护，项目页提交审批申请，图内步骤自动创建申请并等待。审批人与申请人分离，独立通过后由申请人执行。系统将原始操作、父运行和节点标识与输入一起加密封存，重新核验环境、服务器、角色、版本、基线和父运行。取消、过期、撤权或目标变更后，旧申请不能创建子运行。

图内调用在同一数据库事务内完成计划核验、子运行登记和双向关联。需要在线获取 Git、产物或主机事实才能生成计划的入口请使用项目操作页，图内预检会明确拒绝。父子不能共用同一在途执行服务器。单次调用不能多服务器展开、默认快速启动或整链重试。最多嵌套 5 层、累计展开 32 次，按项目及入口检测递归。每个操作限制 1–32 个并发运行，超时 1–604800 秒，父级剩余时间更短时取较短值。生产审批等待计入父步骤超时。

## HTTP 契约

下列地址相对 `/api/v1/projects/{project}/workspace/operations`。管理员可查配置，其他获准成员只见可用参数和结果。调用请求不能提交来源、调用项目或替换版本。

| 方法与路径 | 请求及结果 |
| --- | --- |
| `GET` | 操作列表，含 `canRun`、`diagnostic`、固定版本、修订、输入输出 |
| `POST /check` | `{id,expectedRevision,spec}`，新增修订从 0 开始，返回 `operation` 和 `contract` |
| `PUT` | 附上 `expectedContract` 确认本次定义 |
| `POST /{id}/disable` | `{expectedRevision}` |
| `POST /{id}/preview` | `{revision,parameters,sceneId?}`，返回 `plan`、`configurationHash` 和保护状态 |
| `POST /{id}/run` | 附上 `expectedConfigurationHash`、`idempotencyKey`，受保护环境另需 `reason`。返回运行详情或审批 ID |
| `GET /api/v1/projects/{project}/execution-graph/runs/{run}` | 父节点的 `childRunId`、审批号和脱敏输出，子运行的 `operation` 快照和 `parentRunId` |

示例定义如下，替换成员和版本后提交。

```json
{
  "id": "op-9ca6ca34-fa49-40a4-adc6-0e2bb78815da",
  "expectedRevision": 0,
  "spec": {
    "name": "会议模式",
    "description": "按场景选择会议类型",
    "flowId": "meeting",
    "version": 2,
    "userIds": ["member-id"],
    "allowedSources": ["MANUAL", "FLOW_CALL"],
    "callers": [{ "flowId": "reservation" }],
    "timeoutSeconds": 600,
    "maxConcurrent": 2
  }
}
```

调用节点 `type` 为 `FLOW_CALL`，`stepVersion` 为 2。`operationCall` 包含 `operationId`、`revision`、`parameters`、`outputs` 和可选的 `sceneId`，其中 `outputs` 必须与操作返回的字段类型表一致。参数映射写入节点 `reads`，缺测策略固定为 `FAIL`。历史 v1 节点仅按原项目、图和版本恢复观察。

## 复验

设置测试 PostgreSQL 连接后执行 `node tools/node-management/test-database.cjs go test -race -count=1 ./internal/control -run '^TestProjectOperation'`。使用已构建的 Go 程序、Web 产物及 Chromium 运行 `node tools/platform/operations.mjs`，验证编辑、窄屏预览、提交、画布及历史双向链接。设备用例使用本地 TLS 测试网关。审批用例使用有发布保护的测试服务器和无副作用步骤，不写入真实生产环境。
