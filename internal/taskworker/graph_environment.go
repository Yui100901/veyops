package taskworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/secrets"
)

type GraphSecrets struct {
	Files  []GraphEnvironmentFile `json:"fileBindings,omitempty"`
	IDs    map[string]string      `json:"secretVariables"`
	Nonces map[string]string      `json:"secretCredentialNonces"`
	Scopes map[string]string      `json:"secretScopes"`
}

// Bind the references to the reviewed program without copying them into
// task payloads or making the secret values inputs to public digests.
func (s GraphSecrets) Digest() string {
	if len(s.IDs) == 0 && len(s.Files) == 0 || !s.validFiles() || len(s.IDs) > 256 || len(s.IDs) != len(s.Nonces) || len(s.IDs) != len(s.Scopes) {
		return ""
	}
	for k, id := range s.IDs {
		if !canvasKey.MatchString(k) || strings.HasPrefix(strings.ToUpper(k), "VEYOPS_") || id == "" || s.Nonces[k] == "" || s.Scopes[k] == "" {
			return ""
		}
	}
	data, _ := json.Marshal(s)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func (h *Host) graphSecretValues(ctx context.Context, j *Job, t Target) (*graphResolvedEnvironment, error) {
	g := j.graph
	if h.vault == nil || g == nil || g.Cleanup || g.Checkout || g.EnvironmentDigest == "" {
		return nil, ErrLease
	}
	var project, raw string
	var snapshot struct {
		CommandToken string
		Simplified   struct{ Environment GraphSecrets }
	}
	err := h.queue.db.QueryRowContext(ctx, h.queue.sql(`select r.project_id,r.inputs_json from execution_flow_runs r join execution_node_runs n on n.run_id=r.id
 where r.id=$1 and n.id=$2 and n.task_id=$3 and r.execution_server_id=$4 and n.node_type in ('SHELL','CHECK','BUILD') and coalesce(r.trigger_type,'MANUAL')='MANUAL'`), g.RunID, g.NodeRowID, j.ID, t.ID).Scan(&project, &raw)
	if err != nil || json.Unmarshal([]byte(raw), &snapshot) != nil || snapshot.CommandToken != g.Token || snapshot.Simplified.Environment.Digest() != g.EnvironmentDigest {
		return nil, ErrLease
	}
	env := snapshot.Simplified.Environment
	result := map[string]string{}
	for key, id := range env.IDs {
		var enc secrets.Envelope
		query := "select c.ciphertext,c.nonce,c.auth_tag from credentials c where c.id=$1 and c.nonce=$2 and c.status='ACTIVE' and c.type in ('API_KEY','API_SECRET','CUSTOM_SECRET','USERNAME_PASSWORD','ENVIRONMENT_VARIABLE')"
		args := []any{id, env.Nonces[key]}
		switch scope := env.Scopes[key]; scope {
		case "NODE":
			query += " and c.type<>'ENVIRONMENT_VARIABLE'"
		case "PROJECT":
			query += " and exists(select 1 from project_variables v where v.project_id=$3 and v.key=$4 and v.is_secret=1 and v.credential_id=c.id)"
			args = append(args, project, key)
		default:
			query += " and exists(select 1 from project_environment_set_variables v join project_environment_sets s on s.id=v.environment_set_id where s.project_id=$3 and v.key=$4 and s.id=$5 and s.archived_at is null and v.is_secret=1 and v.credential_id=c.id)"
			args = append(args, project, key, scope)
		}
		if err := h.queue.db.QueryRowContext(ctx, h.queue.sql(query), args...).Scan(&enc.Ciphertext, &enc.Nonce, &enc.Tag); err != nil {
			return nil, ErrLease
		}
		values, err := h.vault.Open(enc)
		if err != nil {
			return nil, ErrLease
		}
		for _, name := range []string{"value", "secret", "password", "apiKey", "token"} {
			if value, ok := values[name]; ok {
				if strings.ContainsRune(value, 0) || len(value) > 65536 {
					return nil, ErrLease
				}
				result[key] = value
				break
			}
		}
		if _, ok := result[key]; !ok {
			return nil, ErrLease
		}
	}
	for _, file := range env.Files {
		private, err := h.checkoutCredentials(ctx, project, file.Checkout)
		clear(private)
		if err != nil {
			return nil, ErrLease
		}
	}
	return &graphResolvedEnvironment{project: project, files: env.Files, values: result}, nil
}

// Feed the entire compound command over stdin, so neither the remote command
// line nor the queue contains secrets. The user script receives an empty stdin.
func (h *Host) runGraphWithSecrets(ctx context.Context, j *Job, t Target, w *canvasSession, s Step, first bool, emit func([]byte) error, check func(context.Context) error) Result {
	resolve := func(ctx context.Context) (*graphResolvedEnvironment, error) {
		if j.graph.BuildDigest != "" {
			return h.resolveBuildGrants(ctx, j, t, s.Key)
		}
		return h.graphSecretValues(ctx, j, t)
	}
	env, err := resolve(ctx)
	if err != nil || w == nil {
		return failed("AUTHENTICATION", "流程变量凭据已变化，请重新预览")
	}
	guard := func(ctx context.Context) error {
		current, err := resolve(ctx)
		if err != nil || current.project != env.project || !maps.Equal(env.values, current.values) {
			return ErrLease
		}
		return check(ctx)
	}
	values, redact, err := h.readGraphEnvironment(ctx, t, env, guard)
	if err != nil {
		return failed("AUTHENTICATION", "流程环境文件或仓库凭据已变化，请重新预览")
	}
	session := *w
	var exports strings.Builder
	exports.WriteString(w.exports)
	fd := 3
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if env.temporary[key] {
			if fd > 8 {
				return failed("AUTHENTICATION", "临时文件数量超限")
			}
			writeTemporaryGrant(&exports, key, values[key], fd)
			fd++
		} else {
			fmt.Fprintf(&exports, "export %s=%s || exit 125\n", key, canvasQuote(values[key]))
		}
		if exports.Len() > 512<<10 {
			return failed("", "流程环境变量过大")
		}
	}
	session.exports = exports.String()
	program := "(\n" + session.script(s, first, false, true) + "\n) </dev/null\n"
	script := []byte(session.guardWorkspace(program, env.protected))
	defer clear(script)
	return sshRunWithSecrets(ctx, h.queue, h.vault, t, "/bin/sh -s", script, emit, guard, nil, redact)
}
