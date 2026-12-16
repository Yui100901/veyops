package control

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"

	"github.com/Yui100901/veyops/internal/dockerinventory"
)

// A binding is an optimistic concurrency check, not an authorization grant.
// The server inventory can also be used without a registered monitor.
func runtimeBinding(target sshTarget, item dockerinventory.Instance, link object) string {
	if field(link, "locationId") == "" || link["candidate"] == true {
		return ""
	}
	sum := sha256.Sum256([]byte(encode([]any{
		dockerEndpoint(target), item.Type, item.ID, item.Name,
		link["monitorId"], link["monitorRevision"], link["locationId"], link["projectId"], link["serviceId"],
	})))
	return hex.EncodeToString(sum[:])
}

func attachRuntimeBindings(target sshTarget, items []dockerinventory.Instance) {
	for _, item := range items {
		for i, link := range item.Associations {
			if binding := runtimeBinding(target, item, link); binding != "" {
				// Replicas can share one monitor row, but never an instance binding.
				item.Associations[i] = maps.Clone(link)
				item.Associations[i]["binding"] = binding
			}
		}
	}
}

func requireRuntimeBinding(target sshTarget, item dockerinventory.Instance, expected string) error {
	if expected == "" {
		return nil
	}
	for _, link := range item.Associations {
		if runtimeBinding(target, item, link) == expected {
			return nil
		}
	}
	return reject(409, "服务绑定、服务器或实例已变化，请刷新服务和实例清单后重试")
}

func (q *request) verifyRuntimeBinding(target sshTarget, item dockerinventory.Instance, expected string) error {
	if expected == "" {
		return nil
	}
	items := []dockerinventory.Instance{item}
	if err := q.linkRuntimeInstances(target.ID, item.Type, items); err != nil {
		return err
	}
	return requireRuntimeBinding(target, items[0], expected)
}

func (id runtimeLogIdentity) instance() dockerinventory.Instance {
	return dockerinventory.Instance{Type: id.Kind, ID: id.ID, Name: id.Name, Project: id.Project, Service: id.Service, Runtime: id.Runtime}
}

func optionalRuntimeBinding(body object) (string, error) {
	binding := field(body, "binding")
	if _, present := body["binding"]; present && !dockerinventory.ContainerID.MatchString(binding) {
		return "", reject(400, "服务绑定标识无效")
	}
	return binding, nil
}
