package taskworker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/deliveryexec"
	"github.com/Yui100901/veyops/internal/workspace"
	"github.com/google/uuid"
)

//go:embed graph_paths.sh
var graphPathsScript string

func graphFileScript(w *canvasSession, first bool) *strings.Builder {
	var script strings.Builder
	flag := "no"
	if first {
		flag = "yes"
	}
	fmt.Fprintf(&script, "set -euo pipefail\nparent=%s\nrun=%s\nmarker=%s\nfirst=%s\n", w.parent, canvasQuote(w.id), canvasQuote(w.marker), flag)
	script.WriteString(workspace.RemoteDigest())
	script.WriteString(strings.ReplaceAll(graphSlotScript, "\r\n", "\n"))
	script.WriteString(strings.ReplaceAll(graphPathsScript, "\r\n", "\n"))
	return &script
}

func (h *Host) graphPaths(ctx context.Context, j *Job, t Target, w *canvasSession, first bool) Result {
	g := j.graph
	count := len(g.Outputs) + len(g.Images)
	if h.vault == nil || !validPathID(g.RunID) || len(g.Inputs) > 20 || count > 20 || len(g.Inputs) > 0 && count > 0 {
		return failed("", "产物任务绑定无效")
	}
	// Materialization is a read of the original plus a private copy. Capture
	// uses new immutable slots. Never execute either under user-defined env.
	script := graphFileScript(w, first)
	var project string
	var relays []graphRelay
	var inputImages []graphImageSource
	prepare := func(tx *sql.Tx, appendCommands bool) error {
		var id string
		var automatic bool
		if err := tx.QueryRowContext(ctx, `select r.project_id,coalesce(r.trigger_type,'MANUAL')<>'MANUAL' from execution_flow_runs r join servers s on s.id=r.execution_server_id
 join credentials c on c.id=s.credential_id join execution_node_runs n on n.run_id=r.id
 where r.id=$1 and n.id=$2 and n.task_id=$3 and s.id=$4 and s.is_active=1 and s.host=$5 and s.port=$6 and s.username=$7
 and s.host_key_fingerprint=$8 and c.id=$9 and c.nonce=$10 and c.status='ACTIVE'
 and (n.node_type='END')=$11`, g.RunID, g.NodeRowID, j.ID, t.ID, t.Host, t.Port, t.Username, t.HostKeyFingerprint, t.CredentialID, t.CredentialNonce, count > 0).Scan(&id, &automatic); err != nil {
			return err
		}
		if project != "" && project != id {
			return errGraphPath
		}
		project = id
		if len(g.Images) > 0 {
			for _, image := range g.Images {
				if image.Push != nil {
					if h.GraphRegistry == nil {
						return errGraphPath
					}
					if _, err := h.GraphRegistry(ctx, tx, *image.Push, false); err != nil {
						return err
					}
				}
			}
			if err := g.checkDocker(ctx, tx, j, t); err != nil {
				return err
			}
		}
		if g.History != nil {
			if !first || count != 0 {
				return errGraphPath
			}
			if err := g.History.prepare(ctx, tx, h.vault, project, t, script, appendCommands, automatic, &relays); err != nil {
				return err
			}
		}
		for _, i := range g.Inputs {
			d := i.Definition()
			if !i.Valid(t) || d.current(ctx, tx, project) != nil {
				return errGraphPath
			}
			if i.Source == "CURRENT" {
				continue
			}
			instance, p, hash, err := ResolveGraphInput(ctx, tx, h.vault, project, d, i.ArtifactID)
			if err != nil || hash != i.Fingerprint || instance != i.ArtifactID || p.ServerID != i.ServerID || p.HostKey != i.HostKey {
				return errGraphPath
			}
			if p.Kind == "DOCKER_IMAGE" {
				reader, pin, err := GraphRelayPin(ctx, tx, p.ServerID, automatic)
				if err != nil || pin != i.SourcePin || reader.HostKeyFingerprint != p.HostKey || !GraphImageSocket(reader.DockerSocketPath) || p.ImageReference != i.ImageReference {
					return errGraphPath
				}
				var pull *GraphRegistry
				if i.Pull != nil && p.Published.Matches(*i.Pull) {
					if h.GraphRegistry == nil {
						return errGraphPath
					}
					if _, err := h.GraphRegistry(ctx, tx, *i.Pull, false); err != nil {
						return err
					}
					pull = i.Pull
				}
				if appendCommands {
					inputImages = append(inputImages, graphImageSource{p, reader, pull})
				}
				continue
			}
			if p.ServerID != t.ID || p.Workspace != nil {
				relay, err := p.relay(ctx, tx, instance, i.SourcePin, false, automatic)
				if err != nil {
					return err
				}
				if appendCommands {
					relays = append(relays, relay)
				}
				continue
			}
			if appendCommands {
				fmt.Fprintf(script, "stage_input %s %s %s %s %s:%d %s\n", instance, p.Kind, p.Token, canvasQuote(p.Path), p.Digest, p.Bytes, p.links())
			}
		}
		for _, d := range g.Outputs {
			if d.current(ctx, tx, project) != nil {
				return errGraphPath
			}
			_, instance := graphPathIdentity(project, g.RunID, d.ID, t.ID)
			if appendCommands {
				fmt.Fprintf(script, "capture_path %s %s %s %s\n", instance, d.Kind, h.vault.ArtifactOwner(t.ID, instance), canvasQuote(d.RelativePath))
			}
		}
		return nil
	}
	if err := h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error { return prepare(tx, true) }); err != nil {
		return failed("", "产物定义、版本或目标身份已变化，请重新确认")
	}
	check := func(ctx context.Context) error {
		return h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error { return prepare(tx, false) })
	}
	var out bytes.Buffer
	result := sshRun(ctx, h.queue, h.vault, t, "bash -s", []byte(script.String()), func(b []byte) error {
		if out.Len()+len(b) > 100<<10 {
			return overBudget
		}
		_, err := out.Write(b)
		return err
	}, check, nil)
	if result.Status != "SUCCESS" {
		if result.Status == "FAILED" && count > 0 && result.Phase == "DISPATCHED" {
			return uncertain("产物快照未完成，请核查保留的工作区和远端槽位")
		}
		return result
	}
	if count == 0 {
		if out.Len() != 0 {
			return failed("", "无法核验输入目录回执")
		}
		for _, r := range relays {
			if transfer := h.transferGraphPath(ctx, r, t, w, check); transfer.Status != "SUCCESS" {
				return transfer
			}
		}
		if len(inputImages) > 0 {
			if result := h.verifyGraphImageInputs(ctx, j, t, inputImages, check); result.Status != "SUCCESS" {
				return result
			}
			if err := check(ctx); err != nil {
				return failed("", "已确认的镜像版本或服务器身份发生变化")
			}
		}
		return success()
	}
	images, err := h.captureGraphImages(ctx, j, t)
	if err != nil {
		return uncertain("镜像标签、引擎或构建回执未获确认，未登记。请核查目标机。")
	}
	if err := h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error {
		now := h.queue.now()
		if _, err := tx.ExecContext(ctx, `insert into system_settings(key,value_json,updated_at) values('projects:dependency-graph-lock','{}',$1) on conflict(key) do update set updated_at=excluded.updated_at`, now); err != nil {
			return err
		}
		if err := h.queue.checkGraphCommand(ctx, tx, j); err != nil {
			return err
		}
		if err := prepare(tx, false); err != nil {
			return err
		}
		if err := h.commitGraphPaths(ctx, tx, project, t, g, now, out.String()); err != nil {
			return err
		}
		return commitGraphImages(ctx, tx, project, t, g, now, images)
	}); err != nil {
		return uncertain("产物回执、权限或版本已变化，未登记。请核查目标机快照。")
	}
	return success()
}

