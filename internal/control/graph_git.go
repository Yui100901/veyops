package control

import (
	"context"
	"errors"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Yui100901/veyops/internal/gitssh"
	"github.com/Yui100901/veyops/internal/targetgit"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/Yui100901/veyops/internal/transport"
)

// The pins are local to one request. Neither HTTP clients nor trigger bodies
// can supply them. The server, repository and credential revisions are read
// again in the admission transaction after all SSH sessions have closed.
type graphGitPins map[string]graphGitPin
type graphGitPin struct {
	files   map[int]taskworker.GraphEnvironmentFile
	binding string
	sources []any
	err     error
}

type needGraphGit struct {
	flow object
	ids  []string
}

func (*needGraphGit) Error() string { return "需要解析目标仓库" }

// Replays exit in the first transaction without touching external resources.
// Each read-only probe runs at most once, outside the transaction. Recheck
// every guard (including idempotency) before committing the resulting plan.
func (q *request) graphGitTransaction(in *graphStart, write bool, fn action) (any, error) {
	attempt := func() (any, error) {
		if write {
			return q.write(operator, false, fn)
		}
		return readSnapshot(operator, fn)(q)
	}
	result, err := attempt()
	var artifacts *needGraphArtifacts
	if errors.As(err, &artifacts) {
		if err = q.probeGraphArtifacts(*in, artifacts); err != nil {
			return nil, err
		}
		in.artifactPins = artifacts
		result, err = attempt()
	}
	var need *needGraphGit
	if errors.As(err, &need) {
		in.gitPins, err = q.resolveGraphGit(*in, need.flow, need.ids)
		if err != nil {
			return nil, err
		}
		result, err = attempt()
	}
	var facts needGraphFacts
	if !errors.As(err, &facts) {
		return result, err
	}
	in.factPins, err = q.resolveGraphFacts(*in, facts)
	if err != nil {
		return nil, err
	}
	return attempt()
}

func graphGitIssue(flow object, message string) error {
	start := findObject(items(flow["nodes"]), "type", "START")
	return &problem{status: 400, message: message, planIssue: object{"code": "REPOSITORY", "fieldId": "sources", "flowId": flow["id"], "nodeId": start["id"], "nodeName": start["name"], "message": message}}
}

func (q *request) graphGitBindings(project string, flow, history object, files *graphFilePlan) ([]object, error) {
	nodes := items(flow["nodes"])
	start := findObject(nodes, "type", "START")
	sources := items(at(start, "start", "sources"))
	checkout := findObject(nodes, "type", "CHECKOUT")
	if history == nil && (len(sources) == 0) != (checkout == nil) || len(sources) > 100 {
		return nil, graphGitIssue(flow, "请核对开始节点的项目仓库与代码拉取动作")
	}
	var result []object
	dirs, ids := map[string]bool{}, map[string]bool{}
	for _, value := range sources {
		src := obj(value)
		id, repo := field(src, "id"), field(src, "repositoryId")
		if id == "" || ids[id] || repo == "" || !known(src, "id", "repositoryId", "ref") {
			return nil, graphGitIssue(flow, "源码标识、仓库或配置无效")
		}
		ids[id] = true
		mode, selected := "BRANCH", ""
		if src["ref"] != nil {
			ref := obj(src["ref"])
			mode, selected = field(ref, "kind"), field(ref, "value")
			if mode == "COMMIT" {
				selected = strings.ToLower(selected)
			}
			if !known(ref, "kind", "value") || !(mode == "COMMIT" && objectID.MatchString(selected) || (mode == "TAG" || mode == "BRANCH") && validRef(selected)) {
				return nil, graphGitIssue(flow, "请选择有效的分支、标签或完整提交 SHA")
			}
		}
		row, err := q.repoState(project, repo)
		if err != nil {
			return nil, err
		}
		directory := graphCheckoutDirectory(field(row, "clone_url"))
		key := strings.ToLower(directory)
		if key == "" || strings.HasPrefix(key, ".veyops") || dirs[key] {
			return nil, graphGitIssue(flow, "源码目录无效或重名")
		}
		dirs[key] = true
		access := object{"clone_url": row["clone_url"], "credential_id": row["credential_id"]}
		var servers []string
		if gitssh.Valid(field(row, "clone_url")) {
			remote, e := q.repositoryRemote(row)
			if e != nil {
				return nil, graphGitIssue(flow, "Git SSH 仓库需要绑定独立且有效的只读部署密钥")
			}
			servers = remote.SSH.Servers()
			access["credentialNonce"] = row["current_nonce"]
		} else if row["credential_id"] != nil {
			if row["credential_status"] != "ACTIVE" || !slices.Contains([]string{"GIT_PASSWORD", "GIT_TOKEN", "USERNAME_PASSWORD"}, field(row, "credential_type")) || field(row, "current_nonce") == "" {
				return nil, graphGitIssue(flow, "仓库访问凭据已停用或类型不匹配")
			}
			access["credentialNonce"] = row["current_nonce"]
		}
		binding := object{"id": id, "directory": directory, "mode": mode, "selected": selected, "source": object{
			"repositoryId": repo, "repositoryName": row["name"], "access": access, "fullClone": at(checkout, "checkout", "fullClone") == true,
		}}
		if servers != nil {
			binding["gitServers"] = servers
		}
		result = append(result, binding)
	}
	return files.historyBindings(result, history)
}

