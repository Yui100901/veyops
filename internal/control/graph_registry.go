package control

import (
	"context"
	"database/sql"

	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/api/types/registry"
)

// Freeze both the host and the selected credential revision. The shared
// registry binding returns the ciphertext and its revision in one read.
func (q *request) graphRegistry(id, repo string) (taskworker.GraphRegistry, usageBinding, error) {
	var pin taskworker.GraphRegistry
	row, err := q.registryRow(id, false)
	if err != nil {
		return pin, usageBinding{}, err
	}
	binding, err := q.registryBinding(row)
	if err != nil {
		return pin, usageBinding{}, err
	}
	pin = taskworker.GraphRegistry{RegistryID: id, RegistryURL: field(row, "registry_url"), Repository: repo,
		Revision: selectionHash([]any{row["credential_id"], binding.stamp})}
	if !pin.Valid() {
		return pin, usageBinding{}, reject(400, "镜像仓库地址或推送路径无效")
	}
	return pin, binding, nil
}

// GraphRegistryAuth is invoked by a leased graph task. A dry check never
// decrypts and the encoded authorization only goes to the pinned daemon.
func (a *API) GraphRegistryAuth(ctx context.Context, tx *sql.Tx, pin taskworker.GraphRegistry, resolve bool) (string, error) {
	q := a.recoveryRequest(ctx)
	q.tx = tx
	current, binding, err := q.graphRegistry(pin.RegistryID, pin.Repository)
	if err != nil || current != pin {
		return "", reject(409, "镜像仓库地址或凭据已变化，请重新确认")
	}
	if !resolve {
		return "", nil
	}
	user, password, err := q.openRegistryBinding(binding)
	if err != nil {
		return "", err
	}
	return authconfig.Encode(registry.AuthConfig{Username: user, Password: password, ServerAddress: pin.RegistryURL})
}

// The producer's publication fixes which optional registry the downstream
// automation may contact. Only the digest itself varies between events.
func (q *request) graphOutputRegistry(output object, slug string) (*taskworker.GraphRegistry, error) {
	if output["pushRegistryId"] == nil && output["pushRepository"] == nil {
		return nil, nil
	}
	repo := slug
	if output["pushRepository"] != nil {
		repo = field(output, "pushRepository")
	}
	pin, _, err := q.graphRegistry(field(output, "pushRegistryId"), repo)
	if err != nil {
		return nil, err
	}
	return &pin, nil
}
