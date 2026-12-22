package control

import (
	"database/sql"

	"github.com/Yui100901/veyops/internal/workspace"
)

// sshTarget is an internal execution snapshot. The nonce and fingerprint bind
// a later connection to the administrator-approved credential and host identity.
type sshTarget struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Host         string `json:"host"`
	Port         int    `json:"port"`
	Username     string `json:"username"`
	Socket       string `json:"dockerSocketPath"`
	CredentialID string `json:"credentialId"`
	Fingerprint  string `json:"hostKeyFingerprint"`
	Nonce        string `json:"credentialNonce"`
}

func (q *request) sshTargets(ids []string) ([]sshTarget, error) {
	return q.selectSSHTargets(ids, false)
}
func (q *request) graphTargets(ids []string) ([]sshTarget, error) {
	return q.selectSSHTargets(ids, true)
}
func (q *request) selectSSHTargets(ids []string, graph bool) ([]sshTarget, error) {
	if len(ids) > 100 {
		return nil, reject(400, "单次最多操作100台服务器")
	}
	if len(ids) == 0 {
		return []sshTarget{}, nil
	}
	rows, e := q.db().QueryContext(q.Context(), q.bind("select s.id,s.name,s.host,s.port,s.username,s.docker_socket_path,s.credential_id,s.host_key_fingerprint,c.nonce,coalesce(s.os_type,'') from servers s left join credentials c on c.id=s.credential_id and c.status='ACTIVE' and c.type in ('SSH_PASSWORD','SSH_KEY') where s.is_active=1 and s.id in("+q.listParam()+")"), encode(ids))
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	byID := map[string]sshTarget{}
	for rows.Next() {
		var t sshTarget
		var cid, fp, nonce sql.NullString
		var platform string
		if e = rows.Scan(&t.ID, &t.Name, &t.Host, &t.Port, &t.Username, &t.Socket, &cid, &fp, &nonce, &platform); e != nil {
			return nil, e
		}
		if graph && workspace.WindowsTarget(platform) {
			return nil, reject(400, workspace.UnsupportedWindows)
		}
		if !cid.Valid || cid.String == "" || !fp.Valid || fp.String == "" || !nonce.Valid || nonce.String == "" {
			return nil, reject(400, "请先为服务器 "+t.Name+" 配置 SSH 凭据和已确认的主机指纹")
		}
		t.CredentialID, t.Fingerprint, t.Nonce = cid.String, fp.String, nonce.String
		byID[t.ID] = t
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	result := make([]sshTarget, 0, len(ids))
	for _, id := range ids {
		t, ok := byID[id]
		if !ok {
			return nil, reject(400, "部分目标不可用，已拒绝整个批量操作")
		}
		result = append(result, t)
	}
	return result, nil
}
