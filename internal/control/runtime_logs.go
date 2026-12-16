package control

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/singleflight"
)

func (a *API) runtimeLogRoutes(r chi.Router) {
	tails := &runtimeLogCache{}
	tails.identities.slots = make(chan struct{}, 64)
	tails.samples.slots = make(chan struct{}, 64)
	rand.Read(tails.key[:])
	a.direct(r, "GET", "servers/{id}/runtime-services/logs", 200, signed, tails.tail)
}

type runtimeLogIdentity struct {
	Kind, ID, Name, Engine, Runtime, Project, Service, Driver string
	Recreation                                                string
	TTY                                                       bool
	Invocation, JournalState, State                           string
}

type runtimeLogSample struct {
	scope, cursor string
	at            int64
	lines         []string
	size          int
}

// Only share lookups while they are in flight. A cancelled HTTP request
// shouldn't abort a lookup other viewers are still waiting for.
type runtimeLogGroup struct {
	calls singleflight.Group
	slots chan struct{}
}

func sharedLogRead[T any](ctx context.Context, g *runtimeLogGroup, key string, read func(context.Context) (T, error)) (T, error) {
	var zero T
	ch := g.calls.DoChan(key, func() (any, error) {
		select {
		case g.slots <- struct{}{}:
			defer func() { <-g.slots }()
		default:
			return nil, reject(503, "并发日志读取已满，请稍后重试")
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		return read(ctx)
	})
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case result := <-ch:
		if result.Err != nil {
			return zero, result.Err
		}
		return result.Val.(T), nil
	}
}

type runtimeLogCache struct {
	key                 [32]byte
	identities, samples runtimeLogGroup
	mu                  sync.Mutex
	recent              []*runtimeLogSample
	bytes               int
}

func (c *runtimeLogCache) digest(fields ...any) string {
	mac := hmac.New(sha256.New, c.key[:])
	_ = json.NewEncoder(mac).Encode(fields)
	return hex.EncodeToString(mac.Sum(nil))
}

const (
	runtimeLogTTL    = 5 * time.Second
	runtimeLogBudget = 4 << 20
)

func (c *runtimeLogCache) sample(scope string, read func() ([]string, error)) (*runtimeLogSample, error) {
	c.mu.Lock()
	for _, s := range c.recent {
		if s.scope == scope && now()-s.at < runtimeLogTTL.Milliseconds() {
			c.mu.Unlock()
			return s, nil
		}
	}
	c.mu.Unlock()
	lines, err := read()
	if err != nil {
		return nil, err
	}
	s := &runtimeLogSample{scope: scope, at: now(), lines: lines, cursor: c.digest(scope, lines)}
	for _, line := range lines {
		s.size += len(line)
	}
	return s, nil
}

// A result rejected after session revocation or a change to the redaction
// settings must not be available through the next caller's cache lookup.
func (c *runtimeLogCache) remember(s *runtimeLogSample) {
	if s.size > runtimeLogBudget || now()-s.at >= runtimeLogTTL.Milliseconds() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, stored := range c.recent {
		if stored.scope == s.scope && stored.at >= s.at {
			return
		}
	}
	if len(c.recent) == 0 {
		time.AfterFunc(runtimeLogTTL, c.expire)
	}
	for len(c.recent) >= 64 || c.bytes+s.size > runtimeLogBudget {
		c.evict()
	}
	c.recent = append(c.recent, s)
	c.bytes += s.size
}

func (c *runtimeLogCache) evict() {
	c.bytes -= c.recent[0].size
	c.recent = slices.Delete(c.recent, 0, 1)
}

func (c *runtimeLogCache) expire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.recent) > 0 && now()-c.recent[0].at >= runtimeLogTTL.Milliseconds() {
		c.evict()
	}
	if len(c.recent) > 0 {
		time.AfterFunc(runtimeLogTTL, c.expire)
	}
}

