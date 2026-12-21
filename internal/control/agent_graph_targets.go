package control

import (
	"regexp"
	"slices"
	"strings"
)

const draftHostLabel = `[A-Za-z0-9._-]+(?:[ \t]+[A-Za-z0-9._-]+){0,7}`

// Only complete names in an execution clause are binding. A bare mention,
// example, alias, host address or environment does not choose an SSH target.
var (
	draftHostPair   = regexp.MustCompile(`(?:^|[，,。；;\s]|要求|在)\s*(` + draftHostLabel + `)\s+构建成功后[，,\s]*(` + draftHostLabel + `(?:\s*、\s*` + draftHostLabel + `)*)\s*(?:部署|发布)`)
	draftHostClause = regexp.MustCompile(`在\s*([^，,。；;\n]{1,110}?)\s*上\s*(?:进行|执行|完成|先|直接|自动|定时|从[^，。]{1,20})?\s*(检出|拉取|轮询|构建|编译|打包|部署|发布|运行|执行|安装|启动|重启|检查|验证)`)
	// Position matters. “在 host 使用仓库 main 分支” and “用 host 检出”
	// both specify a host, but “在 host 上从 repo 检出” must not bind repo.
	draftSourceHost    = regexp.MustCompile(`在\s*([^，,。；;\n]{1,100}?)(?:\s*上\s*|\s+)(?:每隔?\s*[0-9一二三四五六七八九十半]*\s*(?:分钟|小时|天)\s*(?:按\s*[A-Za-z_+-]+(?:/[A-Za-z0-9_+-]+)*\s*)?)?(?:检出|轮询|使用[^，,。；;\n]{1,96}分支)`)
	draftCheckoutHost  = regexp.MustCompile(`(?:^|[，,。；;\n】\]]|请)\s*(?:使用|用)\s+([^，,。；;\n]{1,100}?)\s+检出`)
	draftEntryHost     = regexp.MustCompile(`(?:^|[，,。；;\n】\]])\s*(?:在\s*)?([^，,。；;\n【】\[\]]{1,100}?)\s+上\s*开始节点`)
	draftBuildHost     = regexp.MustCompile(`在\s*((?:构建机|主机|服务器)\s*[^，,。；;\n]{1,100}?)\s*(?:进行|执行|完成)?(?:构建|编译|打包|检出|轮询)`)
	draftBuildAt       = regexp.MustCompile(`在\s*(` + draftHostLabel + `)[ \t]+(?:构建|编译|打包)(?:[ \t]+((?i:Dockerfile))|$|[，,。；;\s]|并|后)`)
	draftDestination   = regexp.MustCompile(`(?:部署|分发|发布)到\s*([^，,。；;\n]{1,200})(?:[，,。；;\n]|$)`)
	draftLocalPath     = regexp.MustCompile(`^(?:/|[.~]/|\$\{?HOME\}?(?:/|$)|(?:用户(?:的)?(?:家|主)?|家|主|工作|站点)目录(?:$|下|中|内|的|/|\s))`)
	draftPathHost      = regexp.MustCompile(`(?:^|[，,。；;：:\n】]|请|并)\s*在\s*([^，,。；;\n]{1,100}?)(?:\s+|\s*上\s*)(?:[0-9一二两三四五六七八九十]+台(?:机器|服务器|主机))?(?:分别)?(?:[把将][^，,。；;\n]{1,90}?(?:目录|文件|产物)\s*)?$`)
	draftHostSeparator = regexp.MustCompile(`\s*、\s*|\s+(?:和|及|与|and)\s+`)
	draftExclusion     = `(?:不|别|禁止|排除|避免|而非|不允许|不能|不要|不得|不再|无需|不用|不需要)\s*`
	draftStageOptOut   = regexp.MustCompile(draftExclusion + `在\s*(?:构建|编译|打包|部署|发布)(?:之)?[前后]\s*(?:使用|用|通过|添加|设置|执行|增加|做|进行)?(?:独立(?:的)?(?:节点|步骤)?)?(?:前置|后置)?(?:检查|校验|验证|探活|健康检查)`)
	draftForbiddenHost = regexp.MustCompile(draftExclusion + `((?:在|使用\s+|用\s+|部署到|分发到|发布到)[^，,。；;\n]{1,200})`)
	draftAmbiguousHost = regexp.MustCompile(draftExclusion + `(?:在|部署到|分发到|发布到)|示例|例如|比如|假设|除外|以外|或(?:者)?在|分别生成|多条执行|多个入口|[两三四五]条执行`)
	draftRuntimeHost   = regexp.MustCompile(`(?:运行|执行|启动)时.{0,8}(?:选|指定|决定).{0,4}(?:主机|服务器|机器|目标)|(?:主机|服务器|目标).{0,6}(?:运行|执行)时.{0,4}(?:选|指定|决定)|不(?:要|必)?固定(?:主机|服务器|目标)`)
)

