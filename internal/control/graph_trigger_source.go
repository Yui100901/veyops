package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/gitssh"
	"github.com/Yui100901/veyops/internal/taskworker"
)

// A webhook can supply an event, never a clone URL, credential, branch to
// fetch or target to execute on. Resolve those from the selected publication.
type triggerCheckout struct {
	repository, source, ref, node, clone, hookURL, binding string
}
type triggerObservation struct {
	hash, event       string
	sequence, checked int64
}
type triggerPreparation struct {
	historical, each                     bool
	facts                                graphFactPins
	pins                                 graphGitPins
	scope                                triggerCheckout
	prior                                triggerObservation
	status, reason, head, hash, hookCode string
}
type providerDelivery struct {
	clone, name, before  string
	unsupported, deleted bool
}

func (q *request) hookDelivery(protocol string) (string, object, providerDelivery, error) {
	var provider providerDelivery
	if protocol == "SIGNED" {
		key, meta, err := q.eventInput(false)
		return key, meta, provider, err
	}
	// Ignore native provider extensions (commits, authors, files, ...).
	// Only the fields below are permitted to reach the event ledger.
	var body object
	if json.Unmarshal(q.raw, &body) != nil || body == nil {
		return "", nil, provider, reject(400, "Webhook 事件数据无效")
	}
	key, sha, ref := field(body, "eventId"), field(body, "commitSha"), field(body, "ref")
	if protocol == "GITEA" {
		key, sha = q.Header.Get("X-Gitea-Delivery"), field(body, "after")
		repo := obj(body["repository"])
		provider.clone = field(repo, "clone_url")
		if provider.clone == "" {
			provider.clone = field(repo, "html_url")
		}
		provider.name = field(repo, "full_name")
		provider.before = field(body, "before")
		event := q.Header.Get("X-Gitea-Event")
		provider.unsupported = event != "push"
		provider.deleted = event == "push" && deliveryCommit.MatchString(sha) && strings.Trim(sha, "0") == ""
		if event == "create" && field(body, "ref_type") == "tag" && validRef(ref) {
			ref, sha = tagRefRoot+ref, field(body, "sha")
			provider.unsupported = false
		}
	}
	if !deliveryKey.MatchString(key) {
		return "", nil, provider, reject(400, "Webhook 投递标识缺失或无效")
	}
	meta := object{}
	if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok && validRef(name) {
		meta["ref"] = ref
	}
	if name, ok := strings.CutPrefix(ref, tagRefRoot); ok && validRef(name) && validRef(ref) {
		meta["ref"] = ref
	}
	if deliveryCommit.MatchString(sha) && strings.Trim(sha, "0") != "" {
		meta["commitSha"] = strings.ToLower(sha)
	}
	if protocol == "BEARER" && (meta["ref"] == nil || meta["commitSha"] == nil) {
		return "", nil, provider, reject(400, "Webhook 需要有效的分支或标签 ref 和完整的 commitSha")
	}
	return key, meta, provider, nil
}

func (p providerDelivery) matches(clone string) bool {
	a, e1 := repoURL(clone)
	b, e2 := repoURL(p.clone)
	if e1 != nil || e2 != nil || p.name == "" {
		return false
	}
	registered, _ := url.Parse(a)
	pushed, _ := url.Parse(b)
	path := func(u *url.URL) string { return strings.TrimSuffix(strings.TrimRight(u.Path, "/"), ".git") }
	parts := strings.Split(strings.TrimPrefix(path(registered), "/"), "/")
	return registered.Scheme == pushed.Scheme && registered.Host == pushed.Host && path(registered) == path(pushed) &&
		len(parts) >= 2 && strings.Join(parts[len(parts)-2:], "/") == p.name
}