func (c *runtimeLogCache) tail(q *request) (any, error) {
	server, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	query, err := url.ParseQuery(q.URL.RawQuery)
	if err != nil {
		return nil, reject(400, "日志查询参数无效")
	}
	for k, v := range query {
		if len(v) != 1 || (k != "type" && k != "id" && k != "cursor" && k != "limit" && k != "binding") {
			return nil, reject(400, "日志查询参数无效")
		}
	}
	kind, id, cursor := query.Get("type"), query.Get("id"), query.Get("cursor")
	if query.Has("binding") && !dockerinventory.ContainerID.MatchString(query.Get("binding")) {
		return nil, reject(400, "服务绑定标识无效")
	}
	if query.Has("cursor") && !dockerinventory.ContainerID.MatchString(cursor) {
		return nil, reject(400, "日志游标无效")
	}
	limit := 50
	if query.Has("limit") {
		n, ok := artifactBuildLimit(query.Get("limit"))
		if !ok {
			return nil, reject(400, "日志行数须为 1 至 200")
		}
		limit = n
	}
	if !validRuntimeInstance(kind, id) {
		return nil, reject(400, "服务实例标识无效")
	}

	host, err := q.server(server)
	if err != nil {
		return nil, err
	}
	target, err := q.dockerTarget()
	if err != nil {
		return nil, err
	}
	if q.api.Vault == nil {
		return nil, reject(503, "无法核验日志脱敏凭据")
	}
	key := c.digest(q.user.Role, kind, id, dockerEndpoint(target), host["updatedAt"])
	identity, err := sharedLogRead(q.Context(), &c.identities, key, func(ctx context.Context) (runtimeLogIdentity, error) {
		return q.api.recoveryRequest(ctx).runtimeLogInstance(target, kind, id)
	})
	if err != nil {
		return nil, err
	}
	scope, patterns, err := c.scope(q, target, identity, limit)
	if err != nil {
		return nil, err
	}
	sample, err := sharedLogRead(q.Context(), &c.samples, scope, func(ctx context.Context) (*runtimeLogSample, error) {
		return c.sample(scope, func() ([]string, error) {
			return q.api.recoveryRequest(ctx).readRuntimeLog(target, identity, limit, patterns)
		})
	})
	if err != nil {
		return nil, err
	}
	// Even a follower of a shared read must pass its own session, host and
	// secret checks again. A changed redaction scope invalidates the result.
	current, _, err := c.scope(q, target, identity, limit)
	if err != nil {
		return nil, err
	}
	if current != scope {
		return nil, reject(409, "日志读取范围已变化，请刷新后重试")
	}
	c.remember(sample)
	lines := sample.lines
	if cursor == sample.cursor {
		lines = []string{}
	}
	return object{"lines": lines, "cursor": sample.cursor, "observedAt": sample.at, "unchanged": cursor == sample.cursor}, nil
}

// Snapshot only local data. Never hold a database transaction across SSH.
func (c *runtimeLogCache) scope(q *request, target sshTarget, id runtimeLogIdentity, limit int) (string, [][]byte, error) {
	opts := &sql.TxOptions{ReadOnly: true}
	if q.api.Database.Dialect == "postgres" {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := q.api.Database.BeginTx(q.Context(), opts)
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback()
	r := *q
	r.tx = tx
	if err = r.authorize(signed, false); err != nil {
		return "", nil, err
	}
	if err = r.verifyDocker(target); err != nil {
		return "", nil, err
	}
	var revision int64
	if err = r.row("select updated_at from servers where id=?", target.ID).Scan(&revision); err != nil {
		return "", nil, err
	}
	items := []dockerinventory.Instance{id.instance()}
	if err = r.linkRuntimeInstances(target.ID, id.Kind, items); err != nil {
		return "", nil, err
	}
	if err = requireRuntimeBinding(target, items[0], q.URL.Query().Get("binding")); err != nil {
		return "", nil, err
	}
	services := map[string]string{}
	for _, a := range items[0].Associations {
		if service := field(a, "serviceId"); service != "" {
			services[service] = field(a, "projectId")
		}
	}
	values, err := r.logSecretValues(logSource{Target: target})
	if err != nil {
		return "", nil, err
	}
	for service, project := range services {
		valuesForService, err := r.logSecretValues(logSource{Service: service, Project: project})
		if err != nil {
			return "", nil, err
		}
		maps.Copy(values, valuesForService)
	}
	patterns := secrets.RedactionPatterns(values)
	return c.digest(r.user.Role, dockerEndpoint(target), revision, id, limit, services, patterns), patterns, nil
}