func graphGitBinding(in graphStart, target object, bindings []object) string {
	return selectionHash([]any{in.project, in.version, in.flowID, in.gitEvent, target, bindings})
}

func (src *controlRunSource) gitSources(in graphStart, target object) ([]any, error) {
	if len(src.git) == 0 {
		if in.gitEvent != nil {
			return nil, reject(409, "事件没有匹配的仓库")
		}
		return []any{}, nil
	}
	for _, b := range src.git {
		if allowed, ok := b["gitServers"].([]string); ok && !slices.Contains(allowed, field(target, "id")) {
			return nil, reject(403, "Git SSH 部署密钥未授权给该执行机")
		}
	}
	// Rule validation inspects only the shape of a flow. No placeholder
	// commit is ever recorded or accepted by the run or the worker.
	if in.gitValidation {
		out := make([]any, len(src.git))
		for i, b := range src.git {
			out[i] = selectFields(b, "id", "directory", "source")
		}
		return out, nil
	}
	server := field(target, "id")
	if in.gitPins == nil {
		return nil, &needGraphGit{flow: src.flow, ids: []string{server}}
	}
	pin := in.gitPins[server]
	if pin.err != nil {
		return nil, pin.err
	}
	if pin.binding != graphGitBinding(in, target, src.git) || len(pin.sources) != len(src.git) {
		return nil, reject(409, "仓库、凭据或执行目标已变化，请重新预览")
	}
	return pin.sources, nil
}

func (q *request) resolveGraphGit(in graphStart, flow object, ids []string) (graphGitPins, error) {
	if q.tx != nil {
		return nil, errors.New("目标仓库探查必须在事务之外发起")
	}
	start := findObject(items(flow["nodes"]), "type", "START")
	files, err := requestedGraphFiles(in, obj(start["start"]))
	if err != nil {
		return nil, err
	}
	var history object
	if files != nil && at(in.inputs, "parameters", "workspaceArtifactId") != nil {
		_, err = readSnapshot(operator, func(w *request) (any, error) {
			var e error
			history, e = w.graphWorkspacePlan(in, flow)
			return nil, e
		})(q)
		if err != nil {
			return nil, err
		}
	}
	bindings, err := q.graphGitBindings(in.project, flow, history, files)
	if err != nil {
		return nil, err
	}
	pins := graphGitPins{}
	if len(bindings) == 0 {
		return pins, nil
	}
	if len(ids) == 0 || len(ids) > 100 {
		return nil, reject(400, "执行服务器清单无效")
	}
	jobs := make(chan string, len(ids))
	for _, id := range ids {
		jobs <- id
	}
	close(jobs)
	var group sync.WaitGroup
	var mu sync.Mutex
	for range min(4, len(ids)) {
		group.Go(func() {
			for id := range jobs {
				ctx, cancel := context.WithTimeout(q.Context(), 30*time.Second)
				child := *q
				child.Request = q.Request.WithContext(ctx)
				pin := child.resolveGraphGitTarget(in, flow, id, bindings, files)
				cancel()
				mu.Lock()
				pins[id] = pin
				mu.Unlock()
			}
		})
	}
	group.Wait()
	return pins, q.Context().Err()
}

