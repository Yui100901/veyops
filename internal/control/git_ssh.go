package control

import (
	"context"
	"strings"

	"github.com/Yui100901/veyops/internal/gitmetadata"
	"github.com/Yui100901/veyops/internal/gitssh"
	"github.com/Yui100901/veyops/internal/secrets"
	"golang.org/x/crypto/ssh"
)

// Check both directions on creation and rotation, under the dependency lock.
// A different credential ID for the same private key does not isolate its use.
func (q *request) distinctGitKey(kind string, values map[string]string) error {
	if kind != gitssh.Kind && kind != "SSH_KEY" {
		return nil
	}
	other := gitssh.Kind
	if kind == gitssh.Kind {
		other = "SSH_KEY"
		if _, err := gitssh.New(values); err != nil {
			return reject(400, err.Error())
		}
		ids := strings.Split(values["serverIds"], ",")
		var n int
		if err := q.row("select count(*) from servers where id in ("+q.listParam()+") and is_active=1 and coalesce(host_key_fingerprint,'')<>''", encode(ids)).Scan(&n); err != nil {
			return err
		}
		if n != len(ids) {
			return reject(400, "Git SSH 只能授权给已核对主机指纹的启用服务器")
		}
	}
	fingerprint := func(v map[string]string) string {
		var s ssh.Signer
		var err error
		if v["passphrase"] == "" {
			s, err = ssh.ParsePrivateKey([]byte(v["privateKey"]))
		} else {
			s, err = ssh.ParsePrivateKeyWithPassphrase([]byte(v["privateKey"]), []byte(v["passphrase"]))
		}
		if err != nil {
			return ""
		}
		return ssh.FingerprintSHA256(s.PublicKey())
	}
	want := fingerprint(values)
	if want == "" {
		return nil
	} // Preserve legacy SSH credential validation.
	rows, err := q.rows("select ciphertext,nonce,auth_tag from credentials where type=?", other)
	if err != nil {
		return err
	}
	for _, r := range rows {
		m, e := q.api.Vault.Open(secrets.Envelope{Ciphertext: field(r, "ciphertext"), Nonce: field(r, "nonce"), Tag: field(r, "auth_tag")})
		if e != nil {
			return reject(409, "无法确认现有 SSH 密钥用途，请检查凭据中心")
		}
		if fingerprint(m) == want {
			return reject(400, "Git 部署密钥不能与登录或脚本 SSH 私钥共用")
		}
	}
	return nil
}

func (q *request) gitIdentity(id, nonce, clone string) (*gitssh.Identity, error) {
	var env secrets.Envelope
	if q.api.Vault == nil || id == "" || nonce == "" || q.row(`select ciphertext,nonce,auth_tag from credentials
        where id=? and nonce=? and status='ACTIVE' and type='GIT_SSH_KEY'`, id, nonce).Scan(&env.Ciphertext, &env.Nonce, &env.Tag) != nil {
		return nil, refsUnavailable
	}
	m, err := q.api.Vault.Open(env)
	if err != nil {
		return nil, refsUnavailable
	}
	identity, err := gitssh.New(m)
	if err != nil || !identity.Matches(clone) {
		return nil, refsUnavailable
	}
	return identity, nil
}

func (q *request) repositoryRemote(row object) (gitmetadata.Repository, error) {
	r := gitmetadata.Repository{URL: field(row, "clone_url")}
	var err error
	if gitssh.Valid(r.URL) {
		r.SSH, err = q.gitIdentity(field(row, "credential_id"), field(row, "current_nonce"), r.URL)
	} else if r.URL, err = repoURL(r.URL); err == nil {
		r.User, r.Password, err = q.checkoutAuth(row)
	}
	return r, err
}

func repositoryRefs(ctx context.Context, r gitmetadata.Repository) (snapshot, error) {
	if r.SSH == nil {
		return getRefs(ctx, r.URL, r.User, r.Password)
	}
	if !r.SSH.Matches(r.URL) {
		return snapshot{}, refsUnavailable
	}
	data, err := r.SSH.Advertisement(ctx)
	if err != nil {
		return snapshot{}, refsUnavailable
	}
	return advertised(data, "")
}
