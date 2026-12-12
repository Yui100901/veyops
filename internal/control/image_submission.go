package control

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/catalog"
	"github.com/distribution/reference"
	"github.com/moby/moby/client"
	"golang.org/x/sync/errgroup"
)

type imageReview struct {
	hosts     []sshTarget
	engines   map[string]string
	items     []imageRemoval
	digest    string
	canDelete bool
}

func (b imageBatch) capture(q *request) (imageReview, error) {
	ids := slices.Clone(b.targets)
	for _, s := range b.selections {
		if s.server != "" {
			ids = append(ids, s.server)
		}
	}
	ids = distinct(ids)
	slices.Sort(ids)
	hosts, err := q.sshTargets(ids)
	if err != nil {
		return imageReview{}, err
	}
	return b.captureHosts(q, hosts)
}

func (b imageBatch) captureHosts(q *request, hosts []sshTarget) (imageReview, error) {
	sources := map[string][]imageSelection{}
	for _, s := range b.selections {
		if s.server != "" {
			sources[s.server] = append(sources[s.server], s)
		}
	}
	// The engine probes use no SQL transaction. Results are collected in
	// server ID order, independent of network completion order.
	g, ctx := errgroup.WithContext(q.Context())
	g.SetLimit(4)
	engines := make([]string, len(hosts))
	groups := make([][]imageRemoval, len(hosts))
	for i, t := range hosts {
		if b.operation == "EXPORT" && len(sources[t.ID]) == 0 {
			continue
		}
		g.Go(func() error {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			r := *q
			r.Request = q.Request.WithContext(ctx)
			return r.runtimeDocker(t, "无法核对 "+t.Name+" 的 Docker 引擎", func(c *client.Client, engine string) error {
				engines[i] = engine
				if b.operation != "DELETE" {
					return nil
				}
				rows, err := r.reviewImageRemovals(c, engine, sources[t.ID])
				if err != nil {
					var conflict imageConflict
					if errors.As(err, &conflict) {
						return reject(409, err.Error())
					}
					return err
				}
				groups[i] = rows
				return nil
			})
		})
	}
	if err := g.Wait(); err != nil {
		return imageReview{}, err
	}
	v := imageReview{hosts: hosts, engines: map[string]string{}, items: []imageRemoval{}, canDelete: b.operation == "DELETE"}
	bindings := make([]any, 0, len(hosts))
	for i, h := range hosts {
		if engines[i] != "" {
			v.engines[h.ID] = engines[i]
		}
		bindings = append(bindings, []string{dockerEndpoint(h), engines[i]})
		v.items = append(v.items, groups[i]...)
	}
	if b.operation == "DELETE" {
		for _, item := range v.items {
			if len(item.Reasons) != 0 {
				v.canDelete = false
			}
		}
		v.canDelete = v.canDelete && len(v.items) == len(b.selections)
		v.digest = selectionHash([]any{bindings, v.items})
	}
	return v, nil
}

// Transactions that span multiple image tasks lock the entire batch in one
// order before enqueueOperation takes any per-task queue locks.
func (q *request) checkedImageTargets(hosts []sshTarget, lock bool) (map[string]sshTarget, error) {
	ids := make([]string, len(hosts))
	for i, t := range hosts {
		ids[i] = t.ID
		if lock {
			if _, err := q.exec("update servers set id=id where id=?", t.ID); err != nil {
				return nil, err
			}
		}
	}
	current, err := q.sshTargets(ids)
	if err != nil {
		return nil, err
	}
	result := map[string]sshTarget{}
	for i, t := range current {
		if dockerEndpoint(t) != dockerEndpoint(hosts[i]) {
			return nil, reject(409, "服务器或凭据已变化，请重新确认")
		}
		result[t.ID] = t
	}
	return result, nil
}

func (q *request) previewImageDeletion() (any, error) {
	batch, err := q.imageBatch(true)
	if err != nil {
		return nil, err
	}
	v, err := batch.capture(q)
	if err != nil {
		return nil, err
	}
	if err = q.authorize(operator, false); err != nil {
		return nil, err
	}
	if _, err = q.checkedImageTargets(v.hosts, false); err != nil {
		return nil, err
	}
	return object{"items": v.items, "canDelete": v.canDelete, "review": v.digest}, nil
}

func registryDomain(s string) string {
	if s == "index.docker.io" || s == "registry-1.docker.io" {
		return "docker.io"
	}
	return s
}

func (b imageBatch) registrySnapshot(q *request, lock bool) (object, error) {
	if b.registry == "" {
		return nil, nil
	}
	row, err := q.registryRow(b.registry, lock)
	if err != nil {
		return nil, err
	}
	host := registryDomain(field(row, "registry_url"))
	for _, s := range b.selections {
		n, err := imageNamed(s.ref, b.operation == "PUSH")
		if err != nil || registryDomain(reference.Domain(n)) != host {
			return nil, reject(400, "镜像引用与所选仓库地址不匹配")
		}
	}
	binding, err := q.registryBinding(row)
	if err != nil {
		return nil, err
	}
	return object{"id": row["id"], "registryUrl": row["registry_url"], "credentialId": row["credential_id"], "credentialRevision": binding.stamp}, nil
}