func (q *request) resolveGraphGitTarget(in graphStart, flow object, id string, bindings []object, files *graphFilePlan) graphGitPin {
	targets, err := q.graphTargets([]string{id})
	if err != nil {
		return graphGitPin{err: err}
	}
	t := targets[0]
	if in.triggerType != "" {
		if err := q.checkTriggerProbe(in, id, t.Nonce); err != nil {
			return graphGitPin{err: err}
		}
	}
	target, err := parseObject(encode(t))
	if err != nil {
		return graphGitPin{err: err}
	}
	if in.gitRule != nil {
		approved := in
		approved.gitEvent = nil
		if in.gitRule.probeBindings[id] != graphGitBinding(approved, target, bindings) {
			return graphGitPin{err: reject(409, "自动执行目标或仓库绑定已变化")}
		}
	}
	pin := graphGitPin{binding: graphGitBinding(in, target, bindings)}
	if in.probeGuard != nil {
		if err := in.probeGuard(q, pin.binding); err != nil {
			return graphGitPin{err: err}
		}
	}
	release, err := q.api.Connections.Acquire(q.Context(), net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if err != nil {
		return graphGitPin{err: err}
	}
	defer release()
	event := in.gitEvent
	matched := false
	err = q.withDockerSSH(q.Context(), t, func(client *transport.SSHClient) error {
		for _, b := range bindings {
			// A blocked SSH handshake must not let a changed machine receive
			// a repository credential or authorize an old repository URL.
			if in.triggerType == "" {
				if err := q.authorize(operator, false); err != nil {
					return err
				}
			} else if err := q.checkTriggerProbe(in, id, t.Nonce); err != nil {
				return err
			}
			current, err := q.graphTargets([]string{id})
			if err != nil || current[0] != t {
				return reject(409, "目标服务器连接已变化")
			}
			src := maps.Clone(obj(b["source"]))
			access := obj(src["access"])
			row, err := q.repoState(in.project, field(src, "repositoryId"))
			if err != nil || row["clone_url"] != access["clone_url"] || row["credential_id"] != access["credential_id"] || row["current_nonce"] != access["credentialNonce"] || row["credential_id"] != nil && q.api.Vault == nil {
				return reject(409, "仓库连接或凭据已变化")
			}
			if in.probeGuard != nil {
				if err := in.probeGuard(q, pin.binding); err != nil {
					return err
				}
			}
			remote, err := q.repositoryRemote(row)
			if err != nil {
				return err
			}
			mode, selected := field(b, "mode"), field(b, "selected")
			if event != nil && b["id"] == event["sourceId"] && in.gitRule != nil && at(in.gitRule.cfg, "pushFilter", "branches") != nil {
				if mode != "BRANCH" || in.gitRule.kind != "WEBHOOK" || in.gitRule.cfg["webhookProtocol"] != "GITEA" || !acceptsPushBranch(in.gitRule.cfg, field(event, "ref")) || src["repositoryId"] != event["repositoryId"] {
					return reject(409, "分支不匹配已确认的源码规则")
				}
				selected = strings.TrimPrefix(field(event, "ref"), "refs/heads/")
			}
			if event != nil && b["id"] == event["sourceId"] && strings.HasPrefix(field(event, "ref"), tagRefRoot) {
				if mode != "BRANCH" || in.gitRule == nil || in.gitRule.kind != "WEBHOOK" || !acceptsTag(field(in.gitRule.cfg, "tagPattern"), field(event, "ref")) || src["repositoryId"] != event["repositoryId"] {
					return reject(409, "标签不匹配已确认的源码规则")
				}
				mode, selected = "TAG", strings.TrimPrefix(field(event, "ref"), tagRefRoot)
			}
			if remote.SSH != nil && !remote.SSH.Allows(id) {
				return reject(403, "Git SSH 部署密钥未授权给该执行机")
			}
			v, err := targetgit.ResolveWithIdentity(client, remote.URL, remote.User, remote.Password, mode, selected, remote.SSH)
			if err != nil && remote.SSH != nil && in.triggerType == "" {
				return graphGitIssue(flow, "执行机 Git SSH 预检失败，请核对 Git、OpenSSH、代理转发、主机公钥和仓库权限")
			}
			if err != nil || remote.Password != "" && strings.Contains(v.Branch+v.Tag, remote.Password) {
				return refsUnavailable
			}
			src["commitSha"], src["ref"] = v.CommitSHA, v.CommitSHA
			switch mode {
			case "BRANCH":
				if !validRef(v.Branch) || selected != "" && selected != v.Branch || v.Tag != "" {
					return refsUnavailable
				}
				src["ref"], src["branch"] = "refs/heads/"+v.Branch, v.Branch
			case "TAG":
				if selected != v.Tag || v.Branch != "" {
					return refsUnavailable
				}
				src["ref"], src["tag"] = "refs/tags/"+v.Tag, v.Tag
			}
			if event != nil && b["id"] == event["sourceId"] {
				if head := field(event, "verifiedHead"); head != "" {
					// Only a server-created verifiedHead can take this path. The
					// checkout host must independently observe the verified head.
					if mode != "BRANCH" || head != v.CommitSHA || !objectID.MatchString(field(event, "commitSha")) {
						return reject(409, "验证后远端引用已变化，请重新投递")
					}
					v.CommitSHA = field(event, "commitSha")
					src["commitSha"] = v.CommitSHA
				}
				if (mode != "BRANCH" && mode != "TAG") || src["repositoryId"] != event["repositoryId"] || event["ref"] != src["ref"] || event["commitSha"] != v.CommitSHA {
					return reject(409, "目标服务器读取的仓库引用与事件提交不一致")
				}
				src["eventPinned"], matched = true, true
			}
			checkout := object{"id": b["id"], "directory": b["directory"], "source": src}
			if files != nil {
				guard := func() error {
					if e := q.authorize(operator, false); e != nil {
						return e
					}
					fresh, e := q.graphTargets([]string{id})
					if e != nil || fresh[0] != t {
						return reject(409, "目标服务器连接已变化")
					}
					current, e := q.repoState(in.project, field(src, "repositoryId"))
					if e != nil || current["clone_url"] != row["clone_url"] || current["credential_id"] != row["credential_id"] || current["current_nonce"] != row["current_nonce"] || current["credential_status"] != row["credential_status"] {
						return reject(409, "仓库连接或凭据已变化")
					}
					if in.probeGuard != nil {
						return in.probeGuard(q, pin.binding)
					}
					return nil
				}
				if e := pin.inspectFiles(client, files.requests, checkout, remote, guard); e != nil {
					return e
				}
			}
			pin.sources = append(pin.sources, checkout)
		}
		return nil
	})
	if err != nil {
		var p *problem
		if !errors.As(err, &p) {
			if in.gitRule != nil && in.gitRule.cfg["webhookProtocol"] == "GITEA" {
				err = hookProblem("TARGET_UNAVAILABLE")
			} else {
				err = graphGitIssue(flow, "目标服务器无法解析已配置的仓库或提交")
			}
		}
		pin.err = err
	} else if event != nil && !matched {
		pin.err = reject(409, "未找到事件对应的源码项")
	}
	return pin
}

func graphGitPreview(plan, flow object) ([]object, []object) {
	sources, checkouts := []object{}, []object{}
	checkout := findObject(items(flow["nodes"]), "type", "CHECKOUT")
	for _, raw := range items(plan["sources"]) {
		v := selectFields(obj(at(raw, "source")), "repositoryId", "repositoryName", "commitSha", "ref", "branch", "tag")
		v["id"], v["path"] = at(raw, "id"), at(raw, "directory")
		sources = append(sources, v)
		c := maps.Clone(v)
		c["nodeId"], c["flowId"], c["versionSource"], c["directory"] = checkout["id"], flow["id"], "START", v["path"]
		if full := at(checkout, "checkout", "fullClone"); full != nil {
			c["fullClone"] = full
		}
		checkouts = append(checkouts, c)
	}
	return sources, checkouts
}
