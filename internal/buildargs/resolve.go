// Package buildargs binds Docker ARG names to authorized project environment revisions.
package buildargs

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"

	"github.com/Yui100901/veyops/internal/store"
)

type Pin struct {
	Name     string `json:"name"`
	Set      string `json:"environmentSetId"`
	Key      string `json:"key"`
	Revision int64  `json:"revision"`
}
type Request struct {
	ProjectID   string
	Refs        []Pin
	Previous    []Pin
	Materialize bool
}
type Change struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}
type Result struct {
	Pins    []Pin             `json:"pins"`
	Changes []Change          `json:"changes"`
	Values  map[string]string `json:"values,omitempty"`
	Error   string            `json:"error,omitempty"`
	Status  int               `json:"status,omitempty"`
}

var validName = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]{0,127}$")

func Resolve(ctx context.Context, db *store.Store, req Request) (Result, error) {
	out := Result{Pins: []Pin{}, Changes: []Change{}}
	reject := func(status int, msg string) (Result, error) { return Result{Status: status, Error: msg}, nil }
	if len(req.Refs) > 32 {
		return reject(400, "Docker 构建参数过多")
	}
	previous := make(map[string]Pin, len(req.Previous))
	for _, p := range req.Previous {
		previous[p.Name] = p
	}
	seen := make(map[string]bool)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback()
	query := db.Bind(`select s.revision,v.is_secret,v.credential_id,
     case when v.is_secret=0 and v.credential_id is null then v.value_text else null end
     from project_environment_sets s join projects p on p.id=s.project_id
     join project_environment_set_variables v on v.environment_set_id=s.id
     where p.id=@project and p.deleted_at is null and s.archived_at is null and s.id=@set and v.key=@key`, "project", "set", "key")
	if req.Materialize {
		out.Values = make(map[string]string, len(req.Refs))
	}
	for _, ref := range req.Refs {
		if !validName.MatchString(ref.Name) || !validName.MatchString(ref.Key) {
			return reject(400, "Docker 构建参数名称无效")
		}
		if seen[ref.Name] {
			return reject(400, "Docker 构建参数名称不能重复")
		}
		seen[ref.Name] = true
		var rev int64
		var sensitive int
		var credential, value sql.NullString
		err := tx.QueryRowContext(ctx, query, req.ProjectID, ref.Set, ref.Key).Scan(&rev, &sensitive, &credential, &value)
		if errors.Is(err, sql.ErrNoRows) {
			return reject(409, "构建参数 "+ref.Name+" 的变量来源不存在或无权读取，请重新选择")
		}
		if err != nil {
			return Result{}, err
		}
		if sensitive != 0 || credential.Valid {
			return reject(409, "构建参数 "+ref.Name+" 引用敏感变量，不能通过 Docker ARG 传入")
		}
		if !value.Valid || strings.ContainsRune(value.String, 0) {
			return reject(409, "构建参数 "+ref.Name+" 的变量值无效，请核对来源")
		}
		if req.Materialize {
			if rev != ref.Revision {
				return reject(409, "构建参数来源已变化，请重新预览："+ref.Name)
			}
			out.Values[ref.Name] = value.String
		}
		ref.Revision = rev
		out.Pins = append(out.Pins, ref)
		if old, ok := previous[ref.Name]; !ok {
			out.Changes = append(out.Changes, Change{ref.Name, "ADDED"})
		} else if old != ref {
			out.Changes = append(out.Changes, Change{ref.Name, "CHANGED"})
		}
	}
	for _, old := range req.Previous {
		if !seen[old.Name] {
			out.Changes = append(out.Changes, Change{old.Name, "REMOVED"})
		}
	}
	return out, nil
}
