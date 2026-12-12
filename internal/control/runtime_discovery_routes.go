package control

import "github.com/go-chi/chi/v5"

func (a *API) discoveryRoutes(r chi.Router) {
	a.route(r, "GET", "service-monitors/{id}/discovery", 200, signed, (*request).discoveryIssues)
	a.route(r, "POST", "service-monitors/{id}/discovery/{serverId}/retry", 201, operator, (*request).retryDiscovery)
}

const activeDiscoveryService = "select s.id from services s join projects p on p.id=s.project_id where s.archived_at is null and p.deleted_at is null and s.id=?"

func (q *request) discoveryIssues() (any, error) {
	service, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	return q.rows(`select d.server_id as "serverId",h.name as "serverName",d.last_error as message,d.next_at as "nextAt"
		from service_runtime_discovery d join servers h on h.id=d.server_id
		where d.service_id in (`+activeDiscoveryService+`) and d.suppressed=0 and d.last_error is not null
		order by h.name,h.id`, service)
}

func (q *request) retryDiscovery() (any, error) {
	service, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	host, err := resourceParam(q, "serverId")
	if err != nil {
		return nil, err
	}
	result, err := q.exec(`update service_runtime_discovery set revision=revision+1,next_at=?,attempts=0,last_error=null
		where service_id in (`+activeDiscoveryService+`) and server_id=? and suppressed=0 and last_error is not null`, now(), service, host)
	if err != nil {
		return nil, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if count == 0 {
		return nil, reject(404, "未找到待重试的接入记录")
	}
	return object{"queued": true}, nil
}
