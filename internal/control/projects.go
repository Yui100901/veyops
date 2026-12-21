package control

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

//go:embed minimal_project.json
var minimalProjectTemplate string
var templateUUID = regexp.MustCompile(`@uuid([0-9]+):([0-9]+)@`)

func initialGraph() string {
	ids := map[string]string{}
	return templateUUID.ReplaceAllStringFunc(minimalProjectTemplate, func(token string) string {
		parts := templateUUID.FindStringSubmatch(token)
		id := ids[parts[1]]
		if id == "" {
			id = uuid.NewString()
			ids[parts[1]] = id
		}
		n, _ := strconv.Atoi(parts[2])
		return id[:n]
	})
}

func (a *API) projectWrites(r chi.Router) {
	a.direct(r, "POST", "projects", 201, operator, createProject)
	a.route(r, "PATCH", "projects/{project}", 200, operator, func(q *request) (any, error) {
		id := chi.URLParam(q.Request, "project")
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		if err := q.project(id); err != nil {
			return nil, err
		}
		o, err := q.body("name", "slug", "description", "tags")
		if err != nil {
			return nil, err
		}
		if err = q.writeProject(id, o, false); err != nil {
			return nil, err
		}
		return q.projectView(id)
	})
	a.route(r, "DELETE", "projects/{project}", 200, operator, func(q *request) (any, error) {
		id := chi.URLParam(q.Request, "project")
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		if err := q.project(id); err != nil {
			return nil, err
		}
		t := now()
		if _, err := q.exec("update projects set deleted_at=?,updated_at=? where id=?", t, t, id); err != nil {
			return nil, err
		}
		return success(), q.audit("project.delete", "project", id, nil)
	})
}

func (q *request) writeProject(id string, o object, create bool) error {
	name, slug := field(o, "name"), field(o, "slug")
	desc, ok := o["description"].(string)
	if !validText(name, 1, 100) || !resourceSlug.MatchString(slug) || slug == "veyops-operation-system" || (!ok && o["description"] != nil) || !validText(desc, 0, 2000) {
		return reject(400, "请输入有效的项目名称、标识及描述")
	}
	tags := []string{}
	if v := o["tags"]; v != nil {
		if err := json.Unmarshal([]byte(encode(v)), &tags); err != nil || len(tags) > 20 {
			return reject(400, "项目标签无效")
		}
	}
	var used bool
	if err := q.row("select exists(select 1 from projects where slug=? and id<>?)", slug, id).Scan(&used); err != nil {
		return err
	}
	if used {
		return reject(409, "项目标识已存在")
	}
	t := now()
	if create {
		if _, err := q.exec("insert into projects(id,name,slug,description,tags_json,status,created_by,created_at,updated_at) values(?,?,?,?,?,'ACTIVE',?,?,?)", id, name, slug, desc, encode(tags), q.user.ID, t, t); err != nil {
			return err
		}
		draft := initialGraph()
		if v, ok := o["initialCanvas"]; ok {
			if v != "EMPTY" {
				return reject(400, "新项目可选择空白画布，或省略此项以保留初始示例")
			}
			draft = `{"canvas":{"model":"FLOW_V2","nodes":[],"edges":[],"templates":[],"endpoints":[]},"flows":[]}`
		}
		if _, err := q.exec("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,?,?,?)", id, id, draft, t, t); err != nil {
			return err
		}
		return q.audit("project.create", "project", id, nil)
	}
	if _, err := q.exec("update projects set name=?,slug=?,description=?,tags_json=?,updated_at=? where id=?", name, slug, desc, encode(tags), t, id); err != nil {
		return err
	}
	return q.audit("project.update", "project", id, nil)
}

func initialRows(o object, key, label string, allowed []string, save func(object) error) error {
	raw, exists := o[key]
	if !exists {
		return nil
	}
	rows, ok := raw.([]any)
	if !ok || len(rows) > 20 {
		return reject(400, label+"最多允许 20 项")
	}
	for i, v := range rows {
		row, ok := v.(map[string]any)
		if !ok {
			return reject(400, label+"格式无效")
		}
		for k := range row {
			if !slices.Contains(allowed, k) {
				return reject(400, fmt.Sprintf("%s[%d].%s 无效", key, i, k))
			}
		}
		if err := save(row); err != nil {
			var p *problem
			if !errors.As(err, &p) {
				return err
			}
			if fields, ok := p.details["fieldErrors"].([]object); ok {
				for _, f := range fields {
					if path, ok := f["path"].([]any); ok {
						f["path"] = append([]any{key, i}, path...)
					}
				}
			}
			return &problem{status: p.status, message: fmt.Sprintf("第 %d 项%s · %s", i+1, label, p.message), details: p.details}
		}
	}
	return nil
}

func createProject(q *request) (any, error) {
	id := uuid.NewString()
	var repos []string
	_, err := q.write(operator, false, func(q *request) (any, error) {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		o, err := q.body("name", "slug", "description", "tags", "repositories", "services", "environmentSets", "artifactDefinitions", "initialCanvas")
		if err != nil {
			return nil, err
		}
		if err = q.writeProject(id, o, true); err != nil {
			return nil, err
		}
		err = initialRows(o, "repositories", "仓库", strings.Fields("name cloneUrl credentialId description defaultBranch provider"), func(row object) error {
			repo, e := q.saveRepository(id, "", row, false)
			if e == nil {
				repos = append(repos, field(repo, "id"))
			}
			return e
		})
		if err != nil {
			return nil, err
		}
		bySlug := map[string]string{}
		err = initialRows(o, "services", "服务", strings.Fields("name slug serviceType description logCollection addresses"), func(row object) error {
			if raw, ok := row["addresses"]; ok {
				ls, ok := raw.([]any)
				if !ok {
					return reject(400, "服务地址无效")
				}
				for _, v := range ls {
					a, ok := v.(map[string]any)
					if !ok || len(a) != 2 || field(a, "name") == "" || field(a, "url") == "" {
						return reject(400, "请输入地址名称与链接")
					}
				}
			}
			svc, e := q.saveProjectService(id, "", row)
			if e == nil {
				bySlug[field(svc, "slug")] = field(svc, "id")
			}
			return e
		})
		if err != nil {
			return nil, err
		}
		err = initialRows(o, "artifactDefinitions", "产物", strings.Fields("name slug kind description relativePath serviceSlugs"), func(row object) error { return q.initialArtifact(id, row, bySlug) })
		if err != nil {
			return nil, err
		}
		err = initialRows(o, "environmentSets", "变量集合", strings.Fields("name description variables"), func(row object) error { _, e := q.saveSet(id, "", row); return e })
		return nil, err
	})
	if err != nil {
		return nil, err
	}
	// Discovery follows the commit. An unreachable remote does not undo project creation.
	var jobs sync.WaitGroup
	for _, repo := range repos {
		select {
		case q.api.refSlots <- struct{}{}:
		case <-q.Context().Done():
			jobs.Wait()
			return nil, q.Context().Err()
		}
		jobs.Go(func() {
			defer func() { <-q.api.refSlots }()
			child := *q
			_, _ = child.refreshRefs(id, repo, 5*time.Second)
		})
	}
	jobs.Wait()
	if err = q.authorize(operator, false); err != nil {
		return nil, err
	}
	return q.projectView(id)
}