type draftHostSet struct {
	names []string // temporary only, never included in tool results
	ids   []string
}

type draftHostRequest struct {
	build, deploy draftHostSet
	runtime       bool
}

func (s *draftHostSet) add(value string) {
	for _, part := range draftHostSeparator.Split(value, -1) {
		name := strings.Trim(strings.TrimSpace(part), "\"'\x60“”「」〈〉《》")
		if name == "" || strings.HasSuffix(name, "环境") || strings.ContainsAny(name, "/=：:") || slices.Contains(s.names, name) {
			continue
		}
		s.names = append(s.names, name)
	}
}

// Keep the last character of 分别 from matching the prohibition 别.
var draftDistribution = strings.NewReplacer("分别在", "在", "分别部署到", "部署到", "分别发布到", "发布到", "分别分发到", "分发到")

// A rejected pre/post check does not exclude the host of another clause.
func ambiguousDraftTarget(text string) bool {
	return draftAmbiguousHost.MatchString(draftStageOptOut.ReplaceAllString(text, ""))
}

func requestedDraftHosts(text string) draftHostRequest {
	text = draftDistribution.Replace(text)
	if draftRuntimeHost.MatchString(text) {
		return draftHostRequest{runtime: true}
	}
	// A prohibition on rebuilding downstream is not a negative target.
	text = strings.NewReplacer("不能在目标机重新构建", "", "禁止在目标机重新构建", "", "不要在目标机重新构建", "").Replace(text)
	if ambiguousDraftTarget(draftExampleOptOut.ReplaceAllString(text, "")) {
		return draftHostRequest{}
	}
	var targets draftHostRequest
	for _, match := range draftHostPair.FindAllStringSubmatch(text, -1) {
		targets.build.add(match[1])
		targets.deploy.add(match[2])
	}
	for _, match := range draftHostClause.FindAllStringSubmatch(text, -1) {
		if match[2] == "部署" || match[2] == "发布" {
			targets.deploy.add(match[1])
		} else {
			targets.build.add(match[1])
		}
	}
	for _, syntax := range []*regexp.Regexp{draftSourceHost, draftCheckoutHost, draftEntryHost, draftBuildAt} {
		for _, match := range syntax.FindAllStringSubmatch(text, -1) {
			if draftHostClause.MatchString(match[0]) {
				continue
			}
			name := strings.TrimSpace(match[1])
			// Without “上” or a host qualifier, a bare word such as
			// “在 backend 构建 Dockerfile” is also a common work directory.
			if syntax == draftBuildAt && (match[2] != "" || !strings.ContainsAny(name, "-0123456789")) {
				continue
			}
			if strings.Contains(name, "仓库") || strings.Contains(name, "分支") || strings.Contains(name, "目录") || strings.HasSuffix(name, "项目中") {
				continue
			}
			switch strings.ToLower(name) {
			case "git", "gitlab", "github", "gitea", "scm", "ssh", "jenkins":
				continue
			}
			targets.build.add(name)
		}
	}
	if len(targets.build.names) == 0 {
		for _, match := range draftBuildHost.FindAllStringSubmatch(text, -1) {
			targets.build.add(match[1])
		}
	}
	for _, m := range draftDestination.FindAllStringSubmatchIndex(text, -1) {
		dest := strings.TrimSpace(text[m[2]:m[3]])
		// In "在 host 部署到 path" the destination is local to host.
		if draftLocalPath.MatchString(dest) {
			if host := draftPathHost.FindStringSubmatch(text[:m[0]]); host != nil {
				targets.deploy.add(host[1])
			}
			continue
		}
		targets.deploy.add(dest)
	}
	return targets
}

func draftHostNames(name string) []string {
	names := []string{name}
	for _, label := range []string{"服务器", "构建机", "主机"} {
		if rest, ok := strings.CutPrefix(name, label); ok {
			rest = strings.Trim(strings.TrimSpace(rest), "\"'\x60“”「」〈〉《》")
			if rest != "" {
				names = append(names, rest)
			}
		}
	}
	return names
}

