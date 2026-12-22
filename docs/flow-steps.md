# 执行链步骤

项目执行图的 `GET /projects/{project}/execution-graph/catalog` 返回 `steps`。步骤由编译进 Go 二进制的提供方按类型和整数版本注册。旧画布未写 `stepVersion` 时按 1 读取，`FUNCTION.operation` 在编译后仍为原来的类型。历史模块字段 `moduleVersion` 属于旧端口协议，不能充当步骤版本。

| 约定 | 使用方式 |
| --- | --- |
| `provider`、`type`、`version` | 旧实现和新版本可同时保留，严格匹配，缺失时标出步骤 ID 和版本 |
| `inputs`、`outputs`、`editor` | 原生表单继续使用原节点字段，通用表单仅接受 `settings` 内声明的普通标量 |
| `modules`、`permissions`、`resources` | 模块装配决定可用性，入口与资源授权仍由服务端校验 |
| `effect`、`timeoutSeconds`、`recovery` | 事务内计算、按时间唤醒、等待决定或观察已绑定任务。时间为协议上限，0 表示使用执行链期限 |
| `historical`、`unavailable` | 历史动作由原协议处理。缺失提供方的配置可查看，不能保存、发布或用受影响入口发起运行 |

## 添加提供方

普通值计算使用 `internal/flowsteps.RegisterPure`。声明字段类型、必填状态并提供同步、确定、有界且不做外部 I/O 的 Go 函数。该函数只接收声明过的普通参数，结果在同一事务内校验并保存。重复注册、敏感字段、额外返回值或错类型会被拒绝。没有从 HTTP、数据库、脚本或插件装载实现的接口。

需要远端执行的步骤使用受信任的专有协议。服务器命令和交付提供方生成规范化程序，已有指纹、命令摘要、任务领用、重试、工作区清理和产物核对继续生效。缺少提供方不能将动作当作已完成。运行器只读取所选入口的发布快照，恢复时再次核对协议。

## 验证

`TestRegisteredSteps` 在测试二进制中单独注册 v2 数值步骤，通过真实 HTTP 路由保存、发布和运行，再查历史。测试同时覆盖错误版本、关闭交付模块、恢复原配置以及同图独立入口。`TestTemplatesMatchTypeScript` 用固定样本逐字段比对多入口模板。