func (q *request) submitImages() (any, error) {
	b, err := q.imageBatch(false)
	if err != nil {
		return nil, err
	}
	registry, err := b.registrySnapshot(q, false)
	if err != nil {
		return nil, err
	}
	v, err := b.capture(q)
	if err != nil {
		return nil, err
	}
	if b.operation == "DELETE" && (!v.canDelete || v.digest != b.review) {
		return nil, reject(409, "删除范围或保护状态已变化，请重新预览")
	}
	return q.write(operator, false, func(q *request) (any, error) {
		return q.submitImageBatch(b, registry, v)
	})
}

func (q *request) submitImageBatch(b imageBatch, registry object, v imageReview) (object, error) {
	current, err := b.registrySnapshot(q, true)
	if err != nil {
		return nil, err
	}
	if !maps.Equal(registry, current) {
		return nil, reject(409, "镜像仓库或凭据已变化，请重新确认")
	}
	targets, err := q.checkedImageTargets(v.hosts, true)
	if err != nil {
		return nil, err
	}
	tasks := make([]object, 0, len(b.selections))
	for _, s := range b.selections {
		op := object{"operation": b.operation, "reference": s.ref}
		if s.server != "" {
			op["source"], op["imageId"] = targets[s.server], s.id
		}
		if registry != nil {
			op["registry"] = registry
		}
		if b.container != nil {
			op["container"] = b.container
		}
		if b.newRef != "" {
			op["newReference"] = b.newRef
		}
		if b.destination != "" {
			op["destination"] = b.destination
		}
		if b.directory != "" {
			op["directory"] = b.directory
		}
		if b.operation == "DELETE" {
			for _, item := range v.items {
				if item.ID == s.id && item.Server == s.server {
					op["deletionIdentity"] = item.Identity
					break
				}
			}
			if !targetDigest.MatchString(field(op, "deletionIdentity")) {
				return nil, reject(409, "镜像删除预览不完整")
			}
		}
		dest := b.targets
		if len(dest) == 0 {
			dest = []string{s.server}
		}
		ids := dest
		if s.server != "" && (len(dest) > 1 || dest[0] != s.server) {
			op["destinationServerIds"] = dest
			ids = distinct(append([]string{s.server}, dest...))
		}
		participants := make([]sshTarget, 0, len(ids))
		engines := map[string]string{}
		for _, id := range ids {
			participants = append(participants, targets[id])
			if engine := v.engines[id]; engine != "" {
				engines[id] = engine
			}
		}
		op["engineIds"] = engines
		task, err := q.enqueueImage(op, participants, dest, "")
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return object{"tasks": tasks}, nil
}

func (q *request) enqueueImage(op object, participants []sshTarget, destinations []string, key string) (object, error) {
	settings, _, _, err := q.operationDefaults(selectedHosts{})
	if err != nil {
		return nil, err
	}
	action, ref := field(op, "operation"), field(op, "reference")
	label := taskImageLabels[action]
	name := label + " · " + catalog.ImageLabel(ref, field(op, "imageId"))
	archive, importing := op["archive"].(uploadManifest)
	if len(archive.Images) > 1 {
		name += fmt.Sprintf(" 等 %d 个镜像", len(archive.Images))
	}
	payload := object{"imageOperation": op, "steps": []object{{"name": label, "command": ""}},
		"strategy": "PARALLEL", "failurePolicy": "CONTINUE", "timeout": settings["defaultOperationTimeoutSeconds"], "maxParallel": settings["defaultMaxParallelTargets"]}
	if importing {
		payload["strategy"], payload["failurePolicy"], payload["maxParallel"] = "SEQUENTIAL", "STOP", 1
	}
	id, err := q.enqueueOperation(operationSubmission{kind: "IMAGE_OPERATION", name: name, payload: payload, targets: participants, confirmation: nullText(key)})
	if err != nil {
		return nil, err
	}
	details := object{"reference": ref, "targetServerIds": destinations}
	if importing {
		ids := make([]string, len(archive.Images))
		for i, im := range archive.Images {
			ids[i] = im.ImageID
		}
		details = object{"targetServerId": participants[0].ID, "checksum": archive.Checksum, "sizeBytes": archive.SizeBytes, "imageIds": ids}
	}
	task := object{"id": id, "name": name, "reference": ref}
	if source, ok := op["source"].(sshTarget); ok {
		details["sourceServerId"], task["serverId"] = source.ID, source.ID
		if op["destination"] == "DOWNLOAD" {
			task["downloadUrl"] = prefix + "images/exports/" + id + "/" + source.ID
		}
	}
	if reg := obj(op["registry"]); reg != nil {
		details["registryId"] = reg["id"]
	}
	if op["newReference"] != nil {
		details["newReference"] = op["newReference"]
	}
	if err = q.audit("image."+strings.ToLower(action), "task", id, details); err != nil {
		return nil, err
	}
	return task, nil
}
