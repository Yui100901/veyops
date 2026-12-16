# 从内置模板添加执行流

打开项目执行图的草稿，选择「添加执行流 → 系统内置」。已有的最小、完整模板保留三个入口，共享步骤，允许先插入再编辑。其他模板以当前已保存的草稿为基础，先填参数，再预览并追加。可以在预览中复制为[自定义模板](custom-execution-templates.md)。

| 选择 | 模板 ID | 新增入口 | 需要核对的内容 |
| --- | --- | --- | --- |
| 构建并部署 | `BUILD_DEPLOY` | 1 | 同一入口使用本次构建的产物 |
| 仅构建登记 | `BUILD_ONLY` | 1 | 只包含构建流程，按选择登记输出 |
| 仅部署或历史回滚 | `HISTORY_DEPLOY` | 1 | 选择已有产物定义，启动时选择历史版本，不检出或构建 |
| 并行构建后部署 | `PARALLEL_DEPLOY` | 1 | 前端、后端各自构建，汇合后检查，检查通过才部署 |
| 构建成功后自动部署 | `BUILD_DISTRIBUTE` | 2 | 一台构建机，一个部署入口，可选多台部署目标 |
| 使用已有上游部署 | `FROM_UPSTREAM` | 1 | 选择草稿中已有的上游入口和它登记的输出 |
| 一次构建，分路部署 | `SPLIT_DEPLOY` | 3 到 7 | 一次构建，各路分别选择上游产物、服务、命令和服务器 |

## 在 A 上构建，交给 B 和 C 部署

1. 先在项目内登记产物定义，如目录 `site`、文件 `config` 和 Docker 镜像 `api`。路径类产物按工作区根目录配置相对路径。
2. 若 B、C 使用相同命令，选择「构建成功后自动部署」，在下游同时选 B 和 C。若 B 接收站点目录而 C 接收镜像和清单，选择「一次构建，分路部署」。上游只选 A。
3. 选择仓库与版本。选定仓库时构建命令在首仓目录内执行。下游命令使用产物选择框中列出的环境变量，例如 `"$VEYOPS_ARTIFACT_SITE"`，不依赖 A 的工作区。请检查目标主机支持跨机分发，SSH 凭据和指纹有效，镜像有可用的来源。
4. 预览入口、目标、来源与命令，选择「追加并保存草稿」。项目草稿和所有关联规则在同一事务中写入。退出预览不会写入这些内容。未保存的其他画布修改须先保存。
5. 由管理员检查发布内容、目标自动执行授权和上游触发设置。发布后规则依然暂停，需要单独启用。上游失败时不触发。上游产物不可用时检查分发和校验结果，系统不会改用历史版本。

「让 AI 填写」保留已选项目、模板和资源，将请求放入助手输入框，需手动发送。表单中的命令文本不会一并发送。手工展开不需要配置模型。

## 接口与验证

[API](API.md) 的预览与追加接口使用相同的 `parameters`。填写 `name` 和模板所需字段，选择项目已有资源。手工分发还需指定一个上游服务器和每个下游的目标。分路时每个 `downstream` 填 `name`、`serverIds`、`artifactSlugs` 和 `deployCommand`。下游通过标识引用上游 `artifactIds` 中的定义。下游规则固定为 `SUCCESS`，输入来源是 `UPSTREAM`。草稿修订冲突返回 409，刷新后核对此次操作是否已经保存。

```sh
go test ./internal/control -run 'Test(FlowTemplateContracts|SingleFlowTemplates|BuiltinDistribution|GraphPathRun|GraphTriggerBindsEachTarget)$' -count=1
node tools/acceptance/flow-templates-browser.cjs
```

默认使用隔离 SQLite，可设置测试库 `VEYOPS_TEST_POSTGRES_URL` 增加 PostgreSQL。Linux 下的运行测试使用两个回环 SSH 端点和模拟 Docker Engine，检查同机与跨机的目录、文件、镜像，核对同一次构建的版本与投递次数。浏览器测试使用 `PLAYWRIGHT_MODULE` 指向 playwright-core，`BROWSER_EXECUTABLE_PATH` 指向 Chromium，接口由本地样例提供。
