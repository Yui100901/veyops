package taskworker

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/google/uuid"
)

// BuildAccess contains only approved references. Its digest is part of the
// reviewed trigger and is all that is needed in a worker payload.
type BuildGrant struct {
	CredentialID string `json:"credentialId"`
	NodeID       string `json:"nodeId"`
	Step         string `json:"step"`
	Key          string `json:"key"`
	Delivery     string `json:"delivery"`
	Purpose      string `json:"purpose"`
	Kind         string `json:"kind"`
	Nonce        string `json:"nonce"`
}
type BuildAccess struct {
	Project    string       `json:"projectId"`
	Flow       string       `json:"flowId"`
	Version    int64        `json:"version"`
	Trigger    string       `json:"trigger"`
	Definition string       `json:"definition"`
	Repository string       `json:"repositoryId"`
	Ref        string       `json:"ref"`
	Targets    []string     `json:"targets"`
	TargetHash string       `json:"targetHash"`
	Rules      []BuildGrant `json:"rules"`
}

func (a *BuildAccess) Digest() string {
	if a == nil || len(a.Rules) == 0 {
		return ""
	}
	return runledger.Hash(a)
}
func (a *BuildAccess) ForNode(id string) string {
	if a != nil && slices.ContainsFunc(a.Rules, func(g BuildGrant) bool { return g.NodeID == id }) {
		return a.Digest()
	}
	return ""
}
func (g BuildGrant) Valid() bool {
	if !canvasKey.MatchString(g.Key) || strings.HasPrefix(strings.ToUpper(g.Key), "VEYOPS_") || g.Nonce == "" || g.Purpose == "" || g.NodeID == "" || g.CredentialID == "" {
		return false
	}
	switch g.Delivery {
	case "USERNAME", "PASSWORD":
		return g.Kind == "USERNAME_PASSWORD"
	case "SSH_KEY_FILE":
		return g.Kind == "SSH_KEY"
	case "FILE", "VALUE":
		return slices.Contains([]string{"CUSTOM_SECRET", "API_KEY", "API_SECRET"}, g.Kind)
	}
	return false
}

func checkBuildAccess(ctx context.Context, tx *sql.Tx, id, pin string) error {
	var raw, project, flow, host, kind string
	var version int64
	err := tx.QueryRowContext(ctx, `select r.inputs_json,r.project_id,r.flow_id,r.execution_server_id,r.trigger_type,r.version
 from execution_flow_runs r join execution_graphs g on g.id=r.graph_id and g.project_id=r.project_id and g.published_version=r.version
 join execution_graph_versions v on v.graph_id=g.id and v.version=r.version and v.retired_at is null where r.id=$1`, id).Scan(&raw, &project, &flow, &host, &kind, &version)
	if err == sql.ErrNoRows {
		return ErrLease
	}
	if err != nil {
		return err
	}
	var snapshot struct {
		BuildAccess *BuildAccess
		Simplified  struct{ Sources []GraphCheckout }
	}
	if json.Unmarshal([]byte(raw), &snapshot) != nil {
		return ErrLease
	}
	a := snapshot.BuildAccess
	if a == nil || a.Digest() != pin || a.Project != project || a.Flow != flow || a.Version != version || a.Trigger != kind || !slices.Contains(a.Targets, host) || len(snapshot.Simplified.Sources) != 1 {
		return ErrLease
	}
	source := snapshot.Simplified.Sources[0].Source
	if source.RepositoryID != a.Repository || source.Ref != a.Ref || source.CommitSHA == "" {
		return ErrLease
	}
	var ok bool
	err = tx.QueryRowContext(ctx, `select exists(select 1 from repositories r left join credentials c on c.id=r.credential_id where r.id=$1 and r.project_id=$2 and r.clone_url=$3 and r.archived_at is null and coalesce(r.credential_id,'')=$4 and coalesce(c.nonce,'')=$5 and (r.credential_id is null or c.status='ACTIVE'))`, a.Repository, project, source.Access.URL, source.Access.CredentialID, source.Access.CredentialNonce).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrLease
	}
	for _, g := range a.Rules {
		if !g.Valid() {
			return ErrLease
		}
		err = tx.QueryRowContext(ctx, `select exists(select 1 from credentials c where c.id=$1 and c.nonce=$2 and c.type=$3 and c.status='ACTIVE' and not exists(select 1 from servers s where s.credential_id=c.id))`, g.CredentialID, g.Nonce, g.Kind).Scan(&ok)
		if err != nil {
			return err
		}
		if !ok {
			return ErrLease
		}
	}
	return nil
}

func (g BuildGrant) value(m map[string]string) string {
	switch g.Delivery {
	case "PASSWORD":
		return m["password"]
	case "USERNAME":
		return m["username"]
	case "SSH_KEY_FILE":
		return m["privateKey"]
	}
	for _, k := range []string{"value", "secret", "apiKey", "token"} {
		if m[k] != "" {
			return m[k]
		}
	}
	return ""
}

