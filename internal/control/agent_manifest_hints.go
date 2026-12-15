package control

import (
	"strings"

	"github.com/Yui100901/veyops/internal/gitmetadata"
)

func (turn *chatTurn) needsBuildHints() bool {
	text := strings.ToLower(turn.text)
	// During migration the existing job and its parameters are authoritative.
	for _, skip := range []string{"jenkins", "迁移", "仅部署", "只部署", "回滚", "历史制品", "历史版本", "只分析"} {
		if strings.Contains(text, skip) {
			return false
		}
	}
	for _, word := range []string{"执行链", "执行流", "流水线", "构建", "部署", "workflow", "build", "pipeline", "deploy"} {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

// These are optional checks for a build, not evidence of installed tools or
// project-specific commands. Only allowlisted kinds select a static hint.
// Never interpolate a manifest path, dependency, script body or repository text.
var buildHints = map[string]string{
	"Go":      "按实际模块目录先运行测试，再编译明确的可执行入口。不要假设所有模块根目录都是 main 包。",
	"Gradle":  "优先使用已登记的 Wrapper。常规 JVM 项目先 clean、test、build，核对 build/libs 下的实际产物。仅确认 Spring Boot 插件时使用 bootJar。Android 按目标区分 APK 与应用包。",
	"Maven":   "优先使用已登记的 Wrapper，按模块执行 clean verify 并核对 target 下的可运行包。不要擅自跳过测试。",
	"Node.js": "按同目录锁文件选择包管理器进行锁定安装，先确认清单存在对应测试或构建脚本，核对框架实际产出目录。",
	"Python":  "按项目锁文件或依赖清单安装到隔离环境，有测试时运行测试。不要把本机构建出的虚拟环境直接复制到其他系统。",
	".NET":    "对已确认的解决方案或项目逐步还原依赖、测试、发布到独立输出目录。部署发布结果时使用产物变量。",
	"Ruby":    "通过 Bundler 核对依赖，仅在确认 Rails 项目和静态资源任务后预编译资源。核对实际应用进程和启动方式。",
	"PHP":     "按 Composer 锁文件核对依赖和扩展，确认框架后再选命令。不要隐式执行数据库迁移。",
	"Rust":    "运行测试后再进行 release 构建。存在 Cargo.lock 时锁定依赖，从清单或显式参数确认可执行文件名。",
	"CMake":   "使用独立构建目录，构建后通过 ctest 验证，再临时安装到工作区的独立目录并登记。安装目录制品不需要系统级安装。",
	"Dart":    "先核对依赖与测试，再按指定平台构建。仅在明确是 Flutter 项目时使用 Flutter 工具和对应输出目录。",
	"Compose": "部署前按实际清单路径验证 Compose 配置，核对所需镜像来自同一构建批次。配置与镜像分别登记。",
	"Helm":    "先校验 Chart 和变量，再应用至明确的命名空间，设置失败回退并核对工作负载就绪状态。",
}

func manifestBuildHints(files []gitmetadata.BuildFile) []string {
	seen := map[string]bool{}
	var result []string
	for _, f := range files {
		if hint := buildHints[f.Kind]; hint != "" && !seen[f.Kind] {
			seen[f.Kind] = true
			result = append(result, f.Kind+" · "+hint)
		}
	}
	return result
}
