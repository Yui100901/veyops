package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

var objectID = regexp.MustCompile("^(?:[0-9a-f]{40}|[0-9a-f]{64})$")
var refsUnavailable = errors.New("分支同步失败，请检查仓库配置并重试")
var refsTemporary = errors.New("仓库服务暂时不可用，请稍后重试")

type ref struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
}
type snapshot struct {
	commits    map[string]string
	tagObjects map[string]string
	Default    *string  `json:"defaultBranch"`
	Branches   []ref    `json:"branches"`
	Tags       []string `json:"tags"`
	Synced     int64    `json:"syncedAt"`
}

func validRef(s string) bool {
	if !utf8.ValidString(s) || !validText(s, 1, 255) || s == "@" || s[0] == '-' || strings.HasSuffix(s, ".") || strings.Contains(s, "..") || strings.Contains(s, "@{") || strings.ContainsAny(s, " ~^:?*[\\]") || strings.ContainsFunc(s, unicode.IsControl) {
		return false
	}
	for _, c := range strings.Split(s, "/") {
		if c == "" || c[0] == '.' || strings.HasSuffix(c, ".lock") {
			return false
		}
	}
	return true
}

// Read the v0/v1 upload-pack advertisement only. A flush terminates the list;
// truncated data, partial packets and unsupported transports never publish a cache.
func advertised(b []byte, secret string) (snapshot, error) {
	s := snapshot{Branches: []ref{}, Tags: []string{}}
	var head string
	packet := func() (string, error) {
		if len(b) < 4 {
			return "", refsUnavailable
		}
		n, e := strconv.ParseUint(string(b[:4]), 16, 16)
		b = b[4:]
		if e != nil {
			return "", refsUnavailable
		}
		if n == 0 {
			return "", nil
		}
		if n <= 4 || n > 65520 || int(n)-4 > len(b) {
			return "", refsUnavailable
		}
		v := string(b[:n-4])
		b = b[n-4:]
		return strings.TrimSuffix(v, "\n"), nil
	}
	line, e := packet()
	if e != nil || line != "# service=git-upload-pack" {
		return s, refsUnavailable
	}
	line, e = packet()
	if e != nil || line != "" {
		return s, refsUnavailable
	}
	for {
		line, e = packet()
		if e != nil {
			return s, e
		}
		if line == "" {
			if len(b) != 0 {
				return s, refsUnavailable
			}
			break
		}
		if line == "version 1" {
			continue
		}
		contents, caps, _ := strings.Cut(line, "\x00")
		for _, capability := range strings.Fields(caps) {
			if h, ok := strings.CutPrefix(capability, "symref=HEAD:refs/heads/"); ok {
				head = h
			}
		}
		sha, name, ok := strings.Cut(contents, " ")
		if !ok || !objectID.MatchString(sha) {
			return s, refsUnavailable
		}
		if secret != "" && strings.Contains(name, secret) {
			continue
		}
		if b, ok := strings.CutPrefix(name, "refs/heads/"); ok && validRef(b) {
			s.Branches = append(s.Branches, ref{b, sha})
			if b == head {
				v := b
				s.Default = &v
			}
		}
		if tag, ok := strings.CutPrefix(name, "refs/tags/"); ok {
			tag, peeled := strings.CutSuffix(tag, "^{}")
			if !validRef(tag) {
				continue
			}
			if s.commits == nil {
				s.commits = map[string]string{}
			}
			if !peeled {
				if s.tagObjects == nil {
					s.tagObjects = map[string]string{}
				}
				s.tagObjects[tag] = sha
				s.Tags = append(s.Tags, tag)
			}
			if peeled || s.commits[tag] == "" {
				s.commits[tag] = sha
			}
		}
	}
	sort.Slice(s.Branches, func(i, j int) bool { return s.Branches[i].Name < s.Branches[j].Name })
	slices.Sort(s.Tags)
	return s, nil
}
func getRefs(ctx context.Context, clone, user, secret string) (snapshot, error) {
	normalized, e := repoURL(clone)
	if e != nil {
		return snapshot{}, refsUnavailable
	}
	req, e := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(normalized, "/")+"/info/refs?service=git-upload-pack", nil)
	if e != nil {
		return snapshot{}, refsUnavailable
	}
	req.Header.Set("Accept", "application/x-git-upload-pack-advertisement")
	if secret != "" {
		req.SetBasicAuth(user, secret)
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, e := client.Do(req)
	if e != nil {
		return snapshot{}, refsTemporary
	}
	defer response.Body.Close()
	if response.StatusCode >= 500 || response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusRequestTimeout {
		return snapshot{}, refsTemporary
	}
	if response.StatusCode != 200 {
		return snapshot{}, refsUnavailable
	}
	const limit = 8 << 20
	b, e := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if e != nil {
		return snapshot{}, refsTemporary
	}
	if len(b) > limit {
		return snapshot{}, refsUnavailable
	}
	return advertised(b, secret)
}
func (q *request) repoState(project, id string) (object, error) {
	rows, e := q.rows("select r.*,c.nonce as current_nonce,c.status as credential_status,c.type as credential_type from repositories r join projects p on p.id=r.project_id left join credentials c on c.id=r.credential_id where r.project_id=? and r.id=? and r.archived_at is null and p.deleted_at is null", project, id)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "仓库不存在")
	}
	return rows[0], nil
}
func (q *request) checkoutAuth(r object) (string, string, error) {
	if r["credential_id"] == nil {
		return "", "", nil
	}
	if r["credential_status"] != "ACTIVE" || !slices.Contains([]string{"GIT_PASSWORD", "GIT_TOKEN", "USERNAME_PASSWORD"}, field(r, "credential_type")) {
		return "", "", refsUnavailable
	}
	var env secrets.Envelope
	if e := q.row("select ciphertext,nonce,auth_tag from credentials where id=? and nonce=? and status='ACTIVE'", r["credential_id"], r["current_nonce"]).Scan(&env.Ciphertext, &env.Nonce, &env.Tag); e != nil {
		return "", "", refsUnavailable
	}
	m, e := q.api.Vault.Open(env)
	if e != nil {
		return "", "", refsUnavailable
	}
	user, pass := m["username"], m["token"]
	if user == "" {
		user = "oauth2"
	}
	if pass == "" {
		pass = m["password"]
	}
	if pass == "" || strings.ContainsAny(user+pass, "\r\n\x00") {
		return "", "", refsUnavailable
	}
	return user, pass, nil
}
func (q *request) refreshRefs(project, id string, timeout time.Duration) (object, error) {
	ticket := uuid.NewString()
	raw, e := q.write(operator, false, func(q *request) (any, error) {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		r, e := q.repoState(project, id)
		if e != nil {
			return nil, e
		}
		_, e = q.exec("update repositories set branch_request_id=? where id=?", ticket, id)
		return r, e
	})
	if e != nil {
		return nil, e
	}
	before := raw.(object)
	user, secret, fetchErr := q.checkoutAuth(before)
	var result snapshot
	if fetchErr == nil {
		ctx, cancel := context.WithTimeout(q.Context(), timeout)
		result, fetchErr = getRefs(ctx, field(before, "clone_url"), user, secret)
		cancel()
	}
	raw, e = q.write(operator, false, func(q *request) (any, error) {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		r, e := q.repoState(project, id)
		if e != nil {
			return nil, e
		}
		if r["updated_at"] != before["updated_at"] || r["credential_id"] != before["credential_id"] || r["clone_url"] != before["clone_url"] {
			return nil, reject(409, "仓库配置已变化，请刷新")
		}
		if r["branch_request_id"] != ticket {
			// A concurrent import or refresh already owns the same binding. Its
			// result wins, while both callers keep the committed repository ID.
			return r, nil
		}
		t := now()
		if fetchErr != nil || r["current_nonce"] != before["current_nonce"] || r["credential_status"] != before["credential_status"] {
			_, e = q.exec("update repositories set branch_checked_at=?,branch_error=? where id=?", t, refsUnavailable.Error(), id)
		} else {
			result.Synced = t
			var def string
			if result.Default != nil {
				def = *result.Default
			}
			_, e = q.exec("update repositories set default_branch=?,branch_cache_json=?,branch_checked_at=?,branch_error=null where id=?", def, encode(result), t, id)
		}
		if e != nil {
			return nil, e
		}
		return q.repoState(project, id)
	})
	if e != nil {
		return nil, e
	}
	return raw.(object), nil
}
func cacheDto(row object) object {
	var s snapshot
	decoder := json.NewDecoder(bytes.NewBufferString(field(row, "branch_cache_json")))
	_ = decoder.Decode(&s)
	if s.Branches == nil {
		s.Branches = []ref{}
	}
	var synced any
	if s.Synced != 0 {
		synced = s.Synced
	}
	return object{"defaultBranch": s.Default, "branches": s.Branches, "tags": s.Tags, "syncedAt": synced, "checkedAt": row["branch_checked_at"], "error": row["branch_error"], "status": repoDto(row)["branchSyncStatus"]}
}
func (a *API) branchRoutes(r chi.Router) {
	const repos = "projects/{project}/repositories"
	a.direct(r, "POST", repos, 201, operator, a.manualRepository)
	a.direct(r, "PATCH", repos+"/{repo}", 200, operator, a.manualRepository)
	for _, name := range []string{"branches", "connection", "commits", "environment-files"} {
		a.route(r, "GET", repos+"/{repo}/"+name, 200, operator, a.liveRepository)
	}
	const base = repos + "/{repo}/branch-cache"
	a.route(r, "GET", base, 200, operator, func(q *request) (any, error) {
		row, e := q.repoState(chi.URLParam(q.Request, "project"), chi.URLParam(q.Request, "repo"))
		if e != nil {
			return nil, e
		}
		return cacheDto(row), nil
	})
	a.direct(r, "POST", base+"/refresh", 201, operator, func(q *request) (any, error) {
		row, e := q.refreshRefs(chi.URLParam(q.Request, "project"), chi.URLParam(q.Request, "repo"), 25*time.Second)
		if e != nil {
			return nil, e
		}
		return cacheDto(row), nil
	})
}

type importedRepo struct {
	row     object
	created bool
}

func (a *API) importAndRefresh(q *request) (any, error) {
	raw, e := q.write(operator, false, importRepos)
	if e != nil {
		return nil, e
	}
	rows := raw.([]importedRepo)
	out := make([]object, len(rows))
	errs := make([]error, len(rows))
	project := chi.URLParam(q.Request, "id")
	var group sync.WaitGroup
	for i, item := range rows {
		if !item.created {
			out[i] = repoDto(item.row)
			continue
		}
		if e := q.Context().Err(); e != nil {
			group.Wait()
			return nil, e
		}
		select {
		case a.refSlots <- struct{}{}:
		case <-q.Context().Done():
			group.Wait()
			return nil, q.Context().Err()
		}
		group.Go(func() {
			defer func() { <-a.refSlots }()
			child := *q
			row, e := child.refreshRefs(project, field(item.row, "id"), 5*time.Second)
			if e != nil {
				errs[i] = e
				return
			}
			out[i] = repoDto(row)
		})
	}
	group.Wait()
	return out, errors.Join(errs...)
}
