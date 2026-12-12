package graphadvance

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/deliveryexec"
	"github.com/Yui100901/veyops/internal/taskworker"
)

var fullCommit = regexp.MustCompile("^(?:[0-9a-f]{40}|[0-9a-f]{64})$")

// Use exactly the commits frozen for checkout. A later branch push must
// neither change a waiting review nor alter the checkout after approval.
func (run *execution) sourceReviewScope(node string) (object, string, error) {
	cmds := run.route.commands
	if cmds == nil || len(cmds.Checkouts) == 0 || cmds.History != nil {
		return nil, "", ErrUnsupported
	}
	bySource := map[string]object{}
	for _, checkout := range cmds.Checkouts {
		id, sha := checkout.Source.RepositoryID, strings.ToLower(checkout.Source.CommitSHA)
		if id == "" || id == "00000000-0000-4000-8000-000000000000" || !fullCommit.MatchString(sha) {
			return nil, "", ErrUnsupported
		}
		bySource[id+":"+sha] = object{"repositoryId": id, "commitSha": sha}
	}
	sources := make([]any, 0, len(bySource))
	for _, key := range slices.Sorted(maps.Keys(bySource)) {
		sources = append(sources, bySource[key])
	}
	scope := object{"kind": "SOURCE_REVIEW", "sources": sources, "artifactIds": []any{}}
	hash, err := deliveryexec.GateHash(run.id, node, run.configuration, scope)
	return scope, hash, err
}

// Parallel branches may have their own reviews. Include only approvals on
// selected paths that feed the command, once each across a shared join.
func (run *execution) commandReviews(node string) ([]taskworker.GraphReview, error) {
	var reviews []taskworker.GraphReview
	seen := map[string]bool{}
	pending := []string{node}
	for len(pending) > 0 {
		id := pending[0]
		pending = pending[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		for _, i := range run.route.Incoming[id] {
			parent := run.route.edges[i].From
			n := run.nodes[parent]
			if n.status != "SKIPPED" {
				pending = append(pending, parent)
			}
		}
		n := run.nodes[id]
		if n.kind != "SOURCE_REVIEW" || n.status != "SUCCESS" {
			continue
		}
		output, err := n.waitingOutput()
		if err != nil {
			return nil, err
		}
		_, hash, err := run.sourceReviewScope(id)
		if err != nil || output["scopeHash"] != hash {
			return nil, taskworker.ErrLease
		}
		reviews = append(reviews, taskworker.GraphReview{Node: id, Actor: text(output["actorId"]), Hash: hash})
	}
	return reviews, nil
}