// Check name equality in the same snapshot and with the same tool scopes
// as list_servers. Do not select the first result of a truncated list or
// replace a missing host by a partial match. One unresolved member makes
// the entire set unresolved. The ordinary draft grant also pins credentials.
func (turn *chatTurn) resolveDraftHosts(q *request, args object, scopes map[string]proposalScope) (draftHostRequest, error) {
	var targets draftHostRequest
	for _, text := range turn.draftInstructions() {
		current := requestedDraftHosts(text)
		if current.runtime {
			targets = current
			continue
		}
		if len(current.build.names) > 0 {
			targets.build, targets.runtime = current.build, false
		}
		if len(current.deploy.names) > 0 {
			targets.deploy, targets.runtime = current.deploy, false
		}
	}
	project := field(args, "projectId")
	count := len(targets.build.names) + len(targets.deploy.names)
	if count == 0 || count > 100 || turn.project != "" && turn.project != project || field(turn.page, "kind") != "" {
		return targets, nil
	}
	allowed := func(ids []string) bool {
		for _, action := range []string{"list_servers", draftGraphTool, "get_project"} {
			if checkToolScope(scopes, action, project, ids, nil) != nil {
				return false
			}
		}
		return true
	}
	if !allowed(nil) {
		return targets, nil
	}
	var names []string
	for _, set := range []*draftHostSet{&targets.build, &targets.deploy} {
		for _, name := range set.names {
			names = append(names, draftHostNames(name)...)
		}
	}
	rows, err := q.rows(`select s.id,s.name,case when c.id is not null and c.nonce<>'' and s.host_key_fingerprint<>'' then 1 else 0 end as ready
		from servers s left join credentials c on c.id=s.credential_id and c.status='ACTIVE' and c.type in ('SSH_PASSWORD','SSH_KEY')
		where s.is_active=1 and s.name in (`+q.listParam()+")", encode(names))
	if err != nil {
		return targets, err
	}
	visible := map[string][]object{}
	for _, row := range rows {
		if allowed([]string{field(row, "id")}) {
			name := field(row, "name")
			visible[name] = append(visible[name], row)
		}
	}
	for _, set := range []*draftHostSet{&targets.build, &targets.deploy} {
		for _, name := range set.names {
			var found []object
			for _, candidate := range draftHostNames(name) {
				found = append(found, visible[candidate]...)
			}
			if len(found) != 1 || found[0]["ready"] != int64(1) || slices.Contains(set.ids, field(found[0], "id")) {
				set.ids = nil
				break
			}
			set.ids = append(set.ids, field(found[0], "id"))
		}
	}
	return targets, nil
}

// Resolve exclusions against the targets already authorized by the grant.
// An excluded build host can still be a valid downstream deployment host.
func (g graphGrant) checkExcludedHosts(text string, args object, primary []string) error {
	if len(g.serverNames) == 0 {
		return nil
	}
	conflict := func(names, ids []string) bool {
		for _, name := range names {
			forms := draftHostNames(name)
			for _, id := range ids {
				if slices.Contains(forms, g.serverNames[id]) {
					return true
				}
			}
		}
		return false
	}
	for _, match := range draftForbiddenHost.FindAllStringSubmatch(draftDistribution.Replace(text), -1) {
		excluded := requestedDraftHosts(match[1])
		if conflict(excluded.build.names, primary) {
			return draftInputHint("主入口包含明确排除的服务器，请重新核对目标。")
		}
		if len(excluded.deploy.names) == 0 {
			continue
		}
		if args["deployCommand"] != nil && conflict(excluded.deploy.names, primary) {
			return draftInputHint("部署步骤包含明确排除的服务器，请重新核对目标。")
		}
		for _, child := range items(args["downstream"]) {
			ids, err := agentGraphIDs(obj(child), "serverIds")
			if err != nil {
				return err
			}
			if conflict(excluded.deploy.names, ids) {
				return draftInputHint("下游包含明确排除的服务器，请重新核对目标。")
			}
		}
	}
	return nil
}

func (targets draftHostRequest) fillSingle(args object, servers []string) ([]string, error) {
	if targets.runtime && (len(servers) > 0 || slices.ContainsFunc(items(args["downstream"]), func(raw any) bool { return len(items(at(raw, "serverIds"))) > 0 })) {
		return nil, draftInputHint("用户要求运行时选择服务器，请移除固定的 serverIds。")
	}
	if len(servers) > 0 && len(items(args["downstream"])) == 0 && len(targets.build.names)+len(targets.deploy.names) == 1 && len(targets.build.ids)+len(targets.deploy.ids) == 0 {
		return nil, draftInputHint("无法唯一核实指定的服务器，请将 serverIds 留空并提示确认，不要改用其他目标。")
	}
	if len(servers) > 0 || len(items(args["downstream"])) > 0 || len(targets.build.names)+len(targets.deploy.names) != 1 {
		return servers, nil
	}
	if len(targets.build.ids) == 1 {
		return targets.build.ids, nil
	}
	if len(targets.deploy.ids) == 1 && args["deployCommand"] != nil && args["buildCommand"] == nil && args["dockerfilePath"] == nil && len(items(args["parallel"])) == 0 {
		return targets.deploy.ids, nil
	}
	return servers, nil
}
