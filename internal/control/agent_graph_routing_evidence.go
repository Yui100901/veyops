package control

import (
	"regexp"
	"slices"
	"strings"
)

// Only a positive, explicit request for native routing adds these checks.
// A branch name, normal error handling or a script mention alone is not one.
const routingClause = `(?:^|[，,。；;：:\n】])\s*(?:请|需要|要求|必须)?\s*`

var (
	draftBranchRouting = regexp.MustCompile(`分支(?:路由|分流)|按\s*(?:Git\s*)?分支(?:分别|选择|决定)`)
	draftNativeRoutes  = regexp.MustCompile(routingClause + `(?:使用|设置|创建|生成|用)?(?:两个|2个|两条|独立)(?:独立)?入口(?:或者|或|/)(?:原生)?条件节点`)
	draftFailureNotice = regexp.MustCompile(routingClause + `(?:仅|只)(?:允许)?(?:在|当)?(?:本链|构建|部署|发布|健康检查|探活)?失败(?:时|后)(?:才|再)?(?:自动)?(?:触发|启动)(?:一个|一条)?(?:单独|独立)的?(?:通知|告警)(?:执行流|执行链|链)`)
)

func (r draftReview) routeEvidence() []string {
	if path := r.ordered("CONDITION"); len(path) > 0 {
		return path
	}
	// Two arbitrary endpoints, e.g. a build and its consumer, are not
	// separate branch routes. Look for distinct refs on the same repository.
	type binding struct{ repo, ref, flow string }
	var seen []binding
	for _, rule := range r.rules {
		b := binding{field(rule, "repositoryId"), field(rule, "ref"), field(rule, "flowId")}
		if !draftSourceRule(rule) || rule["tagPattern"] != nil || b.repo == "" || !strings.HasPrefix(b.ref, "refs/heads/") || b.ref == "refs/heads/" || !r.hasEntry(b.flow) {
			continue
		}
		for _, prev := range seen {
			if prev.repo == b.repo && prev.flow != b.flow && prev.ref != b.ref {
				return []string{prev.flow, b.flow}
			}
		}
		seen = append(seen, b)
	}
	return nil
}

func (r draftReview) hasEntry(id string) bool {
	return id != "" && slices.ContainsFunc(r.starts, func(s object) bool { return field(s, "id") == id })
}

// The notification consumer must be a different entry in this fragment.
// A failure rule coming into the producer is the opposite direction.
func (r draftReview) failureConsumer(producer string) string {
	for _, entry := range r.starts[1:] {
		target := field(entry, "id")
		if target == "" || target == producer {
			continue
		}
		matched := false
		for _, rule := range r.rules {
			if rule["flowId"] != target {
				continue
			}
			if rule["kind"] != "UPSTREAM" || rule["upstreamFlowId"] != producer || rule["upstreamStatus"] != "FAILED" {
				matched = false
				break
			}
			matched = true
		}
		if matched {
			return target
		}
	}
	return ""
}