func sourceRule(r *graphRule, flow object) bool {
	start := findObject(items(flow["nodes"]), "type", "START")
	return r.cfg["cronMode"] == "POLL" || r.kind == "WEBHOOK" && (r.cfg["tagPattern"] != nil || field(r.cfg, "sourceId") != "" || r.cfg["webhookProtocol"] == "GITEA" || r.cfg["webhookProtocol"] == "BEARER" || len(items(at(start, "start", "sources"))) > 0)
}

func (q *request) triggerCheckout(r *graphRule, flow object) (triggerCheckout, error) {
	var s triggerCheckout
	if r.cfg["pushFilter"] != nil {
		if err := validatePushFilter(r.cfg); err != nil {
			return s, err
		}
	}
	nodes := items(flow["nodes"])
	node := findObject(nodes, "type", "CHECKOUT")
	if node == nil {
		node = findObject(nodes, "operation", "CHECKOUT")
	}
	sources := items(at(findObject(nodes, "type", "START"), "start", "sources"))
	if node == nil || len(sources) == 0 || len(sources) > 1 && field(r.cfg, "sourceId") == "" {
		return s, reject(400, "请选择唯一的开始节点源码项作为触发来源")
	}
	source := obj(sources[0])
	if id := field(r.cfg, "sourceId"); id != "" {
		source = findObject(sources, "id", id)
	}
	s.repository, s.source, s.node = field(source, "repositoryId"), field(source, "id"), field(node, "id")
	if s.repository == "" || s.source == "" || r.cfg["repositoryId"] != nil && r.cfg["repositoryId"] != s.repository {
		return s, reject(400, "选定的开始节点源码项或其项目仓库已不可用")
	}
	repo, err := q.repoState(r.project, s.repository)
	if err != nil {
		return s, err
	}
	branch := field(repo, "default_branch")
	if ref := obj(source["ref"]); ref != nil {
		if ref["kind"] != "BRANCH" {
			return s, reject(400, "开始节点源码项需配置分支")
		}
		branch = field(ref, "value")
	}
	s.ref = "refs/heads/" + branch
	if pattern := field(r.cfg, "tagPattern"); pattern != "" {
		if !validTagPattern(pattern) || r.cfg["ref"] != nil || r.cfg["refPrefix"] != nil {
			return s, reject(400, "Git 标签规则无效")
		}
		s.ref = tagRefRoot + pattern
	} else if !validRef(branch) || r.cfg["ref"] != nil && r.cfg["ref"] != s.ref || !strings.HasPrefix(s.ref, field(r.cfg, "refPrefix")) {
		return s, reject(400, "开始节点源码项需配置匹配的分支，使用默认分支时仓库需先同步")
	}
	s.clone = field(repo, "clone_url")
	s.hookURL = s.clone
	if gitssh.Valid(s.clone) {
		remote, e := q.repositoryRemote(repo)
		if e != nil {
			return s, reject(400, "请为自动观察仓库绑定独立 Git SSH 部署密钥")
		}
		s.hookURL = remote.SSH.Alias()
		if r.cfg["webhookProtocol"] == "GITEA" && s.hookURL == "" {
			return s, reject(400, "请先在部署密钥中明确登记此 Gitea 仓库的 HTTPS 地址")
		}
	} else if _, err = repoURL(s.clone); err != nil {
		return s, reject(400, "自动观察仓库地址无效")
	}
	s.binding = triggerRepositoryBinding(repo)
	return s, nil
}

func triggerRepositoryBinding(repo object) string {
	return selectionHash([]any{repo["id"], repo["clone_url"], repo["credential_id"], repo["current_nonce"], repo["credential_status"], repo["credential_type"]})
}

func (q *request) sourceObservation(r *graphRule, s triggerCheckout) (triggerObservation, error) {
	var x triggerObservation
	err := q.row(`select commit_sha,sequence,coalesce(event_id,''),last_checked_at from execution_graph_source_observations
 where project_id=? and flow_id=? and repository_id=? and ref=?`, r.project, r.flow, s.repository, s.ref).Scan(&x.hash, &x.sequence, &x.event, &x.checked)
	if errors.Is(err, sql.ErrNoRows) {
		return x, nil
	}
	return x, err
}

