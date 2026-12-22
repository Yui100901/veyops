# 项目工作台

在「项目发布 → 新建项目」中选择「仅引用资源」，可从空的资产清单开始。在资源页搜索已有对象、确认引用，再到权限页配置[项目资源授权](project-grants.md)。引用只说明项目使用哪些对象。读取某个字段、订阅事件、手动控制和自动执行都要单独授权。受限成员仍从授权工作台进入，已有项目管理员、操作员和只读角色继续生效。

## 创建和开关

- `POST /api/v1/projects` 支持 `"workspace":{"flows":false,"delivery":false}`。此时无需指定画布，也不要附带仓库、产物、环境集合或服务。只使用平台执行链可单独开启 `flows`。省略 `workspace` 时沿用已安装模块的默认配置，完整安装保留原来构建模板和 `initialCanvas: "EMPTY"` 选项。
- `GET /api/v1/projects/{project}/workspace` 获取项目概览、实际开关、安装范围与修订。导航依此显示。详情、监控、变量和触发器在选中对应页面后加载。已有执行图、服务、产物与部署深链接保留。
- 在概览中更改开关，或向同一地址 `PUT` 提交 `workspace` 和 `expectedRevision`。首次启用执行链会创建一份空白画布。重复开启不会覆盖已有数据。停止前应等待运行结束。关闭执行链会暂停入口规则和事件订阅，关闭交付会暂停常规触发器。恢复后应检查权限、重新预检并按需启用规则。

## 共享、解除与恢复

`GET` 和 `POST /api/v1/projects/{project}/workspace/resources` 分别用于列出与引用资源。请求体为 `{"ref":{"module":"nodes","kind":"NODE","id":"…"}}`。授权自动关联引用，迁移也补录已有未撤销授权。列表显示来源、创建人、有效或待审批授权数、其他引用项目数。设备和设备组分别计数。

解除前，对条目调用 `POST …/{link}/preview-unlink`。核对将撤销的直接授权，使用返回的 `impact` 作为 `expectedImpact` 调用 `POST …/{link}/unlink`。带授权的解除操作由管理员确认。关联授权变化后要重新预览。解除只修改本项目，保留设备、历史和其他项目。组授权与单设备授权独立，解除单独引用不会取消另一条组授权。

原有删除入口执行归档，暂停自动触发。在项目列表打开「已归档」可恢复。API 为 `GET /api/v1/projects/archived` 和 `POST /api/v1/projects/{project}/restore`，提交列表返回的 `archivedAt`。恢复保留配置、版本、授权记录及其修订。自动规则不会自行恢复。

## 验收

配置与节点浏览器验收相同的 Go 程序、前端产物、Chromium 及 PostgreSQL 后，运行 `node tools/platform/workspaces.mjs`。脚本在独立双库中检查精简安装、共享授权、按需恢复、实际 HTTP 请求、窄屏、旧服务深链接、默认模板和部署页面。Go 用例 `TestProjectWorkspace`、`TestProjectReferencesAreLocal` 和 `TestProjectWithoutDelivery` 补充并发修订与权限边界验证。
