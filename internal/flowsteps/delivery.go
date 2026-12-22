package flowsteps

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/Yui100901/veyops/internal/buildreport"
	"github.com/Yui100901/veyops/internal/depcache"
	"github.com/Yui100901/veyops/internal/gitcheckout"
)

// Programs are turned into durable worker tasks by the engine. Neither a
// draft nor a provider callback runs shell commands in the scheduler.
type Instruction struct{ Key, Name, Command string }
type Program struct {
	Config     Object
	Directory  string
	Steps      []Instruction
	Dockerfile *string
	Cache      *depcache.Config
}

func accepts(c Object, keys ...string) bool {
	if c == nil {
		return false
	}
	for k := range c {
		if !slices.Contains(keys, k) {
			return false
		}
	}
	return true
}
func command(n Object) (Program, bool) {
	c := obj(n["shell"])
	if !accepts(c, "command", "timeout", "directory", "continueOnFailure", "retry", "reports") {
		return Program{}, false
	}
	return Program{Config: c, Directory: str(c, "directory"), Steps: []Instruction{{"script", str(n, "name"), str(c, "command")}}}, true
}
func build(n Object) (Program, bool) {
	c := obj(n["build"])
	if !accepts(c, "installCommand", "buildCommand", "repoPath", "timeout", "dockerfilePath", "retry", "reports", "dependencyCache") {
		return Program{}, false
	}
	p := Program{Config: c, Directory: str(c, "repoPath"), Steps: []Instruction{{"install", "安装依赖", str(c, "installCommand")}, {"build", "构建", str(c, "buildCommand")}}}
	if c["dependencyCache"] != nil {
		cache, ok := depcache.Decode(c["dependencyCache"])
		if !ok || strings.TrimSpace(str(c, "installCommand")) == "" {
			return Program{}, false
		}
		p.Cache = &cache
	}
	if c["dockerfilePath"] != nil {
		file := str(c, "dockerfilePath")
		p.Dockerfile = &file
		p.Steps = append(p.Steps, Instruction{"docker-build", "构建 Docker 镜像", ":"})
	}
	return p, true
}
func init() {
	for _, d := range []struct{ provider, name, label, input, handler string }{
		{"servers", "SHELL", "执行命令", "shell", "REMOTE"}, {"servers", "CHECK", "检查", "shell", "REMOTE"},
		{"delivery", "BUILD", "构建", "build", "REMOTE"}, {"delivery", "CHECKOUT", "拉取源码", "checkout", "REMOTE"},
		{"delivery", "SOURCE_REVIEW", "源码审核", "approval", "SOURCE_REVIEW"},
		{"delivery", "LOAD_ENV", "加载环境", "loadEnvironment", "LEGACY"},
		{"delivery", "REGISTER_ARTIFACT", "登记产物", "registerArtifacts", "LEGACY"},
		{"delivery", "DEPLOY_ARTIFACT", "发布产物", "deploy", "LEGACY"},
		{"delivery", "ROLLBACK_ARTIFACT", "回滚产物", "deploy", "LEGACY"},
		{"delivery", "HEALTH_CHECK", "健康检查", "healthCheck", "LEGACY"},
		{"delivery", "APPROVAL", "发布审批", "approval", "APPROVAL"},
	} {
		s := base(d.provider, d.name, d.label, d.handler)
		s.Inputs = []Field{field(d.input, "OBJECT")}
		s.Resources = []string{"SERVER", "WORKSPACE"}
		s.Permissions = append(s.Permissions, "server.execute")
		s.Outputs = []Field{field("taskId", "TEXT")}
		s.Timeout = 86400
		s.Recovery = "OBSERVE_TASK"
		s.Effect = "REMOTE"
		s.Historical = d.handler == "LEGACY" || d.name == "APPROVAL"
		s.Validate = validateDelivery
		switch d.name {
		case "SHELL", "CHECK":
			s.Program = command
		case "BUILD":
			s.Program = build
			s.Resources = append(s.Resources, "BUILD")
		case "CHECKOUT":
			s.Resources = append(s.Resources, "REPOSITORY")
			s.Outputs = []Field{field("sources", "OBJECT")}
		case "SOURCE_REVIEW", "APPROVAL":
			s.Effect = "DECISION"
			s.Recovery = "DECISION"
			s.Timeout = 604800
			s.Permissions = []string{"flow.run", "delivery.approve"}
			s.Outputs = []Field{field("scopeHash", "TEXT")}
		case "REGISTER_ARTIFACT":
			s.Resources = append(s.Resources, "ARTIFACT")
		case "DEPLOY_ARTIFACT", "ROLLBACK_ARTIFACT", "HEALTH_CHECK":
			s.Resources = append(s.Resources, "ARTIFACT", "RELEASE")
		}
		register(s)
	}
}

