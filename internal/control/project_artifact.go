package control

import (
	"encoding/json"
	"github.com/google/uuid"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var artifactSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,254}$`)
var imagePart = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$`)
var imageHost = regexp.MustCompile(`^[a-z0-9]+(?:[.-][a-z0-9]+)*(?::[0-9]{1,5})?$`)
var drivePath = regexp.MustCompile(`^[A-Za-z]:`)

type definitionSpec struct {
	name, slug, kind, desc string
	relative               any
}

func definitionFields(o object) (definitionSpec, error) {
	kind := field(o, "kind")
	name := strings.TrimSpace(field(o, "name"))
	slug := strings.TrimSpace(field(o, "slug"))
	desc, ok := o["description"].(string)
	if name == "" || !validText(name, 1, 255) || strings.ContainsFunc(field(o, "name"), unicode.IsControl) || !validText(desc, 0, 1000) || !ok && o["description"] != nil {
		return definitionSpec{}, reject(400, "产物名称或描述无效")
	}
	var relative any
	switch kind {
	case "FILE", "DIRECTORY":
		if !artifactSlug.MatchString(slug) {
			return definitionSpec{}, reject(400, "产物标识无效")
		}
		dir, has := o["relativePath"].(string)
		if !has && o["relativePath"] != nil {
			return definitionSpec{}, reject(400, "请输入工作区相对路径")
		}
		if !has && kind == "DIRECTORY" {
			dir = "."
		}
		if strings.ContainsFunc(dir, unicode.IsControl) {
			return definitionSpec{}, reject(400, "工作区路径无效")
		}
		dir = strings.TrimSpace(dir)
		if !validText(dir, 1, 1024) || path.IsAbs(dir) || drivePath.MatchString(dir) || strings.Contains(dir, "\\") {
			return definitionSpec{}, reject(400, "请输入工作区相对路径")
		}
		for _, v := range strings.Split(dir, "/") {
			if slices.Contains([]string{"..", ".git", ".veyops", ".env"}, v) || strings.HasPrefix(v, ".env.") {
				return definitionSpec{}, reject(400, "不能登记该路径")
			}
		}
		dir = path.Clean(dir)
		if kind == "FILE" && dir == "." {
			return definitionSpec{}, reject(400, "请选择工作区内的文件")
		}
		relative = dir
	case "DOCKER_IMAGE":
		if o["relativePath"] != nil {
			return definitionSpec{}, reject(400, "镜像不使用工作区路径")
		}
		slug = strings.ToLower(slug)
		parts := strings.Split(slug, "/")
		if len(slug) > 255 {
			return definitionSpec{}, reject(400, "镜像仓库名过长")
		}
		for i, v := range parts {
			if !imagePart.MatchString(v) && !(i == 0 && len(parts) > 1 && imageHost.MatchString(v)) {
				return definitionSpec{}, reject(400, "镜像仓库名无效")
			}
		}
	default:
		return definitionSpec{}, reject(400, "产物类型无效")
	}
	return definitionSpec{name, slug, kind, strings.TrimSpace(desc), relative}, nil
}
func (q *request) initialArtifact(project string, o object, bySlug map[string]string) error {
	serviceIDs := []string{}
	if raw, ok := o["serviceSlugs"]; ok {
		var slugs []string
		if json.Unmarshal([]byte(encode(raw)), &slugs) != nil || slugs == nil || len(slugs) > 20 || len(slugs) != len(distinct(slugs)) {
			return reject(400, "关联服务无效")
		}
		for _, s := range slugs {
			if bySlug[s] == "" {
				return reject(400, "请选择本次创建的服务")
			}
			serviceIDs = append(serviceIDs, bySlug[s])
		}
	}
	return q.insertDefinition(project, uuid.NewString(), o, serviceIDs)
}
func (q *request) insertDefinition(project, id string, o object, serviceIDs []string) error {
	spec, e := definitionFields(o)
	if e != nil {
		return e
	}
	name, slug, kind, desc, relative := spec.name, spec.slug, spec.kind, spec.desc, spec.relative
	t := now()
	result, err := q.exec("insert into project_artifact_definitions(id,project_id,name,slug,kind,relative_path,description,created_at,updated_at) values(?,?,?,?,?,?,?,?,?) on conflict(project_id,slug) do nothing", id, project, name, slug, kind, relative, strings.TrimSpace(desc), t, t)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return reject(409, "当前项目已有此产物标识")
	}
	for _, s := range serviceIDs {
		if _, err = q.exec("insert into project_artifact_definition_services(artifact_definition_id,service_id) values(?,?)", id, s); err != nil {
			return err
		}
	}
	return q.audit("artifact_definition.create", "artifact_definition", id, object{"projectId": project, "name": name, "slug": slug, "kind": kind, "relativePath": relative, "serviceIds": serviceIDs})
}
