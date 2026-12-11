# 任务日志订阅对照

在仓库根目录运行 `npm run build -w apps/api`，将同一提交的 `veyops` 可执行文件的绝对路径设为 `VEYOPS_BINARY`。以下命令分别使用临时 SQLite 文件和隔离的 PostgreSQL schema。后者需要 `VEYOPS_TEST_POSTGRES_URL` 指向允许创建测试 schema 的数据库。

```sh
node tools/go-wave3/commands.cjs sqlite --log-subscriber-report artifacts/log-load/sqlite.json
node tools/go-wave3/commands.cjs postgres --log-subscriber-report artifacts/log-load/postgres.json
```

脚本先预热两个实现。每档使用 1、20、100 个订阅者之一，每个实现测三轮，并交替先后顺序。客户端登录后访问当前提交的 Nest 或 Go 任务日志 SSE。所有订阅者确认读到首行后，夹具追加同一段 UTF-8 日志。每条流检查内容、连续的字节偏移和结束回执。报告包含提交、二进制校验和、运行环境、每轮任务和请求标识、从追加到收到完整内容的 p50/p95/p99、吞吐和收到全部结束回执所用时间。

各档取三轮 p95 的中位数进行比较。Go 比 TS 慢超过 10% 时报告为 `needsReview`，需要核对同机复测结果和原因。订阅延迟包含服务端轮询间隔。该场景测量已连接客户端的日志分发，主机采集、SSH 和任务排队另行测量。

## 多目标 SSH 命令对照

将上面命令中的参数替换为 `--host-load-report artifacts/host-load/sqlite.json`（PostgreSQL 使用单独的文件名）。每个实现预热一次，随后以最多 10 路并行对 1、10、50 个已登记目标分别执行三轮短命令。所有目标通过同一个本地 SSH 夹具连接，以不同的登录名记录实际下发次数。每轮对照任务、目标回执和 SSH 请求，要求每个目标恰好执行一次。

同一数据库先运行 Go 内嵌 Worker，再停止它并启动 TS Worker。报告分别记录任务登记至领取的排队时间、领取至目标完成的 p95，以及包含排队的端到端目标 p95 和吞吐量。50 个目标共用一个 SSH 地址，受每地址最多 4 个并发连接的限制。报告按目标数比较三轮 p95 的中位数并标记超过 10% 的退化。数字包含 Worker 调度、SSH 握手和本机数据库开销。真实多机网络性能需另行测量。 Linux CI 还记录提交至收到结束回执期间整套本地进程的 CPU 时间和前后两次 RSS（包含夹具和 API，Go 模式包含子进程）。其他平台将资源测量记为 `null`。
