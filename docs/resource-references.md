# 资源引用与检索

在全局搜索中按名称或标识检索，按类型缩小范围。服务器保留旧的详情入口，在节点类型检索也能找到。网关管理员可从节点详情的“关联资源”查看网关与其他下挂设备，服务器上的服务与容器也可从节点详情查看。

引用保存 `{module,kind,id,version?}`。项目组织这些引用，不复制领域记录。名称、地址和显示顺序都不是标识。`version` 是可选的正整数修订号，与能力版本分开。容器实例使用登记位置 ID 加 `/` 加运行时 ID，重建后应重新选择。产物以逻辑 ID 为准，多个副本共享同一链接。

| 模块 | 类型 |
| --- | --- |
| nodes | NODE、NODE_GROUP |
| servers | SERVER、SERVER_GROUP，分别兼容服务器和纯服务器组，返回规范节点引用 |
| https | GATEWAY，仅管理员 |
| delivery | SERVICE、REPOSITORY、ARTIFACT_DEFINITION、ARTIFACT_VERSION |
| monitor | CONTAINER |

- 登录后 `GET /api/v1/resources/search?q=名称&kind=NODE`，返回最多 30 条及 `hasMore`。省略类型时也返回传统导航项，只有带 `ref` 的条目可引用。原 `/api/v1/search` 和详情链接继续有效。
- `POST /api/v1/resources/resolve` 接收 `{"refs":[{"module":"nodes","kind":"NODE","id":"节点 ID"}]}`，一次 1 至 100 项，结果与输入同序。`AVAILABLE` 提供详情链接、业务状态、相关引用以及可用能力；`ARCHIVED`、`VERSION_MISMATCH`、`MODULE_DISABLED` 需核对领域对象或安装组合。不存在和无权查看统一返回 `UNAVAILABLE`，不得据此猜测名称。全局范围受限账号对两个入口均返回 403。
- 能力查询不授权调用，执行仍需正式预览、确认及派发时重新判定。领域数据的更新或归档只能通过原模块，关联查询没有级联删除操作。

## 复验

在配置好测试 PostgreSQL 后运行 `node tools/node-management/test-database.cjs go test -race ./internal/control -run 'Test(ResourceProviders|AccessBoundaries)'`。构建前端及 Go 服务后，按 [节点验收](node-api.md) 的测试环境执行 `node tools/node-management/directory.cjs` 与 `node tools/node-management/gateways.cjs`，检查旧链接、网关双向跳转、窄屏和受限账号直调。
