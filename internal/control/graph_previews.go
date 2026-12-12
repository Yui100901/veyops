package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

var flowPath = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")
var planHash = regexp.MustCompile("^[0-9a-f]{64}$")

type graphTargetResult struct {
	index   int
	preview object
	err     error
}
type previewJob struct {
	native        *nativeGraphBatch
	q             *request
	ids           []string
	path          string
	targetTimeout time.Duration
	version       int64
}

func (q *request) preparePreview() (previewJob, error) {
	if q.api.SharedGraph == nil {
		return q.prepareNativeBatch()
	}
	flow := chi.URLParam(q.Request, "flow")
	var j previewJob
	if !flowPath.MatchString(flow) {
		return j, reject(400, "无效的执行流 ID")
	}
	selected, body, e := q.selectedGraphFlow()
	if e != nil {
		return j, e
	}
	ctx, cancel := context.WithTimeout(q.Context(), 15*time.Second)
	defer cancel()
	path := "flows/" + flow + "/_preview-targets"
	r, e := q.graphCall(ctx, path, q.raw)
	if e != nil {
		return j, e
	}
	raw := items(r["serverIds"])
	if len(raw) == 0 || len(raw) > 100 {
		return j, reject(400, "请选择 1 至 100 台执行服务器")
	}
	ids := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, v := range raw {
		id, _ := v.(string)
		if _, e := uuid.Parse(id); e != nil || seen[id] {
			return j, reject(400, "执行服务器清单无效")
		}
		seen[id] = true
		ids = append(ids, id)
	}
	slices.Sort(ids)
	if selected != nil && !slices.Equal(ids, frozenServerIDs(selected, body)) {
		return j, reject(409, "执行目标已变化，请重新预览")
	}
	batch := field(r, "batchId")
	if _, err := uuid.Parse(batch); err != nil {
		return j, reject(502, "无效的预览批次")
	}
	return previewJob{q: q, ids: ids, path: path + "/" + batch, targetTimeout: 20 * time.Second, version: int64(body["version"].(float64))}, nil
}

// Emit only on the collector goroutine. The result and its digest always follow
// server ID order, independent of the order in which targets finish.
func (j previewJob) run(progress func(object)) (object, error) {
	ctx, cancel := context.WithCancel(j.q.Context())
	defer cancel()
	const concurrency = 4
	jobs := make(chan int, len(j.ids))
	done := make(chan graphTargetResult, len(j.ids))
	for i := range j.ids {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	for range min(concurrency, len(j.ids)) {
		wg.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				child, stop := context.WithTimeout(ctx, j.targetTimeout)
				var r object
				var e error
				if j.native != nil {
					probe := *j.q
					probe.Request = probe.Request.WithContext(child)
					r, e = j.native.preview(&probe, i)
				} else {
					r, e = j.q.graphCall(child, j.path+"/"+j.ids[i], []byte("{}"))
				}
				if errors.Is(e, context.DeadlineExceeded) {
					e = reject(504, "目标服务器预览超时")
				}
				stop()
				if e == nil && !planHash.MatchString(field(r, "configurationHash")) {
					e = reject(502, "无效的服务器配置摘要")
				}
				done <- graphTargetResult{i, r, e}
			}
		})
	}
	go func() { wg.Wait(); close(done) }()
	targets := make([]object, len(j.ids))
	failures := make([]object, len(j.ids))
	codes := make([]int, len(j.ids))
	hashes := make([][2]string, len(j.ids))
	completed := 0
	if progress != nil {
		progress(object{"type": "progress", "completed": 0, "total": len(j.ids)})
	}
	for result := range done {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		i := result.index
		id := j.ids[i]
		completed++
		event := object{"type": "progress", "completed": completed, "total": len(j.ids), "serverId": id}
		if result.err != nil {
			var p *problem
			if !errors.As(result.err, &p) {
				p = &problem{status: 502, message: "服务器核验失败"}
			}
			failure := object{"serverId": id, "message": p.message}
			if p.planIssue != nil {
				failure["planIssue"] = p.planIssue
			}
			failures[i] = failure
			codes[i] = p.status
			event["failure"] = failure
		} else {
			targets[i] = object{"serverId": id, "preview": result.preview}
			hashes[i] = [2]string{id, field(result.preview, "configurationHash")}
		}
		if progress != nil {
			progress(event)
		}
	}
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	var first int
	for i, f := range failures {
		if f != nil {
			first = codes[i]
			break
		}
	}
	if first != 0 {
		failed := slices.DeleteFunc(failures, func(x object) bool { return x == nil })
		passed := slices.DeleteFunc(targets, func(x object) bool { return x == nil })
		return nil, &problem{status: first, message: field(failed[0], "message"), planIssue: obj(failed[0]["planIssue"]), details: object{"targetFailures": failed, "targets": passed}}
	}
	return object{"configurationHash": batchDigest(hashes), "targets": targets}, nil
}
func batchDigest(hashes [][2]string) string {
	b, _ := json.Marshal(hashes)
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
func (j previewJob) serve(w http.ResponseWriter) {
	ctx, cancel := context.WithCancel(j.q.Context())
	defer cancel()
	q := *j.q
	q.Request = q.Request.WithContext(ctx)
	j.q = &q
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("X-Accel-Buffering", "no")
	enc := json.NewEncoder(w)
	rc := http.NewResponseController(w)
	send := func(o object) {
		if ctx.Err() != nil {
			return
		}
		// Target calls can finish after a session is revoked or a publication
		// retired. Recheck before sending progress, diagnostics or results.
		var visible bool
		// authorize refreshes the actor. Keep the request copied by the
		// concurrent target probes immutable.
		check := q
		if check.authorize(operator, false) != nil || check.user.ID != q.user.ID {
			cancel()
			return
		}
		err := q.row(`select exists(select 1 from execution_graph_versions v
			join execution_graphs g on g.id=v.graph_id join projects p on p.id=g.project_id
			where p.id=? and p.id<>? and p.deleted_at is null and v.version=?
			and v.retired_at is null and v.operation_plan_version_id is null)`, q.graphProject(), systemProject, j.version).Scan(&visible)
		if err != nil || !visible {
			cancel()
			return
		}
		_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if enc.Encode(o) != nil || rc.Flush() != nil {
			cancel()
		}
		_ = rc.SetWriteDeadline(time.Time{})
	}
	data, e := j.run(send)
	if e != nil {
		var p *problem
		if errors.As(e, &p) {
			send(object{"type": "error", "status": p.status, "message": p.message, "failures": p.details["targetFailures"], "targets": p.details["targets"], "planIssue": p.planIssue})
		}
		return
	}
	send(object{"type": "result", "data": data})
}
func (a *API) graphPreviewRoutes(r chi.Router) {
	a.splitPreviewRoutes(r)
	for _, stream := range []bool{false, true} {
		p := graphPrefix + "/flows/{flow}/preview-targets"
		if stream {
			p += "/stream"
		}
		a.direct(r, "POST", p, 201, operator, func(q *request) (any, error) {
			j, e := q.preparePreview()
			if e != nil {
				return nil, e
			}
			if stream {
				return j, nil
			}
			return j.run(nil)
		})
	}
}