func (h *Host) resolveBuildGrants(ctx context.Context, j *Job, t Target, step string) (*graphResolvedEnvironment, error) {
	g := j.graph
	var raw, node string
	if h.vault == nil || g == nil || g.Cleanup || g.Checkout || g.BuildDigest == "" {
		return nil, ErrLease
	}
	if err := h.queue.db.QueryRowContext(ctx, `select r.inputs_json,n.node_id from execution_flow_runs r join execution_node_runs n on n.run_id=r.id where r.id=$1 and n.id=$2 and n.task_id=$3 and r.execution_server_id=$4 and r.trigger_type is not null and n.node_type in ('SHELL','BUILD','CHECK')`, g.RunID, g.NodeRowID, j.ID, t.ID).Scan(&raw, &node); err != nil {
		return nil, ErrLease
	}
	var s struct {
		CommandToken string
		BuildAccess  *BuildAccess
	}
	if json.Unmarshal([]byte(raw), &s) != nil || s.CommandToken != g.Token || s.BuildAccess.ForNode(node) != g.BuildDigest {
		return nil, ErrLease
	}
	env := &graphResolvedEnvironment{project: s.BuildAccess.Project, values: map[string]string{}, temporary: map[string]bool{}}
	for _, binding := range s.BuildAccess.Rules {
		if binding.NodeID != node || binding.Step != step {
			continue
		}
		if !binding.Valid() {
			return nil, ErrLease
		}
		var enc secrets.Envelope
		if err := h.queue.db.QueryRowContext(ctx, `select ciphertext,nonce,auth_tag from credentials where id=$1 and nonce=$2 and type=$3 and status='ACTIVE'`, binding.CredentialID, binding.Nonce, binding.Kind).Scan(&enc.Ciphertext, &enc.Nonce, &enc.Tag); err != nil {
			return nil, ErrLease
		}
		contents, err := h.vault.Open(enc)
		if err != nil {
			return nil, ErrLease
		}
		v := binding.value(contents)
		if v == "" || len(v) > 65536 || strings.ContainsRune(v, 0) {
			return nil, ErrLease
		}
		env.values[binding.Key] = v
		if binding.Delivery != "USERNAME" {
			env.protected = append(env.protected, v)
		}
		env.temporary[binding.Key] = binding.Delivery == "FILE" || binding.Delivery == "SSH_KEY_FILE"
	}
	return env, nil
}

// The file has no directory entry when the first secret byte is written.
// Closing the inherited descriptor also cleans up after termination or loss
// of the SSH session. The named workspace never holds the credential.
func writeTemporaryGrant(b *strings.Builder, key, value string, fd int) {
	fmt.Fprintf(b, `umask 077
tmp=$(mktemp /tmp/veyops-grant.XXXXXXXXXX) || exit 125
exec 9>"$tmp" %d<"$tmp" || exit 125
rm -f -- "$tmp" || exit 125
printf '%%s' %s >&9 || exit 125
exec 9>&-
unset tmp
export %s=/proc/self/fd/%d || exit 125
test -r "$%s" || exit 125
`, fd, canvasQuote(value), key, fd, key)
}

// Record only the approved reference and the actual consuming step. Failure
// to durably audit usage aborts the same transaction as step admission.
func (q *Queue) auditBuildGrant(ctx context.Context, tx *sql.Tx, j *Job, key string) error {
	g := j.graph
	var raw, node string
	err := tx.QueryRowContext(ctx, `select r.inputs_json,n.node_id from execution_flow_runs r join execution_node_runs n on n.run_id=r.id where r.id=$1 and n.id=$2 and n.task_id=$3`, g.RunID, g.NodeRowID, j.ID).Scan(&raw, &node)
	if err != nil {
		return err
	}
	var s struct{ BuildAccess *BuildAccess }
	if json.Unmarshal([]byte(raw), &s) != nil || s.BuildAccess.ForNode(node) != g.BuildDigest {
		return ErrLease
	}
	for _, rule := range s.BuildAccess.Rules {
		if rule.NodeID != node || rule.Step != key {
			continue
		}
		details, _ := json.Marshal(map[string]string{"projectId": s.BuildAccess.Project, "runId": g.RunID, "flowId": s.BuildAccess.Flow, "nodeId": node, "step": key, "trigger": s.BuildAccess.Trigger, "purpose": rule.Purpose, "serverId": j.graphServer})
		if _, err = tx.ExecContext(ctx, `insert into audit_logs(id,actor_type,action,resource_type,resource_id,details_json,created_at) values($1,'SYSTEM','credential.build.use','credential',$2,$3,$4)`, uuid.NewString(), rule.CredentialID, string(details), q.now()); err != nil {
			return err
		}
	}
	return nil
}

// Catch accidental plain-text spills (e.g. generated client config) before
// another step can archive them. Run in the outer, clean shell; never pass a
// pattern in argv. Only remove our own marker-checked, per-run workspace.
func (w *canvasSession) guardWorkspace(program string, values []string) string {
	if len(values) == 0 {
		return program
	}
	var patterns []string
	for _, v := range values {
		for _, line := range strings.Split(v, "\n") {
			if line != "" {
				patterns = append(patterns, line)
			}
		}
	}
	if len(patterns) == 0 {
		return program
	}
	var b strings.Builder
	b.WriteString(program + "rc=$?\n")
	fmt.Fprintf(&b, `cd -P %s || exit 125
[ ! -L %s ] && [ -f %s/%s ] || exit 125
printf '%%s
' %s | LC_ALL=C grep -arlF -f - -- %s >/dev/null 2>&1
found=$?
if [ "$found" -eq 0 ]; then
  rm -rf -- %s || exit 125
  echo '构建凭据写入了工作区，已阻止归档并清除本次工作区' >&2
  exit 125
fi
[ "$found" -eq 1 ] || exit 125
exit "$rc"
`, w.parent, w.id, w.id, w.marker, canvasQuote(strings.Join(patterns, "\n")), w.id, w.id)
	return b.String()
}