type graphSource struct{ RepositoryID, CommitSHA, Ref, Directory string }

func graphPathSources(ctx context.Context, tx *sql.Tx, run string) ([]graphSource, error) {
	rows, err := tx.QueryContext(ctx, `select output_json from execution_node_runs where run_id=$1 and node_type='CHECKOUT' and status='SUCCESS' and output_json is not null order by position`, run)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []graphSource
	for rows.Next() {
		var raw string
		var data struct{ Sources []graphSource }
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(raw), &data) != nil {
			return nil, errGraphPath
		}
		all = append(all, data.Sources...)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(all) == 0 {
		var raw string
		var snap struct {
			Simplified struct{ WorkspaceSource *GraphHistory }
		}
		if err := tx.QueryRowContext(ctx, "select inputs_json from execution_flow_runs where id=$1", run).Scan(&raw); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(raw), &snap) != nil {
			return nil, errGraphPath
		}
		if history := snap.Simplified.WorkspaceSource; history != nil {
			for _, s := range history.Sources {
				all = append(all, graphSource{s.RepositoryID, s.CommitSHA, s.Ref, s.Path})
			}
		}
	}
	return all, nil
}

func graphScopedService(project, service string) string {
	if service != "" {
		return service
	}
	return deliveryexec.GraphScopeID("unscoped-artifacts", project)
}

