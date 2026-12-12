package control

import (
	"database/sql"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const systemProject = "00000000-0000-4f70-8000-000000000001"

func (a *API) favorites(r chi.Router) {
	for _, m := range []string{"PUT", "DELETE"} {
		a.route(r, m, "service-portal/favorites/{id}", 200, signed, func(q *request) (any, error) {
			id := chi.URLParam(q.Request, "id")
			if _, e := uuid.Parse(id); e != nil {
				return nil, reject(400, "无效服务 ID")
			}
			var e error
			add := q.Method == "PUT"
			if add {
				var found string
				e = q.row("insert into service_portal_favorites(user_id,service_id) select ?,s.id from services s join projects p on p.id=s.project_id where s.id=? and s.archived_at is null and s.slug<>'_veyops_artifacts' and p.deleted_at is null and p.id<>? on conflict(user_id,service_id) do update set service_id=excluded.service_id returning service_id", q.user.ID, id, systemProject).Scan(&found)
				if errors.Is(e, sql.ErrNoRows) {
					return nil, reject(404, "服务不存在或已归档")
				}
			} else {
				_, e = q.exec("delete from service_portal_favorites where user_id=? and service_id=?", q.user.ID, id)
			}
			if e != nil {
				return nil, e
			}
			return object{"favorite": add}, q.audit("service.favorite", "service", id, object{"favorite": add})
		})
	}
}
