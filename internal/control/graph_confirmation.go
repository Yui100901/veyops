package control

import (
	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/go-chi/chi/v5"
)

func (q *request) confirmGraphRun() (any, error) {
	project, id, err := graphCommandIDs(q)
	if err != nil {
		return nil, err
	}
	body, err := q.body("decision", "expectedScopeHash", "reason")
	if err != nil {
		return nil, err
	}
	runner := graphadvance.New(q.api.Database)
	runner.Guard = q.graphCommandGuard(operator)
	runner.HasModule = q.api.Plan.Has
	runner.Resource = q.api.RunResource
	runner.Wake = q.api.graphRunner().Wake
	node := chi.URLParam(q.Request, "node")
	if err = graphCommandError(runner.Confirm(q.Context(), q.user.ID, project, id, node, field(body, "decision"), field(body, "expectedScopeHash"), field(body, "reason"))); err != nil {
		return nil, err
	}
	return readSnapshot(operator, (*request).readGraphRun)(q)
}