// All entries, provenance and audit events become visible in one transaction.
// Only an acknowledged commit allows the following cleanup step to run.
func (h *Host) commitGraphPaths(ctx context.Context, tx *sql.Tx, project string, t Target, g *GraphCommand, now int64, receipt string) error {
	lines := strings.Split(receipt, "\n")
	if len(lines) != 2*len(g.Outputs)+1 || lines[len(lines)-1] != "" {
		return errGraphPath
	}
	sources, err := graphPathSources(ctx, tx, g.RunID)
	if err != nil {
		return err
	}
	var commit any
	if len(sources) > 0 {
		commit = sources[0].CommitSHA
	}
	for i, d := range g.Outputs {
		logical, instance := graphPathIdentity(project, g.RunID, d.ID, t.ID)
		key := lines[i*2]
		digest, size, ok := strings.Cut(lines[i*2+1], ":")
		n, err := strconv.ParseInt(size, 10, 54)
		if !ok || err != nil || n < 0 || strconv.FormatInt(n, 10) != size || !graphChecksum.MatchString(digest) ||
			!utf8.ValidString(key) || !path.IsAbs(key) || path.Clean(key) != key || strings.ContainsFunc(key, unicode.IsControl) ||
			!strings.HasSuffix(key, "/.veyops/artifacts/"+instance+"/payload") {
			return errGraphPath
		}
		p := GraphPhysical{Kind: d.Kind, Location: "SERVER_PATH", Owner: "MANAGED", Path: key, Token: h.vault.ArtifactOwner(t.ID, instance), ServerID: t.ID, HostKey: t.HostKeyFingerprint, RelativePath: d.RelativePath, Digest: digest, Bytes: n}
		if d.Kind == "FILE" {
			p.FileName = path.Base(d.RelativePath)
		}
		if d.RelativePath == "." {
			p.Collection, p.SnapshotRun, p.SnapshotMode = "WORK_DIRECTORY", g.RunID, "FULL"
		}
		physical, err := json.Marshal(p)
		if err != nil {
			return err
		}
		var location bytes.Buffer
		enc := json.NewEncoder(&location)
		enc.SetEscapeHTML(false)
		if err = enc.Encode([]any{p.Location, []string{t.ID, key}}); err != nil {
			return err
		}
		physicalKey := fmt.Sprintf("%x", sha256.Sum256(bytes.TrimSuffix(location.Bytes(), []byte("\n"))))
		err = one(tx.ExecContext(ctx, `insert into artifacts(id,logical_artifact_id,project_id,service_id,artifact_definition_id,artifact_type,artifact_name,
 artifact_kind,storage_type,storage_key,server_id,graph_run_id,graph_node_run_id,physical_json,physical_key,checksum,size_bytes,
 verification_status,verified_at,created_at,source_manifest,source_commit)
 select $1,$2,$3,$4,$5,'FILE',$6,$7,'REMOTE_FILE',$8,$9,$10,$11,$12,$13,$14,$15,'AVAILABLE',$16,$16,1,$17
 where not exists(select 1 from artifacts where physical_key=$13 and lifecycle_state='CLEANING')`,
			instance, logical, project, graphScopedService(project, g.ServiceID), d.ID, d.Name, d.Kind, key, t.ID, g.RunID, g.NodeRowID, string(physical), physicalKey, digest, n, now, commit))
		if err != nil {
			return err
		}
		for position, source := range sources {
			if _, err = tx.ExecContext(ctx, `insert into artifact_sources(artifact_id,position,repository_id,commit_sha,git_ref,path) values($1,$2,$3,$4,nullif($5,''),nullif($6,''))`, instance, position, source.RepositoryID, source.CommitSHA, source.Ref, source.Directory); err != nil {
				return err
			}
		}
		details, _ := json.Marshal(map[string]any{"projectId": project, "artifactId": logical, "serverId": t.ID, "temporary": false})
		_, err = tx.ExecContext(ctx, `insert into audit_logs(id,actor_type,action,resource_type,resource_id,details_json,created_at) values($1,'SYSTEM','artifact.register','artifact',$2,$3,$4)`, uuid.NewString(), instance, string(details), now)
		if err != nil {
			return err
		}
	}
	return nil
}
