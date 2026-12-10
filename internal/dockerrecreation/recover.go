// Package dockerrecreation reconciles Veyops replacement receipts on the original Engine.
package dockerrecreation

import (
	"context"
	"fmt"
	"strings"

	"github.com/Yui100901/docker-manager/sdk/rerun"
	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

type Conflict struct{ message string }

func (e *Conflict) Error() string { return e.message }
func conflict(s string) error     { return &Conflict{s} }

type Summary struct {
	EngineID      string                  `json:"engineId"`
	OriginalID    string                  `json:"originalId"`
	OriginalImage string                  `json:"originalImage"`
	TargetImage   string                  `json:"targetImage"`
	Name          string                  `json:"name"`
	WasRunning    bool                    `json:"wasRunning"`
	RestartPolicy container.RestartPolicy `json:"restartPolicy"`
}
type Receipt struct {
	ID, CandidateID string
	Cutover         bool
	Summary         Summary
}
type Engine interface {
	DaemonID(context.Context) (string, error)
	OwnedIDs(context.Context, string) ([]string, error)
	InspectContext(context.Context, string) (container.InspectResponse, error)
	StopContext(context.Context, string) error
	RemoveContext(context.Context, string, bool, bool) error
	RenameContext(context.Context, string, string) error
	StartContext(context.Context, string) error
	SetRestartPolicy(context.Context, string, container.RestartPolicy) error
}
type Moby struct {
	*rerun.MobyEngine
	client *client.Client
}

func New(c *client.Client) *Moby { return &Moby{rerun.NewEngine(c), c} }
func (m *Moby) OwnedIDs(ctx context.Context, op string) ([]string, error) {
	rows, e := m.client.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add("label", "io.veyops.recreation="+op)})
	if e != nil {
		return nil, e
	}
	ids := []string{}
	for _, row := range rows.Items {
		ids = append(ids, row.ID)
	}
	return ids, nil
}
func (m *Moby) SetRestartPolicy(ctx context.Context, id string, p container.RestartPolicy) error {
	_, e := m.client.ContainerUpdate(ctx, id, client.ContainerUpdateOptions{RestartPolicy: &p})
	return e
}
func prior(id string) string  { return "veyops-previous-" + id }
func staged(id string) string { return "veyops-next-" + id }
func inspect(ctx context.Context, d Engine, ref string) (*container.InspectResponse, error) {
	v, e := d.InspectContext(ctx, ref)
	if errdefs.IsNotFound(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	if v.ID == "" || v.Config == nil || v.State == nil || v.HostConfig == nil {
		return nil, conflict("容器检查信息不完整")
	}
	return &v, nil
}
func owned(c *container.InspectResponse, r Receipt) bool {
	return c != nil && c.Config.Labels["io.veyops.recreation"] == r.ID && c.ID != r.Summary.OriginalID && c.Image == r.Summary.TargetImage && (r.CandidateID == "" || r.CandidateID == c.ID)
}
func identity(ctx context.Context, d Engine, r Receipt) error {
	id, e := d.DaemonID(ctx)
	if e != nil {
		return e
	}
	if id == "" || id != r.Summary.EngineID {
		return conflict("引擎身份已变化")
	}
	return nil
}

// Recover journals the immutable target of every mutation and always re-inspects on retry.
// It accepts receipts written by the original TypeScript replacement path.
func Recover(ctx context.Context, d Engine, r Receipt, before func(step, candidateID string) error) (string, error) {
	if before == nil || r.ID == "" || r.Summary.Name == "" {
		return "", conflict("重建回执缺少身份")
	}
	if e := identity(ctx, d, r); e != nil {
		return "", e
	}
	s := r.Summary
	old, e := inspect(ctx, d, s.OriginalID)
	if e != nil {
		return "", e
	}
	if old == nil || old.ID != s.OriginalID || old.Image != s.OriginalImage || (old.Name != "/"+s.Name && old.Name != "/"+prior(r.ID)) {
		return "", conflict("请核对旧容器 ID、镜像和名称")
	}
	if !r.Cutover && (old.Name != "/"+s.Name || old.State.Running != s.WasRunning) {
		return "", conflict("旧实例状态与切换前回执不一致，请人工核对")
	}
	current, e := inspect(ctx, d, s.Name)
	if e != nil {
		return "", e
	}
	next, e := inspect(ctx, d, staged(r.ID))
	if e != nil {
		return "", e
	}
	if (current != nil && current.ID != old.ID && !owned(current, r)) || (next != nil && !owned(next, r)) || (owned(current, r) && next != nil && next.ID != current.ID) {
		return "", conflict("同名容器身份不符，请人工核对")
	}
	candidate := next
	if owned(current, r) {
		candidate = current
	}
	// A create can commit before its ID is saved. An operator may then rename that
	// instance. A missing temporary name alone cannot establish that it is gone.
	owners, e := d.OwnedIDs(ctx, r.ID)
	if e != nil {
		return "", e
	}
	if candidate != nil && len(owners) != 1 {
		return "", conflict("候选容器身份在核查期间发生变化，请重新核对")
	}
	for _, id := range owners {
		if candidate == nil || id != candidate.ID {
			return "", conflict("操作标签关联的候选已改名或不唯一，请人工核对")
		}
	}
	if candidate == nil && r.CandidateID != "" {
		known, e := inspect(ctx, d, r.CandidateID)
		if e != nil {
			return "", e
		}
		if known != nil {
			return "", conflict("候选容器已改名，请人工核对")
		}
	}
	if candidate != nil {
		r.CandidateID = candidate.ID
	}
	mutate := func(step string, action func() error) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		if e := identity(ctx, d, r); e != nil {
			return e
		}
		if e := before(step, r.CandidateID); e != nil {
			return e
		}
		return action()
	}
	if candidate != nil {
		if candidate.State.Running {
			if e = mutate("RESTORE_STOP_CANDIDATE", func() error { return d.StopContext(ctx, candidate.ID) }); e != nil {
				return "", e
			}
		}
		if e = mutate("RESTORE_REMOVE_CANDIDATE", func() error { return d.RemoveContext(ctx, candidate.ID, false, false) }); e != nil {
			return "", e
		}
	}
	if !r.Cutover {
		return "UNCHANGED", nil
	}
	if old.Name != "/"+s.Name {
		if e = mutate("RESTORE_NAME", func() error { return d.RenameContext(ctx, old.ID, s.Name) }); e != nil {
			return "", e
		}
	}
	policy := old.HostConfig.RestartPolicy
	if policy.Name == "" {
		policy.Name = container.RestartPolicyDisabled
	}
	if policy != s.RestartPolicy {
		if policy.Name != container.RestartPolicyDisabled {
			return "", conflict("旧实例的重启策略已被修改，请人工核对")
		}
		if e = mutate("RESTORE_POLICY", func() error { return d.SetRestartPolicy(ctx, old.ID, s.RestartPolicy) }); e != nil {
			return "", e
		}
	}
	if old.State.Running != s.WasRunning {
		if s.WasRunning {
			e = mutate("RESTORE_START_ORIGINAL", func() error { return d.StartContext(ctx, old.ID) })
		} else {
			e = mutate("RESTORE_STOP_ORIGINAL", func() error { return d.StopContext(ctx, old.ID) })
		}
		if e != nil {
			return "", e
		}
	}
	old, e = inspect(ctx, d, s.OriginalID)
	if e != nil {
		return "", e
	}
	if old == nil || old.ID != s.OriginalID || strings.TrimPrefix(old.Name, "/") != s.Name || old.State.Running != s.WasRunning {
		return "", conflict("旧实例尚未恢复到原状态")
	}
	state := string(old.State.Status)
	if s.WasRunning && state == "running" {
		return "RESTORED_RUNNING", nil
	}
	if !s.WasRunning && (state == "created" || state == "exited") {
		return "RESTORED_STOPPED", nil
	}
	return "", fmt.Errorf("旧实例状态 %s 需要人工核对", state)
}