func (q *request) readTriggerHead(r *graphRule, s triggerCheckout, meta object) (string, error) {
	repo, err := q.repoState(r.project, s.repository)
	if err != nil {
		return "", err
	}
	if triggerRepositoryBinding(repo) != s.binding || repo["credential_id"] != nil && q.api.Vault == nil {
		return "", refsUnavailable
	}
	remote, err := q.repositoryRemote(repo)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(q.Context(), 10*time.Second)
	defer cancel()
	select {
	case q.api.refSlots <- struct{}{}:
		defer func() { <-q.api.refSlots }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	refs, err := repositoryRefs(ctx, remote)
	if err != nil {
		return "", err
	}
	if tag, ok := strings.CutPrefix(s.ref, tagRefRoot); ok {
		commit, raw := refs.commits[tag], refs.tagObjects[tag]
		if raw == "" || strings.Trim(commit, "0") == "" || !acceptsTag(field(r.cfg, "tagPattern"), s.ref) {
			return "", refsUnavailable
		}
		// An annotated tag may be delivered by its object ID. Only accept
		// the exact object advertised by the authorized remote for this tag.
		if meta["commitSha"] == raw {
			meta["commitSha"] = commit
		}
		return commit, nil
	}
	head := ""
	for _, b := range refs.Branches {
		if "refs/heads/"+b.Name == s.ref {
			if head != "" || strings.Trim(b.SHA, "0") == "" {
				return "", refsUnavailable
			}
			head = b.SHA
		}
	}
	if head == "" {
		return "", refsUnavailable
	}
	return head, nil
}

// A delivery signature authenticates the sender, not branch membership.
// Only a reachable commit of the exact approved remote head is eligible.
// Bound both history depth and network cost, and never fall back to HEAD.
func (q *request) verifiedAncestor(r *graphRule, s triggerCheckout, head, sha string) bool {
	if r.kind != "WEBHOOK" || r.cfg["webhookProtocol"] != "SIGNED" && r.cfg["webhookProtocol"] != "GITEA" || !strings.HasPrefix(s.ref, "refs/heads/") || !objectID.MatchString(sha) {
		return false
	}
	repo, err := q.repoState(r.project, s.repository)
	if err != nil || triggerRepositoryBinding(repo) != s.binding {
		return false
	}
	remote, err := q.repositoryRemote(repo)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(q.Context(), 15*time.Second)
	defer cancel()
	select {
	case q.api.refSlots <- struct{}{}:
		defer func() { <-q.api.refSlots }()
	case <-ctx.Done():
		return false
	}

	commits, err := remote.History(ctx, strings.TrimPrefix(s.ref, "refs/heads/"), head, 128)
	if err != nil {
		return false
	}
	for _, commit := range commits {
		if commit.SHA == sha {
			return true
		}
	}
	return false
}
func pushReceipt(r *graphRule, p *triggerPreparation) string {
	return "push-commit:" + selectionHash([]string{r.project, r.flow, p.scope.repository, p.scope.ref, p.head})
}

// Called before the write transaction. Neither waiting on the Git host nor
// resolving a multi-server checkout can hold a project lock or SQLite writer.
func (q *request) prepareTrigger(r *graphRule, meta object, test bool, provider providerDelivery) (*triggerPreparation, error) {
	p := &triggerPreparation{}
	if !r.enabled && !test {
		return p, nil
	}
	if _, err := q.triggerOwner(r); err != nil {
		return nil, err
	}
	version := r.version
	if r.cfg["unpublished"] == true {
		version = 0
	}
	def, err := q.triggerDefinition(r.project, version, false)
	if err != nil {
		return nil, err
	}
	flow, err := triggerFlow(def, r.flow)
	if err != nil {
		return nil, err
	}
	if err = entryPermitted(graphStart{triggerType: r.kind}, flow); err != nil {
		return nil, err
	}
	start := findObject(items(flow["nodes"]), "type", "START")
	probeGit := sourceRule(r, flow) || len(items(at(start, "start", "sources"))) > 0 && at(r.cfg, "parameterMappings", "workspaceArtifactId") == nil
	if !probeGit && !hasGraphFacts(flow) {
		return p, nil
	}
	poll := r.cfg["cronMode"] == "POLL"
	if sourceRule(r, flow) {
		s, err := q.triggerCheckout(r, flow)
		if err != nil {
			return nil, err
		}
		if !s.bindRef(r.cfg, meta) {
			p.status, p.reason = "IGNORED", "事件不匹配指定的 Git 标签"
			if r.cfg["pushFilter"] != nil {
				p.reason = "分支未在允许范围或已被排除"
			}
			return p, nil
		}
		p.scope = s
		if !poll && (provider.unsupported || meta["ref"] != s.ref || field(meta, "commitSha") == "" || strings.Trim(field(meta, "commitSha"), "0") == "" ||
			r.cfg["webhookProtocol"] == "SIGNED" && meta["repositoryId"] != s.repository ||
			r.cfg["webhookProtocol"] == "GITEA" && !provider.matches(s.hookURL)) {
			p.status, p.reason = "IGNORED", "推送事件、仓库、引用或提交与规则不匹配"
			return p, nil
		}
		meta["sourceId"], meta["checkoutNodeId"], meta["repositoryId"], meta["ref"] = s.source, s.node, s.repository, s.ref
	}
	if test || !triggerMatches(r.cfg, meta) {
		return p, nil
	}
	// Recheck automatic credentials and saved approval before any remote I/O.
	in, pin, err := q.triggerProbePlan(r, def, meta)
	if err != nil {
		return nil, err
	}
	if pin != r.cfg["planPin"] {
		return nil, reject(409, "执行目标、凭据或运行配置已变化，请重新确认触发规则")
	}
	if p.scope.repository != "" {
		p.prior, err = q.sourceObservation(r, p.scope)
		if err != nil {
			return nil, err
		}
		head, err := q.readTriggerHead(r, p.scope, meta)
		if err != nil {
			if q.Context().Err() != nil {
				return nil, q.Context().Err()
			}
			if r.cfg["webhookProtocol"] == "GITEA" && (errors.Is(err, refsTemporary) || errors.Is(err, context.DeadlineExceeded)) {
				return nil, hookProblem("SOURCE_UNAVAILABLE")
			}
			return nil, reject(409, "无法读取远端引用，请检查仓库和访问凭据")
		}
		remoteHead := head
		p.each = at(start, "start", "scheduling", "pushes") == "EACH"
		if !poll && meta["commitSha"] != head {
			if !p.each {
				p.status, p.reason = "IGNORED", "仅构建当前最新版本，推送提交与当前远端引用不一致"
				return p, nil
			}
			if !q.verifiedAncestor(r, p.scope, head, field(meta, "commitSha")) {
				p.status, p.reason = "REJECTED", "无法验证本次推送属于授权分支最近 128 个提交，请核对引用和提交归属"
				return p, nil
			}
			meta["historicalPush"], meta["verifiedHead"] = true, head
			p.historical = true
			head = field(meta, "commitSha")
		}
		meta["commitSha"] = head
		if filtersPaths(r.cfg) {
			ok, err := q.checkPushPaths(r, p.scope, meta, remoteHead)
			if err != nil {
				return nil, err
			}
			if !ok {
				// Never suppress another rule on this flow and branch.
				p.status, p.reason = "IGNORED", "已核对变更范围，没有符合条件的路径"
				return p, nil
			}
		}
		p.head = head
		if !p.historical && (p.prior.hash == head && (poll || p.prior.event != "") || poll && p.prior.hash == "" && r.cfg["buildOnFirstObservation"] != true) {
			return p, nil
		}
		in.gitEvent = selectFields(meta, "sourceId", "repositoryId", "ref", "commitSha", "verifiedHead")
	}
	ids, err := batchServerIDs(in, flow)
	if err != nil {
		return nil, err
	}
	in.gitValidation = false
	in.gitRule = r
	if probeGit {
		p.pins, err = q.resolveGraphGit(in, flow, ids)
		if err != nil {
			return nil, err
		}
	}
	if len(in.factRequests) > 0 {
		p.facts, err = q.resolveGraphFacts(in, in.factRequests)
		if err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (q *request) prepareDelivery(r *graphRule, meta object, test bool, provider providerDelivery) (*triggerPreparation, error) {
	p, err := q.prepareTrigger(r, meta, test, provider)
	if err != nil {
		var issue *problem
		if !errors.As(err, &issue) {
			return nil, err
		}
		return &triggerPreparation{status: "REJECTED", reason: issue.message, hookCode: hookRejectionCode(issue)}, nil
	}
	return p, nil
}

// The project lock serializes Go writers. Compare both sequence and SHA to
// detect late A -> B -> A reads. Two observers of the same head can share
// the first event, but an old result may never move the cursor backwards.
func (q *request) confirmObservation(r *graphRule, meta object) (duplicate string, skip bool, err error) {
	p := r.prepared
	if p == nil || p.head == "" {
		return "", false, nil
	}
	def, err := q.triggerDefinition(r.project, r.version, false)
	if err != nil {
		return "", false, err
	}
	flow, err := triggerFlow(def, r.flow)
	if err != nil {
		return "", false, err
	}
	scope, err := q.triggerCheckout(r, flow)
	if err != nil {
		return "", false, err
	}
	if !scope.bindRef(r.cfg, meta) || scope != p.scope {
		return "", false, reject(409, "Git 引用或凭据已变化，请重新投递")
	}
	if p.historical {
		var raw string
		err = q.row("select value_json from system_settings where key=?", pushReceipt(r, p)).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}
		if json.Unmarshal([]byte(raw), &duplicate) != nil {
			return "", false, reject(409, "推送记录无效")
		}
		return duplicate, false, nil
	}
	seen, err := q.sourceObservation(r, scope)
	if err != nil {
		return "", false, err
	}
	if seen != p.prior && seen.hash != p.head && (seen.hash != p.prior.hash || seen.sequence != p.prior.sequence || seen.event != p.prior.event) {
		return "", false, reject(409, "另一个来源已更新该分支，请重新读取仓库")
	}
	poll := r.cfg["cronMode"] == "POLL"
	if seen.hash == p.head {
		duplicate = seen.event
		skip = poll
		if poll && duplicate != "" {
			// At most one cross-provider link since this trigger's previous poll.
			var link bool
			err = q.row(`select exists(select 1 from execution_graph_trigger_events e
    join execution_graph_triggers t on t.id=? where e.id=? and e.trigger_id<>t.id and e.created_at>coalesce(t.source_checked_at,0)
    and not exists(select 1 from execution_graph_trigger_events d where d.trigger_id=t.id and d.duplicate_of=e.id))`, r.id, duplicate).Scan(&link)
			if err != nil {
				return "", false, err
			}
			skip = !link
		}
	} else if seen.hash != "" {
		meta["previousCommitSha"] = seen.hash
	} else if poll && r.cfg["buildOnFirstObservation"] != true {
		skip = true
	}
	p.prior = seen
	return duplicate, skip, nil
}

func (q *request) saveObservation(r *graphRule, event string, stamp int64) error {
	p := r.prepared
	if p == nil || p.head == "" {
		return nil
	}
	if event != "" && r.kind == "WEBHOOK" && p.each {
		if _, err := q.exec("insert into system_settings(key,value_json,updated_at) values(?,?,?) on conflict(key) do nothing", pushReceipt(r, p), encode(event), stamp); err != nil {
			return err
		}
	}
	// A late push must not move the polling cursor backwards.
	if p.historical {
		return nil
	}
	s := p.scope
	sequence := p.prior.sequence
	if p.prior.hash != p.head {
		sequence++
	}
	if p.prior.hash == p.head && p.prior.event != "" {
		event = p.prior.event
	}
	result, err := q.exec(`insert into execution_graph_source_observations(project_id,flow_id,repository_id,ref,commit_sha,sequence,event_id,last_checked_at)
 values(?,?,?,?,?,?,?,?) on conflict(project_id,flow_id,repository_id,ref) do update set commit_sha=excluded.commit_sha,sequence=excluded.sequence,event_id=excluded.event_id,last_checked_at=excluded.last_checked_at
 where execution_graph_source_observations.sequence=? and execution_graph_source_observations.commit_sha=? and coalesce(execution_graph_source_observations.event_id,'')=?`,
		r.project, r.flow, s.repository, s.ref, p.head, sequence, optionalString(event), stamp, p.prior.sequence, p.prior.hash, p.prior.event)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return reject(409, "分支观察已变化，请重试")
	}
	return nil
}

// The SSH handshake can block while an operator revokes a grant. Check the
// live rule and target before connecting and again before releasing Git auth.
func (q *request) checkTriggerProbe(in graphStart, id, nonce string) error {
	denied := reject(409, "自动执行授权或触发规则已变化")
	if in.gitRule == nil || !taskworker.AutomaticGraphEnabled(in.triggerType) {
		return denied
	}
	r, err := q.loadRule(in.gitRule.id)
	if err != nil {
		return err
	}
	if !sameTrigger(in.gitRule, r) || !r.enabled {
		return denied
	}
	if _, err = q.triggerOwner(r); err != nil {
		return err
	}
	if r.kind == "WEBHOOK" {
		if _, _, err = q.webhookKey(r.cfg, false, false); err != nil {
			return err
		}
	} else if r.kind == "API" {
		actor := q.user.ID
		if err = q.authorize(operator, false); err != nil || actor != q.user.ID {
			return denied
		}
	}
	var valid bool
	if err = q.row("select exists(select 1 from servers where id=? and is_active=1 and automatic_execution_credential_nonce=?)", id, nonce).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return denied
	}
	return nil
}

