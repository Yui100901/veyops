package graphadvance

import (
	"encoding/json"
	"strings"

	"github.com/Yui100901/veyops/internal/gitcheckout"
	"github.com/Yui100901/veyops/internal/taskworker"
)

// Match each checkout to its declared source. Older runs with no reviewed
// command digest cannot acquire checkout capability after a restart.
func bindCheckouts(flow, simple object, set *commandSet) error {
	var checkout object
	var declared []any
	for _, raw := range list(flow["nodes"]) {
		node := obj(raw)
		switch node["type"] {
		case "START":
			declared = list(obj(node["start"])["sources"])
		case "CHECKOUT":
			if checkout != nil || !empty(node["inputs"]) || !empty(node["outputs"]) ||
				node["checkout"] != nil && !plainConfig(obj(node["checkout"]), "fullClone") {
				return ErrUnsupported
			}
			checkout = node
		}
	}
	sources := list(simple["sources"])
	if simple["workspaceSource"] != nil {
		var history taskworker.GraphHistory
		raw, err := json.Marshal(simple["workspaceSource"])
		if err != nil || json.Unmarshal(raw, &history) != nil || !empty(simple["sources"]) || flow["model"] != "FLOW_V2" {
			return ErrUnsupported
		}
		set.History = &history
		if checkout != nil {
			set.Steps[text(checkout["id"])] = []taskworker.Step{historyStep()}
		}
		return nil
	}
	if len(declared) == 0 && empty(simple["sources"]) && checkout == nil {
		return nil
	}
	if len(sources) == 0 || len(declared) != len(sources) || checkout == nil || flow["model"] != "FLOW_V2" {
		return ErrUnsupported
	}
	checkoutID := text(checkout["id"])
	full := obj(checkout["checkout"])["fullClone"] == true
	seen := map[string]bool{}
	for i, raw := range sources {
		data, err := json.Marshal(raw)
		var c taskworker.GraphCheckout
		if err != nil || json.Unmarshal(data, &c) != nil {
			return ErrUnsupported
		}
		entry := obj(declared[i])
		key := strings.ToLower(c.Directory)
		if c.ID == "" || c.ID != entry["id"] || c.Source.RepositoryID == "" || c.Source.RepositoryID != entry["repositoryId"] ||
			seen[key] || c.Source.FullClone != full || (c.Source.Access.CredentialID == "") != (c.Source.Access.CredentialNonce == "") {
			return ErrUnsupported
		}
		modules, ok := gitcheckout.Modules(entry)
		if !ok || len(modules) != len(c.Source.Submodules) {
			return ErrUnsupported
		}
		for i, m := range modules {
			frozen := c.Source.Submodules[i]
			if m.Path != frozen.Path || m.RepositoryID != frozen.RepositoryID {
				return ErrUnsupported
			}
		}
		seen[key] = true
		if simple["sourceValidationOnly"] != true {
			if (entry["lfs"] == true) != (c.Source.LFS != nil) {
				return ErrUnsupported
			}
			if _, err := c.Command(); err != nil || c.Source.Ref == "" {
				return ErrUnsupported
			}
		}
		set.Checkouts = append(set.Checkouts, c)
		set.Steps[checkoutID] = append(set.Steps[checkoutID], c.Step())
	}
	return nil
}

func historyStep() taskworker.Step {
	return taskworker.Step{Key: "materialize", Name: "核验并还原历史执行目录", Command: ":", Timeout: 1800}
}

func (c *commandSet) checkoutOutput() []object {
	var sources []object
	if c.History != nil {
		for _, s := range c.History.Sources {
			sources = append(sources, object{"repositoryId": s.RepositoryID, "commitSha": s.CommitSHA, "ref": s.Ref, "directory": s.Path})
		}
	}
	for _, v := range c.Checkouts {
		source := object{"repositoryId": v.Source.RepositoryID, "commitSha": v.Source.CommitSHA, "ref": v.Source.Ref, "directory": v.Directory, "fullClone": v.Source.FullClone}
		if m := v.Source.LFS; m != nil {
			source["lfs"] = object{"files": len(m.Files), "bytes": m.Bytes(), "complete": true}
		}
		var children []object
		for _, m := range v.Source.Submodules {
			children = append(children, object{"repositoryId": m.RepositoryID, "path": m.Path, "commitSha": m.CommitSHA})
		}
		if len(children) > 0 {
			source["submodules"] = children
		}
		sources = append(sources, source)
	}
	return sources
}
