package control

import (
	"regexp"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/tasklog"
)

const diagnoseTool = "diagnose_deployment"

type failureFinding struct {
	Code       string `json:"code"`
	Suggestion string `json:"suggestion"`
}

var failurePatterns = []struct {
	pattern *regexp.Regexp
	finding failureFinding
}{
	{regexp.MustCompile(`(?i)pull access denied|manifest unknown|no matching manifest|failed to (?:resolve|pull)\b|toomanyrequests|image pull|镜像拉取`),
		failureFinding{"IMAGE_PULL", "核对镜像名称、平台架构、标签或 Digest、Registry 鉴权和目标的 DNS、TLS 与代理，再选择重试。"}},
	{regexp.MustCompile(`(?i)Docker (?:Engine (?:拒绝访问|请求失败|API 版本)|引擎已变化|socket|连接的 SSH 凭据)|SSH 服务(?:拒绝|不支持) Unix socket 转发|无法连接 Docker socket`),
		failureFinding{"DOCKER_ENGINE", "核对目标服务器的 SSH 身份、转发策略、Docker socket 路径、访问权限和 Engine API 版本。"}},
	{regexp.MustCompile(`(?i)could not get lock|unable to acquire.*lock|lock-frontend|another process.*(?:apt|dpkg)`),
		failureFinding{"PACKAGE_BUSY", "查看包管理器是否仍在运行，等待事务结束后再检查。不要终止其他包管理器或删除锁。"}},
	{regexp.MustCompile(`(?i)cannot open shared object file|error while loading shared libraries|library not found|pkg-config.*not found|fatal error:.*\.h: no such file`),
		failureFinding{"MISSING_LIBRARY", "从固定提交中的依赖清单核对缺少的库，并确认构建镜像或目标能提供对应版本。"}},
	{regexp.MustCompile(`(?i)command not found|docker: 'compose' is not a docker command|executable file not found|缺少 (?:Git|Docker|构建工具)|目标主机找不到 Docker CLI|目标主机无法执行 docker compose|\b(?:npm|node|docker|git|nginx): not found`),
		failureFinding{"MISSING_TOOL", "巡检目标工具和构建位置，按项目需要选择审核过的初始化方案或修正构建镜像。"}},
	{regexp.MustCompile(`(?i)ETIMEDOUT|ECONNREFUSED|EAI_AGAIN|network is unreachable|failed to fetch|could not resolve|temporary failure resolving|certificate verify failed|curl: \([56728]+\)`),
		failureFinding{"DOWNLOAD", "核对目标访问依赖源的 DNS、网络、代理及证书。保持 TLS 校验，验证依赖源可用后再重试。"}},
	{regexp.MustCompile(`(?i)address already in use|EADDRINUSE|port is already allocated`),
		failureFinding{"PORT_OCCUPIED", "核对配置使用的端口和现有服务归属，选择该环境的可用端口。"}},
}

func diagnoseFailure(status, log string, exit127 bool) []failureFinding {
	findings := []failureFinding{}
	switch status {
	case "NEEDS_ATTENTION":
		return []failureFinding{{"STATE_UNCERTAIN", "先核对实际发布状态、进程和发布锁，等待人工确认后再决定是否重试。"}}
	case "TIMED_OUT", "FAILED", "PARTIAL_FAILED":
	default:
		return findings
	}
	for _, item := range failurePatterns {
		if item.pattern.MatchString(log) {
			findings = append(findings, item.finding)
			if item.finding.Code == "MISSING_TOOL" {
				exit127 = false
			}
		}
	}
	if status == "TIMED_OUT" {
		findings = append(findings, failureFinding{"TIMEOUT", "检查网络和包管理器事务，核对进程已停止后再安排重试。"})
	}
	if exit127 {
		findings = append(findings, failureFinding{"MISSING_TOOL", "退出码为 127，请核对构建和部署所需工具是否可用。"})
	}
	return findings
}

// Step keys may include user-controlled node IDs. Only the fixed phase
// vocabulary, execution status and bounded exit code can leave the process.
func diagnosticPhase(key string) string {
	phase, _, _ := strings.Cut(key, ":")
	switch phase {
	case "install":
		return "INSTALL"
	case "build":
		return "BUILD"
	case "script":
		return "SHELL"
	case "checkout":
		return "CHECKOUT"
	case "PREPARE", "CHECKOUT", "ENVIRONMENT", "INSTALL", "BUILD", "TEST", "SHELL", "MANAGER_BUILD", "PACKAGE", "ARTIFACT", "IMAGE", "TRANSFER", "DEPLOY", "START", "HEALTH_CHECK", "CLEANUP":
		return phase
	}
	return "UNKNOWN"
}

func (q *request) deploymentDiagnosis(id string) (object, error) {
	var status, key, summary string
	if err := q.row("select status,coalesce(log_file_key,''),coalesce(error_summary,'') from tasks where id=? and deleted_at is null", id).Scan(&status, &key, &summary); err != nil {
		return nil, err
	}
	steps, err := q.rows(`select step_key,step_type,status,exit_code from task_steps where task_id=? and status in (`+failedTaskStates+`) order by step_order,id limit 20`, id)
	if err != nil {
		return nil, err
	}
	failed := []object{}
	exit127 := false
	for _, step := range steps {
		phase := diagnosticPhase(field(step, "step_key"))
		if phase == "UNKNOWN" {
			phase = diagnosticPhase(field(step, "step_type"))
		}
		row := object{"key": phase, "status": step["status"], "exitCode": nil}
		if code, ok := step["exit_code"].(int64); ok && code >= 0 && code <= 255 {
			row["exitCode"] = code
			exit127 = exit127 || code == 127
		}
		failed = append(failed, row)
	}
	var log string
	if slices.Contains([]string{"FAILED", "PARTIAL_FAILED", "TIMED_OUT"}, status) {
		log, err = tasklog.Tail(taskLogDir(), key)
		if err != nil {
			return nil, reject(422, "无法读取任务日志")
		}
	}
	return object{"taskId": id, "status": status, "findings": diagnoseFailure(status, log+"\n"+summary, exit127), "failedSteps": failed}, nil
}