// Snapshot approval covers repository and server identities even when they
// change between the local HEAD check and a target's first SSH handshake.
func (q *request) triggerProbePlan(r *graphRule, def, meta object) (graphStart, string, error) {
	opts := &sql.TxOptions{ReadOnly: true}
	if q.api.Database.Dialect == "postgres" {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := q.api.Database.BeginTx(q.Context(), opts)
	if err != nil {
		return graphStart{}, "", err
	}
	defer tx.Rollback()
	snapshot := *q
	snapshot.tx = tx
	current, err := snapshot.loadRule(r.id)
	if err != nil {
		return graphStart{}, "", err
	}
	if !sameTrigger(r, current) {
		return graphStart{}, "", reject(409, "触发规则已变化")
	}
	if _, err = snapshot.triggerOwner(r); err != nil {
		return graphStart{}, "", err
	}
	if r.kind == "WEBHOOK" {
		if _, _, err = snapshot.webhookKey(r.cfg, false, false); err != nil {
			return graphStart{}, "", err
		}
	} else if r.kind == "API" {
		if err = snapshot.authorize(operator, false); err != nil {
			return graphStart{}, "", err
		}
		if snapshot.user.ID != q.user.ID {
			return graphStart{}, "", reject(401, "登录已过期，请重新登录")
		}
	}
	in, _, pin, err := snapshot.triggerPlans(r, def, meta, false)
	return in, pin, err
}
