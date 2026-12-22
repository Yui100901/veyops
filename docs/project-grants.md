# 项目资源授权

管理员从用户管理打开“项目授权”。为指定范围账号先在资源权限中添加项目，再选择资源、用途、能力版本和允许的参数。修改账号范围会注销旧会话。重登后在授权工作台选择项目。发布环境与服务器命令继续使用[原权限及生产审批](resource-access.md)，本页的设备授权不能运行 SSH。

## 授权边界

| 用途 | 可做的事 | 限制 |
| --- | --- | --- |
| READ | 选择获准引用，读取列出的上报字段 | 空字段列表只可见元数据。其他领域的引用只显示目录信息 |
| LOG | 在日志模块查看已授权范围的运行记录 | 不授予全局搜索、历史任务或凭据访问 |
| SUBSCRIBE | 在事件模块为授权资源订阅 | 不允许借订阅发起控制 |
| CONTROL | 预览、确认、查询本人目标状态及显式重试允许的失败项 | 操作员或管理员，能力版本与授权参数逐一匹配 |
| AUTOMATE | 用不可替换的授权主体执行指定规则和入口 | 能力版本必须允许自动化，不接受手动启动或事件正文提供的账号 |

组授权固定全组顺序和成员修订。组成员变化后请重新授权。动作参数按字段允许值列表核对，包括默认值。READ、LOG、SUBSCRIBE 和动作授权独立。凭据、接入令牌和未选字段不通过授权接口返回。全局角色保留原有职责，若要限制账号只能在项目里操作，选择指定范围访问。

独立审批人须拥有项目权限和操作角色，同时与授权发布人、执行主体不同。待审批授权不会生效。修订会原子撤销旧授权、保留原始记录并创建新授权。范围、角色或账号安全信息变更后需重新核对授权。撤销会阻止未发目标，已发操作继续保存回执与待核实证据。

## HTTP 接口

基址 `/api/v1/projects/{projectId}/resources`。使用本人登录会话，禁止从设备消息传递主体。

- 管理员 `POST /grants/preview`，提交下例。确认返回范围后，原请求附加 `stamp` 提交至 `POST /grants`。修订在两个请求同时附加 `replaceId`、`expectedRevision`。组授权使用 `NODE_GROUP`。
- `GET /grants` 获取本人可用、待审批的记录。管理员可看历史。`POST /grants/{grantId}/approve` 或 `/revoke` 携带 `expectedRevision`。
- `GET /search?q=关键词` 与 `POST /resolve` 使用[统一引用](resource-references.md)，只显示本人已取得授权的资源。`GET /grants/{grantId}/data` 读取许可字段。
- 将原 `/node-actions/preview`、`/execute`、`/confirmation` 和 `/retry-preview` 的请求体发至 `/grants/{grantId}/actions/` 下的相应接口。用 `GET /grants/{grantId}/tasks/{id}` 查询状态。确认编号请在首次提交前生成，响应丢失时复用。任务保存原始授权、修订、发布人、来源和执行主体。派发前再次复核。

```json
{
  "terms": {
    "subjectId": "账号 ID",
    "ref": {"module":"nodes","kind":"NODE","id":"插座 ID"},
    "capability": {"id":"power.set","version":1},
    "purpose": "CONTROL",
    "parameters":{"on":[true]},
    "approverId":"独立审批人 ID"
  }
}
```

## 验证方法

设置隔离的 `VEYOPS_TEST_POSTGRES_URL`，运行 `node tools/node-management/test-database.cjs go test -race ./internal/control -run 'TestProject(ResourceGrants|GrantQueue|GrantRevision|RulePermit)'`，覆盖双项目分权、字段过滤、撤权和回执。构建 Web 与 Go，设置 `VEYOPS_NODE_BINARY` 和浏览器环境，运行 `node tools/platform/grants.cjs`，用三个独立会话走通授权、拒绝、独立审批、执行与撤销。
