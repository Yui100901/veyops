package taskworker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Yui100901/veyops/internal/gitmetadata"
	"github.com/Yui100901/veyops/internal/gitssh"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/targetgit"
)

// GraphCheckout is the frozen TS/Go source format. Only its digest is copied
// to the queue. Read the actual repository binding from its parent run.
type GraphCheckout struct {
	ID        string `json:"id"`
	Directory string `json:"directory"`
	Source    struct {
		RepositoryID string `json:"repositoryId"`
		CommitSHA    string `json:"commitSha"`
		Ref          string `json:"ref"`
		FullClone    bool   `json:"fullClone"`
		Access       struct {
			URL             string `json:"clone_url"`
			CredentialID    string `json:"credential_id"`
			CredentialNonce string `json:"credentialNonce"`
		} `json:"access"`
	} `json:"source"`
}

func (c GraphCheckout) Step() Step {
	raw, _ := json.Marshal(c)
	digest := sha256.Sum256(raw)
	return Step{Key: "checkout-" + hex.EncodeToString(digest[:]), Name: "检出 " + c.Directory, Timeout: 300}
}

func (c GraphCheckout) Command() (string, error) {
	s := c.Source
	return targetgit.CheckoutCommand(s.Access.URL, s.CommitSHA, c.Directory, s.FullClone)
}

func (h *Host) checkoutCredentials(ctx context.Context, project, server string, c GraphCheckout) (gitmetadata.Repository, error) {
	access := c.Source.Access
	r := gitmetadata.Repository{URL: access.URL}
	var env secrets.Envelope
	var kind string
	err := h.queue.db.QueryRowContext(ctx, h.queue.sql(`select coalesce(k.ciphertext,''),coalesce(k.nonce,''),coalesce(k.auth_tag,''),coalesce(k.type,'')
 from repositories r left join credentials k on k.id=r.credential_id
 where r.project_id=$1 and r.id=$2 and r.archived_at is null and r.clone_url=$3
 and coalesce(r.credential_id,'')=$4 and coalesce(k.nonce,'')=$5 and
 (r.credential_id is null or (k.status='ACTIVE' and k.type in ('GIT_TOKEN','GIT_PASSWORD','USERNAME_PASSWORD','GIT_SSH_KEY')))`),
		project, c.Source.RepositoryID, access.URL, access.CredentialID, access.CredentialNonce).Scan(&env.Ciphertext, &env.Nonce, &env.Tag, &kind)
	if err != nil {
		return r, err
	}
	if gitssh.Valid(access.URL) != (kind == gitssh.Kind) {
		return r, ErrLease
	}
	if access.CredentialID == "" {
		return r, nil
	}
	data, err := h.vault.Open(env)
	if err != nil {
		return r, err
	}
	if kind == gitssh.Kind {
		r.SSH, err = gitssh.New(data)
		if err != nil || !r.SSH.Matches(r.URL) || !r.SSH.Allows(server) {
			return r, ErrLease
		}
		return r, nil
	}
	r.User, r.Password = data["username"], data["token"]
	if r.User == "" {
		r.User = "oauth2"
	}
	if r.Password == "" {
		r.Password = data["password"]
	}
	if r.Password == "" || strings.ContainsAny(r.User+r.Password, "\x00\r\n") {
		return r, errors.New("无效的仓库访问凭据")
	}
	return r, nil
}

// Never pass the build environment to Git. In particular an untrusted PATH,
// GIT_* or shell startup file must not get access to the credential pipe.
func (h *Host) checkoutGraph(ctx context.Context, j *Job, t Target, workspace *canvasSession, steps []Step, index int, emit func([]byte) error, check func(context.Context) error) Result {
	g := j.graph
	invalid := failed("", "检出请求或仓库绑定已失效")
	if h.vault == nil || g == nil || !g.Checkout || g.Cleanup || workspace == nil {
		return invalid
	}
	var project, raw string
	var inputs struct {
		CommandToken string
		Simplified   struct {
			Sources              []GraphCheckout
			SourceValidationOnly bool
		}
	}
	err := h.queue.db.QueryRowContext(ctx, h.queue.sql(`select r.project_id,r.inputs_json from execution_flow_runs r
 join execution_node_runs n on n.run_id=r.id where r.id=$1 and n.id=$2 and n.task_id=$3
 and n.node_type='CHECKOUT' and r.execution_server_id=$4`), g.RunID, g.NodeRowID, j.ID, t.ID).Scan(&project, &raw)
	if err != nil || json.Unmarshal([]byte(raw), &inputs) != nil || g.Token != inputs.CommandToken || inputs.Simplified.SourceValidationOnly || len(inputs.Simplified.Sources) != len(steps) {
		return invalid
	}
	c := inputs.Simplified.Sources[index]
	command, err := c.Command()
	if err != nil || steps[index] != c.Step() {
		return invalid
	}
	remote, err := h.checkoutCredentials(ctx, project, t.ID, c)
	if err != nil {
		return invalid
	}
	input := []byte(remote.User + "\n" + remote.Password + "\n")
	if remote.SSH != nil {
		input = []byte(remote.SSH.HostKey() + "\n\n")
	}
	defer clear(input)
	guard := func(ctx context.Context) error {
		if err := check(ctx); err != nil {
			return err
		}
		_, err := h.checkoutCredentials(ctx, project, t.ID, c)
		if err != nil {
			return ErrLease
		}
		return nil
	}
	plain := *workspace
	plain.exports = ""
	script := plain.script(Step{Command: command}, g.First && index == 0, false, true)
	var receipt bytes.Buffer
	r := sshInputWithGit(ctx, h.queue, h.vault, t, script, bytes.NewReader(input), func(data []byte) error {
		if receipt.Len()+len(data) > 512 {
			return overBudget
		}
		_, err := receipt.Write(data)
		return err
	}, guard, nil, nil, remote.SSH)
	if r.Status != "SUCCESS" {
		return r
	}
	want := c.Source.CommitSHA + "\n\n\nfalse\n"
	if v := receipt.String(); v != want+"false\n" && (c.Source.FullClone || v != want+"true\n") {
		return uncertain("检出回执与已确认提交不匹配，请核查工作区")
	}
	if err := emit([]byte("目标端检出 " + c.Directory + " · " + c.Source.CommitSHA + "\n")); err != nil {
		return uncertain("检出完成但日志写入失败，请核查工作区")
	}
	return r
}
