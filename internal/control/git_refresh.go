package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var failedSync = errors.New("仓库同步未完成，请核对来源后重试")
var deniedSync = errors.New("凭据失效或账号无权列出仓库")
var relation = regexp.MustCompile(`(?i);\s*rel\s*=\s*(?:"([^"]+)"|([^;,\s]+))`)
var linkTarget = regexp.MustCompile(`<[^>]*>`)

func (a *API) refresh(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	ticket := uuid.NewString()
	result, e := q.write(admin, false, func(q *request) (any, error) {
		var ok string
		if e := q.row("update git_sources set state='SYNCING',sync_id=?,started_at=? where id=? and enabled=1 and (sync_id is null or started_at<?) returning id", ticket, now(), id, now()-150000).Scan(&ok); errors.Is(e, sql.ErrNoRows) {
			return nil, reject(409, "来源不存在、已停用或正在同步")
		} else if e != nil {
			return nil, e
		}
		return q.source(id)
	})
	if e != nil {
		return nil, e
	}
	source := result.(object)
	token := ""
	if source["credential_id"] != nil {
		var enc secrets.Envelope
		e = q.row("select ciphertext,nonce,auth_tag from credentials where id=? and type='GIT_TOKEN' and status='ACTIVE' and nonce=?", source["credential_id"], source["nonce"]).Scan(&enc.Ciphertext, &enc.Nonce, &enc.Tag)
		if e == nil {
			m, err := a.Vault.Open(enc)
			if err == nil {
				token = m["token"]
			}
		}
		if token == "" {
			e = deniedSync
		}
	}
	var summaries map[string]object
	if e == nil {
		summaries, e = discover(q.Context(), source, token)
	}
	if e == nil {
		result, e = q.write(admin, false, func(q *request) (any, error) {
			if e := q.graphLock(); e != nil {
				return nil, e
			}
			current, e := q.source(id)
			if e != nil {
				return nil, e
			}
			if current["sync_id"] != ticket {
				return nil, reject(409, "来源配置已变化，请重新同步")
			}
			if current["nonce"] != source["nonce"] || source["credential_id"] != nil && current["credential_status"] != "ACTIVE" {
				return nil, deniedSync
			}
			if _, e = q.exec("update git_sources set state='READY',sync_id=null,cache_nonce=?,last_success=? where id=?", source["nonce"], now(), id); e != nil {
				return nil, e
			}
			if _, e = q.exec("delete from git_source_repos where source_id=?", id); e != nil {
				return nil, e
			}
			for _, r := range summaries {
				if _, e = q.exec("insert into git_source_repos(source_id,remote_id,owner,full_path,name,description,web_url,clone_url,default_branch,visibility,archived) values(?,?,?,?,?,?,?,?,?,?,?)", id, r["remote_id"], r["owner"], r["full_path"], r["name"], r["description"], r["web_url"], r["clone_url"], r["default_branch"], r["visibility"], r["archived"]); e != nil {
					return nil, e
				}
			}
			return object{"count": len(summaries)}, q.audit("git.source.refresh", "gitSource", id, object{"count": len(summaries)})
		})
	}
	if e != nil {
		state := "PARTIAL"
		msg := failedSync.Error()
		if errors.Is(e, deniedSync) {
			state = "DENIED"
			msg = deniedSync.Error()
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(q.Context()), 3*time.Second)
		defer cancel()
		if _, err := a.Database.ExecContext(ctx, q.bind("update git_sources set state=?,sync_id=null where id=? and sync_id=?"), state, id, ticket); err != nil {
			return nil, err
		}
		var p *problem
		if errors.As(e, &p) {
			return nil, p
		}
		return nil, reject(409, msg)
	}
	return result, nil
}
func discover(parent context.Context, source object, token string) (map[string]object, error) {
	ctx, cancel := context.WithTimeout(parent, 120*time.Second)
	defer cancel()
	instance := field(source, "instance")
	provider := field(source, "provider")
	account := field(source, "account")
	lab := provider == "GITLAB"
	root := instance + "/api/v1"
	current := "/user/repos"
	suffix := "/repos"
	if lab {
		root = instance + "/api/v4"
		current = "/projects"
		suffix = "/projects"
	} else if provider == "GITHUB" {
		root = instance + "/api/v3"
		if instance == "https://github.com" {
			root = "https://api.github.com"
		}
	}
	paths := []string{current}
	if account != "" {
		paths = []string{"/users/" + url.PathEscape(account) + suffix}
		if token != "" {
			paths = append(paths, current)
		}
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	result := map[string]object{}
	for _, path := range paths {
		seen := map[string]bool{}
		for page := 1; ; page++ {
			if page > 1000 {
				return nil, failedSync
			}
			u, e := url.Parse(root + path)
			if e != nil {
				return nil, failedSync
			}
			params := u.Query()
			params.Set("page", strconv.Itoa(page))
			size := "per_page"
			if provider == "GITEA" {
				size = "limit"
			}
			params.Set(size, "100")
			if lab {
				params.Set("order_by", "id")
				params.Set("sort", "asc")
				if path == current {
					params.Set("membership", "true")
				}
			}
			u.RawQuery = params.Encode()
			req, e := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
			if e != nil {
				return nil, failedSync
			}
			req.Header.Set("Accept", "application/json")
			if token != "" {
				switch provider {
				case "GITLAB":
					req.Header.Set("PRIVATE-TOKEN", token)
				case "GITEA":
					req.Header.Set("Authorization", "token "+token)
				default:
					req.Header.Set("Authorization", "Bearer "+token)
				}
			}
			resp, e := client.Do(req)
			if e != nil {
				return nil, failedSync
			}
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				resp.Body.Close()
				if (resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 404) && resp.Header.Get("X-RateLimit-Remaining") != "0" && resp.Header.Get("Retry-After") == "" {
					return nil, deniedSync
				}
				return nil, failedSync
			}
			b, e := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
			resp.Body.Close()
			if e != nil || len(b) > 8<<20 {
				return nil, failedSync
			}
			var items []object
			dec := json.NewDecoder(strings.NewReader(string(b)))
			dec.UseNumber()
			if dec.Decode(&items) != nil || items == nil || dec.Decode(new(any)) != io.EOF {
				return nil, failedSync
			}
			more := strings.TrimSpace(resp.Header.Get("X-Next-Page")) != ""
			_, hasNext := resp.Header["X-Next-Page"]
			last := hasNext && !more
			for _, m := range relation.FindAllStringSubmatch(linkTarget.ReplaceAllString(resp.Header.Get("Link"), ""), -1) {
				for _, rel := range strings.Fields(strings.ToLower(m[1] + m[2])) {
					if rel == "next" {
						more = true
					}
					if rel == "prev" || rel == "first" {
						last = true
					}
				}
			}
			if len(items) == 0 {
				if more {
					return nil, failedSync
				}
				break
			}
			advanced := false
			for _, item := range items {
				r, e := summary(item, lab, instance)
				if e != nil {
					return nil, e
				}
				id := field(r, "remote_id")
				if !seen[id] {
					advanced = true
				}
				seen[id] = true
				if len(seen) > 50000 {
					return nil, failedSync
				}
				if account != "" && !strings.EqualFold(account, field(r, "owner")) {
					continue
				}
				if token != "" {
					for _, v := range r {
						if s, ok := v.(string); ok && strings.Contains(s, token) {
							return nil, failedSync
						}
					}
				}
				result[id] = r
				if len(result) > 50000 {
					return nil, failedSync
				}
			}
			if !advanced {
				return nil, failedSync
			}
			if !more && last {
				break
			}
		}
	}
	return result, nil
}
func summary(o object, lab bool, instance string) (object, error) {
	name := field(o, "name")
	path := field(o, "full_name")
	clone := field(o, "clone_url")
	if lab {
		path = field(o, "path_with_namespace")
		clone = field(o, "http_url_to_repo")
	}
	web := field(o, "web_url")
	if web == "" {
		web = field(o, "html_url")
	}
	i := strings.LastIndex(path, "/")
	if i < 1 || i == len(path)-1 || !validText(path, 1, 1024) || strings.TrimSpace(name) == "" || !validText(name, 1, 255) {
		return nil, failedSync
	}
	id := fmt.Sprint(o["id"])
	if !remoteID.MatchString(id) {
		return nil, failedSync
	}
	if n, ok := o["id"].(json.Number); ok {
		v, e := n.Int64()
		if e != nil || v <= 0 || v > 9007199254740991 {
			return nil, failedSync
		}
	}
	base, _ := url.Parse(instance)
	urls := []string{web, clone}
	for i, s := range urls {
		if len(s) > 2048 {
			return nil, failedSync
		}
		normalized, e := repoURL(s)
		if e != nil {
			return nil, failedSync
		}
		u, _ := url.Parse(normalized)
		if u.Scheme != base.Scheme || u.Host != base.Host {
			return nil, failedSync
		}
		urls[i] = normalized
	}
	visibility := field(o, "visibility")
	if visibility == "" {
		if o["internal"] == true {
			visibility = "internal"
		} else if o["private"] == false {
			visibility = "public"
		}
	}
	if visibility != "internal" && visibility != "public" {
		visibility = "private"
	}
	description := []rune(field(o, "description"))
	var branch any
	if s := field(o, "default_branch"); s != "" && o["empty"] != true && o["empty_repo"] != true {
		if !validText(s, 1, 255) {
			return nil, failedSync
		}
		branch = s
	}
	return object{"remote_id": id, "name": name, "owner": path[:i], "full_path": path, "web_url": urls[0], "clone_url": urls[1], "description": string(description[:min(len(description), 2000)]), "default_branch": branch, "visibility": visibility, "archived": flag(o["archived"] == true)}, nil
}
