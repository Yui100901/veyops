package control

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/Yui100901/veyops/internal/devicesocket"
	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const socketPath = prefix + "node-wss/{id}/connect"
const socketHeartbeat = 10 * time.Second

// The device listener exposes only the native stream. Neither browser
// cookies nor proxy headers can stand in for TLS or device authentication.
func (a *API) DeviceListener() http.Handler {
	a.socketListening.Store(true)
	r := chi.NewRouter()
	r.Get(socketPath, a.nativeSocket)
	return r
}

func (a *API) StopDeviceSockets() { a.socketListening.Store(false); a.sockets.Stop() }

func (q *request) socketLogin(endpoint, auth string) (devicesocket.Identity, socketConfig, bool) {
	var i devicesocket.Identity
	var cfg socketConfig
	token, ok := strings.CutPrefix(auth, "Bearer ")
	if !ok || len(token) < 24 || len(token) > 4096 {
		return i, cfg, false
	}
	var ref, raw string
	e := q.row("select config_json,credential_id,revision from node_endpoints where protocol='WSS' and status='ACTIVE' and id=?", endpoint).Scan(&raw, &ref, &i.Revision)
	if e != nil {
		return i, cfg, false
	}
	key, nonce, e := q.gatewayKey(ref)
	if e != nil || subtle.ConstantTimeCompare([]byte(key), []byte(token)) != 1 {
		return i, cfg, false
	}
	cfg = socketPolicy(raw)
	i.Endpoint = endpoint
	i.External = cfg.External
	i.CredentialVersion = nonce
	i.Generation = uuid.NewString()
	i.Grants = map[devicesocket.Scope]bool{}
	return i, cfg, cfg.valid()
}

func (q *request) socketActive(i devicesocket.Identity) bool {
	var n int
	err := q.row(`select count(*) from node_endpoints e join credentials k on k.id=e.credential_id
 where e.id=? and e.revision=? and e.status='ACTIVE' and k.status='ACTIVE' and k.nonce=? and exists
 (select 1 from nodes n join node_channel_routes r on n.id=r.node_id where n.id=? and n.state='ACTIVE' and r.endpoint_id=e.id and r.external_id=?)`,
		i.Endpoint, i.Revision, i.CredentialVersion, i.Node, i.External).Scan(&n)
	return err == nil && n == 1
}

type declaration struct {
	Key      string   `json:"key"`
	Version  int      `json:"version"`
	Purposes []string `json:"purposes"`
}

func (q *request) hello(i *devicesocket.Identity, cfg socketConfig) (any, error) {
	denied := reject(403, "客户端声明不在已授权范围")
	var caps []declaration
	o, e := q.nodeBody("type", "protocolVersion", "externalId", "capabilities")
	if e != nil || o["type"] != "HELLO" || o["protocolVersion"] != float64(1) || o["externalId"] != i.External || nodeDecode(o["capabilities"], &caps) != nil || len(caps) == 0 || len(caps) > 64 {
		return nil, denied
	}
	if e = q.nodeRate("hello/"+i.Endpoint, 30); e != nil {
		return nil, e
	}
	rows, e := q.rows(`select r.node_id,r.capability_id,r.capability_version,r.purpose,r.revision
 from node_channel_routes r join node_bindings b on b.node_id=r.node_id and b.capability_id=r.capability_id and b.capability_version=r.capability_version
 join node_capabilities c on c.id=r.capability_id and c.version=r.capability_version
 where r.endpoint_id=? and r.external_id=? and b.enabled=1 and c.state='PUBLISHED' and c.builtin=0`, i.Endpoint, i.External)
	if e != nil {
		return nil, e
	}
	allowed := map[devicesocket.Scope]int64{}
	for _, r := range rows {
		if i.Node != "" && r["node_id"] != i.Node {
			return nil, denied
		}
		i.Node = field(r, "node_id")
		scope := devicesocket.Scope{Key: field(r, "capability_id"), Version: int(r["capability_version"].(int64)), Purpose: field(r, "purpose")}
		allowed[scope] = r["revision"].(int64)
	}
	if i.Node == "" || !q.socketActive(*i) {
		return nil, denied
	}
	seen := map[string]bool{}
	for _, d := range caps {
		if seen[d.Key] || len(d.Purposes) == 0 {
			return nil, denied
		}
		seen[d.Key] = true
		for _, p := range d.Purposes {
			scope := devicesocket.Scope{Key: d.Key, Version: d.Version, Purpose: p}
			scope.Revision = allowed[scope]
			if !slices.Contains(cfg.Purposes, p) || scope.Revision < 1 || i.Grants[scope] || p != "REPORT" && !q.api.Plan.Receipt("actions") {
				return nil, denied
			}
			i.Grants[scope] = true
		}
	}
	pending := []object{}
	if q.api.Plan.Receipt("actions") {
		entries, e := q.rows(`select x.operation_id,x.capability_id,x.capability_version,x.status,x.deadline_at,r.receipt_revision
 from node_action_targets x join node_operation_routes r on r.operation_id=x.operation_id
 where x.node_id=? and r.receipt_endpoint_id=? and r.receipt_endpoint_revision=? and r.receipt_external_id=? and x.sent_at is not null
 and x.status in ('ACCEPTED','DISPATCHING','NEEDS_ATTENTION') order by x.queued_at desc limit 100`, i.Node, i.Endpoint, i.Revision, i.External)
		if e != nil {
			return nil, e
		}
		for _, r := range entries {
			scope := devicesocket.Scope{Key: field(r, "capability_id"), Version: int(r["capability_version"].(int64)), Purpose: "RECEIPT", Revision: r["receipt_revision"].(int64)}
			if i.Grants[scope] {
				pending = append(pending, object{"operationId": r["operation_id"], "status": r["status"], "deadlineAt": r["deadline_at"], "capability": object{"key": scope.Key, "version": scope.Version}})
			}
		}
	}
	return object{"type": "WELCOME", "protocolVersion": 1, "generation": i.Generation, "heartbeatSeconds": int(socketHeartbeat / time.Second), "capabilities": caps, "pending": pending}, nil
}

