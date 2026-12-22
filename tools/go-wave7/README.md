# 任务日志订阅对照

在独立测试检出中运行 `npm ci`、`npm run build`、`npm run compat:build` 和 `export NODE_PATH="$PWD/apps/api/node_modules"`，将同一提交的 `veyops` 可执行文件的绝对路径设为 `VEYOPS_BINARY`。以下命令分别使用临时 SQLite 文件和隔离的 PostgreSQL schema。后者需要 `VEYOPS_TEST_POSTGRES_URL` 指向允许创建独立临时库的测试集群。

```sh
node tools/go-wave3/commands.cjs sqlite --log-subscriber-report artifacts/log-load/sqlite.json
node tools/go-wave3/commands.cjs postgres --log-subscriber-report artifacts/log-load/postgres.json
```

脚本先预热两个实现。每档使用 1、20、100 个订阅者之一，每个实现测三轮，并交替先后顺序。客户端登录后访问当前提交的 Nest 或 Go 任务日志 SSE。所有订阅者确认读到首行后，夹具追加同一段 UTF-8 日志。每条流检查内容、连续的字节偏移和结束回执。报告包含提交、二进制校验和、运行环境、每轮任务和请求标识、从追加到收到完整内容的 p50/p95/p99、吞吐和收到全部结束回执所用时间。

各档取三轮 p95 的中位数进行比较。Go 比 TS 慢超过 10% 时报告为 `needsReview`，需要核对同机复测结果和原因。订阅延迟包含服务端轮询间隔。该场景测量已连接客户端的日志分发，主机采集、SSH 和任务排队另行测量。

## 多目标 SSH 命令对照

将上面命令中的参数替换为 `--host-load-report artifacts/host-load/sqlite.json`（PostgreSQL 使用单独的文件名）。每个实现预热一次，随后以最多 10 路并行对 1、10、50 个已登记目标分别执行三轮短命令。所有目标通过同一个本地 SSH 夹具连接，以不同的登录名记录实际下发次数。每轮对照任务、目标回执和 SSH 请求，要求每个目标恰好执行一次。

Go 与 TS 各自使用独立的数据库和目录，先停止 Go 再启动旧库 Worker。报告分别记录任务登记至领取的排队时间、领取至目标完成的 p95，以及包含排队的端到端目标 p95 和吞吐量。50 个目标共用一个 SSH 地址，受每地址最多 4 个并发连接的限制。报告按目标数比较三轮 p95 的中位数并标记超过 10% 的退化。数字包含 Worker 调度、SSH 握手和本机数据库开销。真实多机网络性能需另行测量。 Linux CI 还记录提交至收到结束回执期间整套本地进程的 CPU 时间和前后两次 RSS（包含夹具和 API，Go 模式包含子进程）。其他平台将资源测量记为 `null`。

## 第七批路由盘点与真服务验收

`veyops routes` 枚举本次构建能注册的 HTTP 路由及对应开关。构建 API 后运行 `VEYOPS_BINARY=/absolute/path/veyops node tools/go-wave7/route-ownership.cjs /tmp/route-ownership.json`，对比当前 Nest 实际挂载的路由、Go 注册项和冻结清单。报告保留提交、每条路由、原控制器、当前任务处理器以及 36 模块的夹具索引。报告中的 `baselineOwnership` 按冻结模块列出 API、表写入点、计时器和任务处理器，并关联每张表的交接责任域及演练使用的回退版本。冻结后新增的路由单独列出。该静态清单需要配合实际数据库中的运行记录、租约和远端回执核对。当前独立入口在未安装 Nest 时也须通过，见[原生与兼容验证](../../docs/legacy-validation.md)。

向 main 提交迁移分支时，Go cutover acceptance 针对同一修订运行双库迁移、Docker、Git 和负载四项工作流，也支持手动运行。Docker 真服务的指定 Go 测试须实际通过；报告列出跳过项。每次运行的 GitHub Artifacts 保留路由表和带修订的负载数据。

第七批 Worker 优化提交 `e248ff0` 的 Linux 三轮中位值中，50 目标端到端 p95 在 SQLite 上为 Go 1121 ms、TS 1457 ms，在 PostgreSQL 上为 Go 1213 ms、TS 1402 ms。相同两档的领取后 p95 分别为 1100/629 ms、1166/630 ms。1/20/100 个日志订阅者的六个双库组合中，最大的 Go/TS 比值为 1.018。负载使用同一回环 SSH 端点和多条主机登记。[原始报告](https://github.com/Yui100901/veyops/actions/runs/48742751944)
