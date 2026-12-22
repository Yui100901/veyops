package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/configfile"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/google/uuid"
)

type fileReading struct {
	State   string  `json:"state"`
	Token   *string `json:"token"`
	Digest  *string `json:"digest"`
	Content *string `json:"content,omitempty"`
}
type frozenFile struct {
	MemberRevision int64       `json:"memberRevision,omitempty"`
	Target         sshTarget   `json:"target"`
	Reading        fileReading `json:"reading"`
}

func fileSum(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
func validFileText(s string) bool {
	return len(s) <= 256<<10 && utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool { return r == 127 || (r < 32 && r != '\t' && r != '\n' && r != '\f' && r != '\r') }) < 0
}

type boundedReply struct{ buf bytes.Buffer }

func (b *boundedReply) Write(p []byte) (int, error) {
	if len(p)+b.buf.Len() > 2<<20 {
		return 0, fmt.Errorf("file response exceeds limit")
	}
	return b.buf.Write(p)
}

func (q *request) readRemoteFile(t sshTarget, path string, want bool) fileReading {
	denied := fileReading{State: "DENIED"}
	offline := fileReading{State: "OFFLINE"}
	invalid := fileReading{State: "ERROR"}
	if t.Nonce == "" || t.Fingerprint == "" || q.api.Vault == nil {
		return denied
	}
	const binding = " from servers s join credentials c on c.id=s.credential_id where s.id=? and s.is_active=1 and s.host=? and s.port=? and s.username=? and s.host_key_fingerprint=? and s.docker_socket_path=? and c.id=? and c.nonce=? and c.status='ACTIVE' and c.type in ('SSH_KEY','SSH_PASSWORD')"
	args := []any{t.ID, t.Host, t.Port, t.Username, t.Fingerprint, t.Socket, t.CredentialID, t.Nonce}
	var env secrets.Envelope
	if err := q.row("select c.ciphertext,c.nonce,c.auth_tag"+binding, args...).Scan(&env.Ciphertext, &env.Nonce, &env.Tag); err != nil {
		return denied
	}
	cred, e := q.api.Vault.Open(env)
	if e != nil {
		return denied
	}
	ctx, cancel := context.WithTimeout(q.Context(), 20*time.Second)
	defer cancel()
	addr := net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
	release, e := q.api.Connections.Acquire(ctx, addr, true)
	if e != nil {
		return offline
	}
	defer release()
	select {
	case q.api.probeSlots <- struct{}{}:
		defer func() { <-q.api.probeSlots }()
	case <-ctx.Done():
		return offline
	}
	client, _, e := transport.Dial(ctx, transport.Endpoint{Address: addr, User: t.Username, Fingerprint: t.Fingerprint}, cred)
	if e != nil {
		return offline
	}
	defer client.Close()
	session, e := client.NewSession()
	if e != nil {
		return offline
	}
	defer session.Close()
	var out boundedReply
	session.Stdout = &out
	session.Stdin = strings.NewReader(encode(object{"action": "read", "path": path, "includeContent": want}) + "\n")
	if e = session.Run(configfile.Command); e != nil {
		return offline
	}
	var ok bool
	if e = q.row("select exists(select 1"+binding+")", args...).Scan(&ok); e != nil || !ok {
		return denied
	}
	var read fileReading
	if json.Unmarshal(out.buf.Bytes(), &read) != nil {
		return invalid
	}
	if read.State == "MISSING" && read.Token != nil && targetDigest.MatchString(*read.Token) {
		read.Content = nil
		read.Digest = nil
		return read
	}
	if read.State == "PRESENT" && read.Token != nil && targetDigest.MatchString(*read.Token) && read.Digest != nil && targetDigest.MatchString(*read.Digest) {
		if want && (read.Content == nil || !validFileText(*read.Content) || fileSum(*read.Content) != *read.Digest) {
			return invalid
		}
		if !want {
			read.Content = nil
		}
		return read
	}
	if slices.Contains([]string{"MISSING_PARENT", "DENIED", "OFFLINE", "UNSAFE", "UNSUPPORTED", "TOO_LARGE", "CHANGED", "ERROR"}, read.State) {
		return fileReading{State: read.State}
	}
	return invalid
}

func fileIDs(v any, allowEmpty bool) ([]string, error) {
	ids := []string{}
	a, ok := v.([]any)
	if !ok || len(a) > 100 || !allowEmpty && len(a) == 0 {
		return nil, reject(400, "请选择有效的服务器列表")
	}
	for _, v := range a {
		s, ok := v.(string)
		id, e := uuid.Parse(s)
		if !ok || e != nil || slices.Contains(ids, id.String()) {
			return nil, reject(400, "服务器编号无效或重复")
		}
		ids = append(ids, id.String())
	}
	return ids, nil
}

func (q *request) fileRoster(group string, ids []string) ([]sshTarget, error) {
	const columns = "select s.id,s.name,s.host,s.port,s.username,s.docker_socket_path,s.host_key_fingerprint,c.id as credential,c.nonce from servers s left join credentials c on c.id=s.credential_id and c.status='ACTIVE' and c.type in ('SSH_KEY','SSH_PASSWORD')"
	var rows []object
	var e error
	if group != "" {
		ids, e = q.serverGroupIDs([]string{group}, false)
		if e != nil {
			return nil, e
		}
	}
	rows, e = q.rows(columns+" where s.is_active=1 and s.id in("+q.listParam()+")", encode(ids))
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 || len(rows) > 100 || len(rows) != len(ids) {
		return nil, reject(400, "目标列表为空、超过限制或有服务器已停用")
	}
	hosts := make([]sshTarget, 0, len(rows))
	byID := map[string]sshTarget{}
	for _, r := range rows {
		h := sshTarget{ID: field(r, "id"), Name: field(r, "name"), Host: field(r, "host"), Port: int(r["port"].(int64)), Username: field(r, "username"), Socket: field(r, "docker_socket_path"), CredentialID: field(r, "credential"), Nonce: field(r, "nonce"), Fingerprint: field(r, "host_key_fingerprint")}
		hosts = append(hosts, h)
		byID[h.ID] = h
	}
	for i, id := range ids {
		hosts[i] = byID[id]
	}
	return hosts, nil
}
func compareFile(read fileReading, digest string) string {
	if read.State != "PRESENT" {
		return read.State
	}
	if read.Digest != nil && *read.Digest == digest {
		return "SAME"
	}
	return "DIFFERENT"
}

