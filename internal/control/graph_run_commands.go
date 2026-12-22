package control

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/Yui100901/veyops/internal/rundecision"
	"github.com/go-chi/chi/v5"
)

// Never advance a shared database from both execution owners. In mixed mode
// the original runner owns all starts, approvals and cancellation cascades.
func (a *API) graphRunCommandRoutes(r chi.Router) {
	register := func(path string, role policy, native action) {
		a.direct(r, "POST", graphPrefix+path, 201, role, func(q *request) (any, error) {
			if a.SharedGraph != nil {
				return graphInvocation{q.raw}, nil
			}
			return native(q)
		})
	}
	register("/flows/{flow}/run", operator, (*request).startGraphRun)
	register("/flows/{flow}/run-defaults", operator, (*request).startGraphDefaults)
	register("/flows/{flow}/run-targets", operator, (*request).runGraphBatch)
	register("/batches/{batch}/members/{run}/preview-retry", operator, (*request).previewGraphRetry)
	register("/batches/{batch}/members/{run}/retry", operator, (*request).retryGraphMember)
	register("/runs/{run}/cancel", operator, (*request).cancelGraphRun)
	register("/runs/{run}/nodes/{node}/decision", admin, (*request).decideGraphRun)
	register("/runs/{run}/nodes/{node}/confirm", operator, (*request).confirmGraphRun)
}

func (a *API) graphRunner() *graphadvance.Runner {
	if a.GraphRunner != nil {
		return a.GraphRunner
	}
	r := graphadvance.New(a.Database)
	r.HasModule = a.Plan.Has
	r.Resource = a.RunResource
	return r
}

// A session can expire or be revoked while the HTTP body is arriving.
// Bind a fresh guard to this request only. Never attach a user's session
// to the shared background runner or copy its scan lock.
func (q *request) graphCommandGuard(role policy) func(context.Context, *sql.Tx) error {
	owner := q.api.graphRunner().Guard
	return func(ctx context.Context, tx *sql.Tx) error {
		check := *q
		check.tx = tx
		if err := check.authorize(role, true); err != nil {
			return err
		}
		if check.user.ID != q.user.ID {
			return reject(401, "登录已过期，请重新登录")
		}
		if owner != nil {
			return owner(ctx, tx)
		}
		return nil
	}
}

func graphCommandIDs(q *request) (string, string, error) {
	project, e := resourceParam(q, "project")
	if e != nil {
		return "", "", e
	}
	run, e := resourceParam(q, "run")
	return project, run, e
}

func graphCommandError(code int, message string, err error) error {
	if errors.Is(err, graphadvance.ErrUnsupported) {
		return reject(409, "此执行流包含尚未移交的操作，请由原执行服务处理")
	}
	if err != nil {
		return err
	}
	if code >= 400 {
		return reject(code, message)
	}
	return nil
}

func (q *request) cancelGraphRun() (any, error) {
	project, run, err := graphCommandIDs(q)
	if err != nil {
		return nil, err
	}
	runner := q.api.graphRunner()
	result, err := rundecision.ApplyGuarded(q.Context(), q.api.Database, rundecision.Request{
		Operation: "cancel-flow", Project: project, ID: run, Actor: q.user.ID,
	}, func(ctx context.Context, tx *sql.Tx) error {
		if err := q.graphCommandGuard(operator)(ctx, tx); err != nil {
			return err
		}
		return graphCommandError(runner.CheckCancelTx(ctx, tx, project, run))
	})
	if err = graphCommandError(result.Code, result.Message, err); err != nil {
		return nil, err
	}
	// The cancellation intent is durable. A restart or a lost HTTP response
	// between these advances is recovered on the next worker scan.
	for _, id := range result.Runs {
		if err = runner.Advance(q.Context(), id); err != nil {
			return nil, graphCommandError(0, "", err)
		}
	}
	return readSnapshot(operator, (*request).readGraphRun)(q)
}

func (q *request) decideGraphRun() (any, error) {
	project, run, err := graphCommandIDs(q)
	if err != nil {
		return nil, err
	}
	body, err := q.body("decision", "expectedScopeHash")
	if err != nil {
		return nil, err
	}
	decision, hash := field(body, "decision"), field(body, "expectedScopeHash")
	if decision != "APPROVE" && decision != "REJECT" {
		return nil, reject(400, "无效的审批决定")
	}
	if body["expectedScopeHash"] != nil && !planHash.MatchString(hash) {
		return nil, reject(400, "审批范围摘要无效")
	}
	node := chi.URLParam(q.Request, "node")
	runner := graphadvance.New(q.api.Database)
	runner.Guard = q.graphCommandGuard(admin)
	runner.HasModule = q.api.Plan.Has
	runner.Resource = q.api.RunResource
	runner.Wake = q.api.graphRunner().Wake
	if err := graphCommandError(runner.Decide(q.Context(), q.user.ID, project, run, node, decision, hash)); err != nil {
		return nil, err
	}
	return readSnapshot(admin, (*request).readGraphRun)(q)
}
