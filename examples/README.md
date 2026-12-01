# 测试项目示例

这里保存可以单独建仓的测试项目源码。VeyOps 的启动、`npm run build` 和 `npm test` 使用 `apps/`。示例按需安装各自的依赖并生成 `dist/`。

| 目录                                         | 用途                                                                 |
| -------------------------------------------- | -------------------------------------------------------------------- |
| [go-http](go-http/DEPLOY.md)                 | 用 Go 构建 Linux 可执行文件，检查 HTTP 健康接口。                    |
| [java-http](java-http/DEPLOY.md)             | 用 JDK 生成可运行的 JAR，验证构建机与运行机的 Java 环境。            |
| [rust-http](rust-http/DEPLOY.md)             | 用 Rust 生成可执行文件，验证架构和本机链接环境。                     |
| [python-http](python-http/DEPLOY.md)         | 用 Python 标准库生成可部署的 zipapp。                                |
| [typescript-http](typescript-http/DEPLOY.md) | 用同一个项目验证 npm 和 pnpm、不同分支及环境配置。                   |
| [react-static](react-static/DEPLOY.md)       | 用 Vite 构建静态站点并检查页面和资源。                               |
| [nestjs-http](nestjs-http/DEPLOY.md)         | 构建 NestJS 服务并打包生产依赖，检查 HTTP 路由和进程。               |
| [static-site](static-site/)                  | 用简单静态页验证目录产物，也可将页面打包为 Docker 镜像。             |
| [docker-auth](docker-auth/DEPLOY.md)         | 用 Docker 和 Compose 验证带 TLS 鉴权的镜像仓库，以及按 Digest 交付。 |

## 在当前版本中使用

1. 将一个示例放入测试 Git 仓库，在项目中登记仓库。开始节点选择 Git 版本和执行服务器。
2. 在目标端运行构建命令。若登记的是整个 VeyOps 仓库，构建节点的工作目录为 `<仓库目录>/examples/<示例>`。单独建仓时填 `<仓库目录>`。仓库目录名称由克隆地址末段去掉 `.git` 得到。
3. 在项目的「产物」页创建定义。文件和目录的相对路径从该次工作区根目录计算，例如 `<仓库目录>/examples/go-http/dist/veyops-go`。在结束节点选择该定义登记。
4. 在部署流的开始节点引用产物。命令通过页面显示的 `VEYOPS_ARTIFACT_*` 变量读取产物路径或镜像名，再复制到持久目录、启动服务并检查健康。完整操作见 [执行流交付指南](../docs/执行流交付.md)。

以下构建命令在对应示例目录中执行。四个 HTTP 示例使用语言标准库，启动后默认监听 `127.0.0.1:8080`，可通过 `PORT` 更改。健康检查路径为 `/healthz`。

| 示例   | Linux 构建命令                                                                                                                                                                                | 输出                     |
| ------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------ |
| Go     | `mkdir -p dist && GOMAXPROCS=2 CGO_ENABLED=0 go build -p 2 -trimpath -o dist/veyops-go .`                                                                                                     | `dist/veyops-go`         |
| Java   | `mkdir -p dist build/classes && javac --release 17 -d build/classes src/main/java/HealthServer.java && jar --create --file dist/veyops-java.jar --main-class HealthServer -C build/classes .` | `dist/veyops-java.jar`   |
| Rust   | `mkdir -p dist && rustc --edition=2021 -O src/main.rs -o dist/veyops-rust`                                                                                                                    | `dist/veyops-rust`       |
| Python | `mkdir -p dist && python3 -m zipapp app -o dist/veyops-python.pyz`                                                                                                                            | `dist/veyops-python.pyz` |

各示例的 `DEPLOY.md` 记录验收时使用的命令和配置。文中的管理端构建、`outputPath`、受管发布等平台字段属于历史版本，当前配置以上述执行流指南为准。

## 历史验收资料

[refactor-stage0](refactor-stage0/README.md) 保存早期执行图的 YAML 配置和固定提交快照。`tools/acceptance/refactor-demo.cjs` 与 `tools/acceptance/p1-linux.sh` 仍按此路径读取它，用于复现对应版本的验收。该图使用旧发布契约，当前版本请从执行图模板建立测试链。