func (a *API) nativeSocket(w http.ResponseWriter, r *http.Request) {
	// Preserve the common anonymous route contract. Never inspect a token
	// or query credentials on a cleartext connection.
	if len(r.Header.Values("Authorization")) != 1 || r.Header.Get("Authorization") == "" {
		http.Error(w, "device authentication required", http.StatusUnauthorized)
		return
	}
	if r.TLS == nil {
		http.Error(w, "TLS required", 426)
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.Header.Get("Origin") != "" || r.Header.Get("Cookie") != "" {
		http.Error(w, "invalid native client headers", 400)
		return
	}
	if !a.Plan.Receipt("wss") || !a.socketListening.Load() {
		http.NotFound(w, r)
		return
	}
	select {
	case a.socketHandshakes <- struct{}{}:
	default:
		http.Error(w, "busy", 429)
		return
	}
	held := true
	defer func() {
		if held {
			<-a.socketHandshakes
		}
	}()
	q := a.recoveryRequest(r.Context())
	i, cfg, ok := q.socketLogin(chi.URLParam(r, "id"), r.Header.Get("Authorization"))
	if !ok {
		http.Error(w, "invalid device", 401)
		return
	}
	c, e := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if e != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(devicesocket.MaxMessage)
	hello, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	typ, body, e := c.Read(hello)
	if e != nil || typ != websocket.MessageText || !utf8.Valid(body) {
		return
	}
	q = a.recoveryRequest(hello)
	q.raw = body
	welcome, e := q.jobTransaction(func() (any, error) { return q.hello(&i, cfg) })
	if e != nil {
		_ = c.Close(websocket.StatusPolicyViolation, "invalid hello")
		return
	}
	s, e := a.sockets.Install(hello, c, i, []byte(encode(welcome)))
	if e != nil {
		return
	}
	defer s.Release()
	if e = a.connectedSocket(r.Context(), i); e != nil {
		return
	}
	cancel()
	held = false
	<-a.socketHandshakes
	a.readSocket(r.Context(), c, s)
}

func (a *API) readSocket(ctx context.Context, c *websocket.Conn, s *devicesocket.Session) {
	deadline := time.Now().Add(3 * socketHeartbeat)
	start := time.Now()
	packets := 0
	src := device.Source{Protocol: "WSS", Endpoint: s.Endpoint, External: s.External, Generation: s.Generation, Revision: s.Revision, CredentialVersion: s.CredentialVersion}
	for ctx.Err() == nil {
		read, stop := context.WithDeadline(ctx, deadline)
		typ, b, e := c.Read(read)
		stop()
		if e != nil || typ != websocket.MessageText || !utf8.Valid(b) {
			return
		}
		if time.Since(start) >= time.Minute {
			start = time.Now()
			packets = 0
		}
		packets++
		if packets > 240 {
			return
		}
		var header struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(b, &header) != nil {
			return
		}
		work, cancel := context.WithTimeout(ctx, 4*time.Second)
		var reply object
		e = s.Receive(func() error {
			if header.Type == "HEARTBEAT" {
				q := a.recoveryRequest(work)
				q.raw = b
				if _, err := q.nodeBody("type"); err != nil || !q.socketActive(s.Identity) {
					return errors.New("revoked or invalid heartbeat")
				}
				s.Heartbeat()
				deadline = time.Now().Add(3 * socketHeartbeat)
				reply = object{"type": "PONG", "serverTime": now()}
				return nil
			}
			result, err := a.ingest(work, src, b)
			if err != nil {
				return err
			}
			result["type"] = "ACK"
			reply = result
			return nil
		})
		if e != nil {
			var problem *problem
			if !errors.As(e, &problem) {
				cancel()
				return
			}
			reply = object{"type": "ERROR", "code": problem.status}
		}
		e = s.Write(work, []byte(encode(reply)))
		cancel()
		if e != nil {
			return
		}
	}
}