func Submodules(src Object) bool { _, ok := gitcheckout.Modules(src); return ok }

var publicationSHA = regexp.MustCompile("(?i)^([a-f0-9]{40}|[a-f0-9]{64})$")
var publicationAbsolute = regexp.MustCompile("^[A-Za-z]:")

func HasPathControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 32 || r == 127 })
}

func ValidRef(ref Object) bool {
	name := str(ref, "value")
	switch ref["kind"] {
	case "COMMIT":
		return publicationSHA.MatchString(name)
	case "BRANCH", "TAG":
	default:
		return false
	}
	if name == "" || len(utf16.Encode([]rune(name))) > 255 || name == "@" || name[0] == '-' || strings.HasSuffix(name, ".") || strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.ContainsAny(name, " ~^:?*[\\]") || HasPathControl(name) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func SafeRelative(s string) bool {
	return s != "" && !strings.HasPrefix(s, "/") && !publicationAbsolute.MatchString(s) && !strings.Contains(s, "\\") && !slices.Contains(strings.Split(s, "/"), "..") && !HasPathControl(s)
}

func publicationPath(s string) bool {
	s = strings.TrimSpace(s)
	return s == "" || SafeRelative(s)
}

func validateDelivery(node Object, sources int) (string, string) {
	shell, build := obj(node["shell"]), obj(node["build"])
	if build["dependencyCache"] != nil {
		if _, ok := depcache.Decode(build["dependencyCache"]); !ok || node["type"] != "BUILD" || strings.TrimSpace(str(build, "installCommand")) == "" {
			return "dependencyCache", "请填写安装命令、相对构建目录的依赖锁文件、工具链版本与缓存上限"
		}
	}
	if shell["reports"] != nil || build["reports"] != nil {
		reports := shell["reports"]
		valid := (node["type"] == "SHELL" || node["type"] == "CHECK") && build["reports"] == nil && shell["continueOnFailure"] != true && strings.TrimSpace(str(shell, "command")) != ""
		if node["type"] == "BUILD" {
			reports = build["reports"]
			valid = shell["reports"] == nil && strings.TrimSpace(str(build, "buildCommand")) != ""
		}
		if specs, ok := buildreport.Decode(reports); !valid || !ok || node["type"] == "BUILD" && !specs.Under(str(build, "repoPath")) {
			return "reports", "请为构建、检查或命令配置不同的工作区相对 XML 文件，构建报告需在构建目录下，每种格式限一份，不适用于忽略失败的步骤"
		}
	}
	if shell["retry"] != nil && (node["type"] != "CHECK" || shell["continueOnFailure"] == true || strings.TrimSpace(str(shell, "command")) == "") ||
		build["retry"] != nil && (node["type"] != "BUILD" || build["dockerfilePath"] != nil || strings.TrimSpace(str(build, "buildCommand")) == "") {
		return "retry", "仅允许重试已确认可安全重复的检查命令或普通构建命令"
	}
	switch node["type"] {
	case "BUILD":
		build := obj(node["build"])
		if !publicationPath(str(build, "repoPath")) {
			return "build.repoPath", "请填写不含父级跳转的相对路径"
		}
		if file := str(build, "dockerfilePath"); file != "" {
			if !publicationPath(file) {
				return "build.dockerfilePath", "请填写不含父级跳转的相对路径"
			}
			if path.Clean(strings.TrimSpace(file)) == "." {
				return "build.dockerfilePath", "请选择构建目录下的 Dockerfile"
			}
		} else if strings.TrimSpace(str(build, "buildCommand")) == "" && strings.TrimSpace(str(build, "installCommand")) == "" {
			return "build.buildCommand", "请填写构建命令"
		}
	case "SHELL", "CHECK":
		shell := obj(node["shell"])
		if !publicationPath(str(shell, "directory")) {
			return "shell.directory", "请填写不含父级跳转的相对路径"
		}
		if strings.TrimSpace(str(shell, "command")) == "" {
			return "shell.command", "请填写执行命令"
		}
	case "SOURCE_REVIEW":
		if sources == 0 {
			return "operation", "源码审核需要开始节点的仓库"
		}
	}
	return "", ""
}
