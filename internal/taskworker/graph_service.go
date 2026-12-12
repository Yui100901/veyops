package taskworker

import (
	"context"
	"database/sql"
)

type graphServiceReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// A service on a simplified entry is a project association. It never grants
// a legacy deployment target or a release policy. Recheck each restricted
// artifact input before the worker can open a session.
func CheckGraphService(ctx context.Context, db graphServiceReader, project, service string, inputs []string) (slug, runtime string, err error) {
	if service == "" {
		return "", "", nil
	}
	err = db.QueryRowContext(ctx, `select s.slug,coalesce(s.runtime_name,p.slug||'.'||s.slug)
	from services s join projects p on p.id=s.project_id
	where s.project_id=$1 and s.id=$2 and s.archived_at is null and p.deleted_at is null`, project, service).Scan(&slug, &runtime)
	if err == sql.ErrNoRows {
		return "", "", ErrLease
	}
	if err != nil {
		return "", "", err
	}
	for _, id := range inputs {
		var allowed bool
		err = db.QueryRowContext(ctx, `select exists(select 1 from project_artifact_definitions d
			where d.project_id=$1 and d.id=$2 and
			(not exists(select 1 from project_artifact_definition_services a where a.artifact_definition_id=d.id)
			or exists(select 1 from project_artifact_definition_services a where a.artifact_definition_id=d.id and a.service_id=$3)))`, project, id, service).Scan(&allowed)
		if err != nil {
			return "", "", err
		}
		if !allowed {
			return "", "", ErrLease
		}
	}
	return slug, runtime, nil
}
