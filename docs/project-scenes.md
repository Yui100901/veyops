# 资源角色与场景实例

在项目工作台进入「场景」。管理员可先定义角色，再把一批实例与已有授权绑定。一个实例代表一个房间或一套发布目标。执行链保存角色标识。启动时才把角色解析成实例内的对象和授权。

## 从一个会议室扩展到整层

1. 在节点管理登记温度计、空调和灯组。按业务需要[授予项目权限](project-grants.md)。事件入口使用温度计的 SUBSCRIBE 授权与对应输出字段，自动动作的 AUTOMATE 授权须锁定事件规则编号和入口标识。手动操作另配 CONTROL。
2. 创建「温度计」「空调」「灯组」角色，选择能力及版本、允许的用途和数量。需要 3 盏灯时上下限均填 3。字段类型来自发布的能力定义，只有声明过的普通字段可用于流程。
3. 添加实例 101，选择成员并为各角色指定授权。可用同一份组订阅覆盖整层温度计，再为每个实例明确选择组中的来源节点。每个控制角色须绑定完整授权目标。需要多个控制目标时使用同类型节点组。
4. 批量配置以完整 JSON 清单为准，遗漏的实例将解绑。提交前预览实例差异、关联入口与事件规则。实例的成员、目标、授权依据或角色契约变化会更新该实例修订。其他实例的修订和队列独立。
5. 在执行图中选「执行资源行为」，选择角色，填写输入并发布。事件规则的来源角色选温度计。预检时系统逐一核对来源与目标。手动运行则显式选择实例，确认本次的实际目标和授权。事件体、步骤参数均不能改写资源身份。

换机后先更新授权和对应绑定，再重新预检受影响的自动规则即可复用原图。旧预览失效，排队和执行途中尚未派发的操作会复核快照。已经发送的动作按原操作编号接收回执。解除角色绑定不删除设备，不修改其他项目授权。

## 批量 API

在 `/api/v1/projects/{project}/workspace/scenes` 使用 GET 读取配置。发送以下结构到 `POST …/preview`，将返回的 `impact` 填入同一请求体的 `expectedImpact`，再向原地址 PUT。每次附带 GET 获得的 `expectedRevision`，初始值为 0。最多 24 种角色与 500 个实例。示例中的成员、节点和授权标识需换成项目内的真实值。

```json
{
  "expectedRevision": 0,
  "spec": {
    "roles": [
      {
        "id": "lights",
        "name": "灯组",
        "kind": "NODE",
        "capability": { "id": "power.set", "version": 1 },
        "inputs": { "on": "boolean" },
        "min": 3,
        "max": 3,
        "operations": ["CONTROL"]
      }
    ],
    "instances": [
      {
        "id": "101",
        "name": "会议室 101",
        "userIds": ["operator-id"],
        "bindings": { "lights": { "groupId": "light-group", "grantIds": ["control-grant"] } }
      }
    ]
  }
}
```

- `resourceAction.roleId` 替代授权与具体目标，保留能力版本、参数及策略。`resourceQuery.roleId` 适用于单节点属性、指标与日志。事件触发规则的 `roleId` 表示授权来源角色。
- 运行预览与确认请求带相同的 `inputs.sceneId`。每个成员只可选择已授权的实例。运行快照保存实例修订、绑定摘要、授权修订和目标。
- 环境角色使用 `kind=ENVIRONMENT`、上下限 1 和 `operations=["DEPLOY"]`。实例绑定 `environmentId` 与 `serverId`。在开始节点选发布环境角色，对应 `start.environmentRoleId`。已有发布环境必须允许该入口与服务器。受保护的环境在「发布审批」选择匹配实例并提交申请，仍由独立审批人审核，申请人执行。实例配置不扩大任何成员的原有范围。

## 验证

`TestProjectSceneRooms` 在 SQLite 和 PostgreSQL 上通过真实 API 创建 100 个合成房间，校验同一发布图、并发上报、分房间排队、8 次 TLS 网关操作和换机隔离。`TestProjectSceneManual`、`TestProjectSceneReading`、`TestProjectSceneEnvironment` 覆盖旧预览、排队换机、成员隔离、属性读取及独立部署审批。用已构建的 Go、前端与 Chromium 运行 `node tools/platform/scenes.mjs` 可复验页面配置和一次真实测试网关派发。