func (q *request) makeFilePreview(o object) (any, error) {
	path, validation := field(o, "path"), field(o, "validation")
	sensitive, ok := o["sensitive"].(bool)
	if !ok || !configfile.ValidPath(path) || !slices.Contains([]string{"NONE", "JSON", "INI"}, validation) {
		return nil, reject(400, "路径或校验设置无效")
	}
	group, ref := field(o, "groupId"), strings.ToLower(field(o, "referenceServerId"))
	if (group != "") == (o["serverIds"] != nil) {
		return nil, reject(400, "请选择一个分组或手动选择服务器")
	}
	for _, id := range []string{group, ref} {
		if id != "" {
			if _, e := uuid.Parse(id); e != nil {
				return nil, reject(400, "服务器或分组编号无效")
			}
		}
	}
	var ids []string
	var e error
	if group == "" {
		ids, e = fileIDs(o["serverIds"], false)
		if e != nil {
			return nil, e
		}
	}
	var revision int64
	if group != "" {
		g, err := q.nodeGroup(group, false)
		if err != nil {
			return nil, err
		}
		revision = g.MemberRevision
	}
	hosts, e := q.fileRoster(group, ids)
	if e != nil {
		return nil, e
	}
	content, has := o["content"].(string)
	if has == (ref != "") {
		return nil, reject(400, "请选择一个参考文件或一台参考服务器")
	}
	var source fileReading
	if ref != "" {
		i := slices.IndexFunc(hosts, func(t sshTarget) bool { return t.ID == ref })
		if i < 0 {
			return nil, reject(400, "参考服务器必须在核对范围内")
		}
		source = q.readRemoteFile(hosts[i], path, true)
		if source.State != "PRESENT" || source.Content == nil {
			return nil, reject(409, "无法读取参考文件："+source.State)
		}
		content = *source.Content
	}
	if !validFileText(content) {
		return nil, reject(400, "参考文件应为不超过 256 KiB 的 UTF-8 文本")
	}
	digest := fileSum(content)
	roster := make([]frozenFile, len(hosts))
	report := make([]object, len(hosts))
	jobs := make(chan int, len(hosts))
	for i := range hosts {
		jobs <- i
	}
	close(jobs)
	var workers sync.WaitGroup
	for range min(4, len(hosts)) {
		workers.Go(func() {
			for i := range jobs {
				h := hosts[i]
				reading := source
				if h.ID != ref {
					reading = q.readRemoteFile(h, path, !sensitive)
				}
				state := compareFile(reading, digest)
				row := object{"serverId": h.ID, "name": h.Name, "state": state, "digest": reading.Digest}
				if !sensitive && (state == "MISSING" || state == "DIFFERENT" && reading.Content != nil) {
					old := ""
					if reading.Content != nil {
						old = *reading.Content
					}
					row["diff"] = configfile.Diff(old, content)
				}
				reading.Content = nil
				roster[i] = frozenFile{Target: h, Reading: reading, MemberRevision: revision}
				report[i] = row
			}
		})
	}
	workers.Wait()
	id := uuid.NewString()
	t := now()
	exp := t + 15*60_000
	if q.api.Vault == nil {
		return nil, fmt.Errorf("missing configuration key")
	}
	cipher, e := q.api.Vault.SealBound("config-file:"+id, content)
	if e != nil {
		return nil, e
	}
	return q.write(operator, false, func(q *request) (any, error) {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		fresh, e := q.fileRoster(group, ids)
		if e != nil {
			return nil, e
		}
		if group != "" {
			g, err := q.nodeGroup(group, false)
			if err != nil {
				return nil, err
			}
			if g.MemberRevision != revision {
				return nil, reject(409, "节点组成员已变更，请重新预览")
			}
		}
		if !slices.Equal(fresh, hosts) {
			return nil, reject(409, "目标或 SSH 配置已变化，请重新预览")
		}
		_, e = q.exec("insert into config_file_previews(id,owner_id,created_at,expires_at,path,sensitive,validation,group_id,reference_server_id,source_digest,encrypted_source,targets_json) values(?,?,?,?,?,?,?,?,?,?,?,?)", id, q.user.ID, t, exp, path, flag(sensitive), validation, nullText(group), nullText(ref), digest, cipher, encode(roster))
		if e != nil {
			return nil, e
		}
		targetIDs := make([]string, len(hosts))
		for i, h := range hosts {
			targetIDs[i] = h.ID
		}
		if e = q.audit("config-file.preview", "config-file-preview", id, object{"path": path, "sourceDigest": digest, "serverIds": targetIDs, "sensitive": sensitive}); e != nil {
			return nil, e
		}
		return object{"id": id, "path": path, "sensitive": sensitive, "validation": validation, "createdAt": t, "expiresAt": exp, "sourceDigest": digest, "referenceServerId": nullText(ref), "groupId": nullText(group), "targets": report, "taskId": nil}, nil
	})
}
