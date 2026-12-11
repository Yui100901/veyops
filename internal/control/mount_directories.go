package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"io"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Yui100901/veyops/internal/mountscan"
	"github.com/Yui100901/veyops/internal/transport"
)

type mountGate struct {
	mu     sync.Mutex
	active map[string]bool
}

func (g *mountGate) acquire(id string) (func(), bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active[id] || len(g.active) >= 4 {
		return nil, false
	}
	if g.active == nil {
		g.active = make(map[string]bool)
	}
	g.active[id] = true
	return func() { g.mu.Lock(); delete(g.active, id); g.mu.Unlock() }, true
}
func validMountPath(p string) bool {
	return len(p) > 0 && len(p) <= 4096 && strings.HasPrefix(p, "/") && path.Clean(p) == p && strings.IndexFunc(p, unicode.IsControl) < 0
}

type measuredPath struct {
	Kind        string `json:"kind"`
	Label       string `json:"label"`
	Path        string `json:"path"`
	Bytes       *int64 `json:"bytes"`
	Reclaimable *int64 `json:"reclaimableBytes"`
	instance    string
	size        int64
	single      bool
	Links       []object `json:"links"`
}

func (q *request) registeredPaths(t sshTarget, mount string, images map[string][]object) ([]measuredPath, []string, error) {
	const limit = 160
	work, e := q.rows("select id,project_id,task_id,flow_name,workspace_path,inputs_json from execution_flow_runs where execution_server_id=? and workspace_path is not null and workspace_cleaned_at is null and deleted_at is null order by created_at desc,id limit 161", t.ID)
	if e != nil {
		return nil, nil, e
	}
	arts, e := q.rows("select id,project_id,logical_artifact_id,artifact_name,physical_json from artifacts where server_id=? and physical_json is not null and lifecycle_state!='DELETED' order by created_at desc,id limit 161", t.ID)
	if e != nil {
		return nil, nil, e
	}
	paths := []measuredPath{}
	notes := []string{}
	index := map[string]int{}
	budget := 0
	note := func(n string) {
		if !slices.Contains(notes, n) {
			notes = append(notes, n)
		}
	}
	if len(work) > limit || len(arts) > limit {
		note("登记对象超过本次查询上限")
	}
	add := func(p, fingerprint, kind, label, href string) {
		p = strings.TrimRight(p, "/")
		if !validMountPath(p) || p == mount || !strings.HasPrefix(p, strings.TrimSuffix(mount, "/")+"/") {
			return
		}
		if fingerprint == "" || fingerprint != t.Fingerprint {
			note("部分登记路径的主机身份无法核实")
			return
		}
		link := object{"label": label, "href": href}
		if i, ok := index[p]; ok {
			paths[i].Links = append(paths[i].Links, link)
			return
		}
		size := len(encode(p)) + 1
		if budget+size > 48<<10 {
			note("登记路径超出读取预算")
			return
		}
		budget += size
		index[p] = len(paths)
		paths = append(paths, measuredPath{Kind: kind, Label: label, Path: p, Links: []object{link}})
	}
	for _, row := range work[:min(len(work), limit)] {
		var input struct {
			Simplified struct {
				Placement struct {
					Target struct{ HostKeyFingerprint string }
				}
			}
		}
		if json.Unmarshal([]byte(field(row, "inputs_json")), &input) != nil {
			note("部分工作区身份无法读取")
			continue
		}
		href := "#/projects/" + url.PathEscape(field(row, "project_id")) + "/execution-graph?run=" + url.QueryEscape(field(row, "id"))
		if task := field(row, "task_id"); task != "" {
			href = "#/tasks/" + url.PathEscape(task)
		}
		add(field(row, "workspace_path"), input.Simplified.Placement.Target.HostKeyFingerprint, "WORKSPACE", field(row, "flow_name"), href)
	}
	for _, row := range arts[:min(len(arts), limit)] {
		var p struct {
			ServerID, HostKeyFingerprint, Location, Path, ImageID, Owner, Kind string
			SizeBytes                                                          int64
		}
		if json.Unmarshal([]byte(field(row, "physical_json")), &p) != nil {
			note("部分产物实物登记无法读取")
			continue
		}
		if p.ServerID != t.ID {
			continue
		}
		id := field(row, "logical_artifact_id")
		if id == "" {
			id = field(row, "id")
		}
		href := "#/projects/" + url.PathEscape(field(row, "project_id")) + "/artifacts?artifactId=" + url.QueryEscape(id)
		if p.Location == "DOCKER_ENGINE" && p.HostKeyFingerprint == t.Fingerprint && dockerinventory.ImageID.MatchString(p.ImageID) {
			images[p.ImageID] = append(images[p.ImageID], object{"label": field(row, "artifact_name"), "href": href})
			continue
		}
		if p.Location != "SERVER_PATH" {
			continue
		}
		add(p.Path, p.HostKeyFingerprint, "ARTIFACT", field(row, "artifact_name"), href)
		if i, ok := index[p.Path]; ok && paths[i].Kind == "ARTIFACT" && len(paths[i].Links) == 1 && p.HostKeyFingerprint == t.Fingerprint && p.Owner == "MANAGED" && p.Kind == "FILE" {
			paths[i].instance = field(row, "id")
			paths[i].size = p.SizeBytes
		}
	}
	return paths, notes, nil
}

type directoryScan struct {
	Changed          bool
	Used             *int64
	PossibleReflinks bool
	Images           []layerImage
	Rows             []struct {
		Image  string
		Single bool
		Size   int64
		Key    *int
		Bytes  int64
		OK     bool
	}
	Notes []string
}

func measuredDirectories(raw []byte, paths []measuredPath) (directoryScan, int64, error) {
	var s directoryScan
	if e := json.Unmarshal(raw, &s); e != nil {
		return s, 0, e
	}
	if s.Changed {
		return s, 0, reject(409, "挂载身份已变化，请刷新监控")
	}
	if s.Used == nil || *s.Used < 0 || s.Rows == nil || len(s.Rows) > 10000 || len(s.Images) > 64 {
		return s, 0, errors.New("invalid directory scan")
	}
	var total int64
	seen := map[int]bool{}
	for _, r := range s.Rows {
		if r.Image != "" {
			if r.Key != nil || (r.Image != "*" && !dockerinventory.ImageID.MatchString(r.Image)) || r.Bytes < 0 || r.Bytes > (1<<53)-total {
				return s, 0, errors.New("invalid layer measurement")
			}
			total += r.Bytes
			continue
		}
		if r.Key == nil || *r.Key < 0 || *r.Key >= len(paths) || seen[*r.Key] || r.Bytes < 0 || r.Bytes > 1<<53 || total > (1<<53)-r.Bytes {
			return s, 0, errors.New("invalid directory measurement")
		}
		seen[*r.Key] = true
		if r.OK || r.Bytes > 0 {
			paths[*r.Key].single = r.OK && r.Single && r.Size == paths[*r.Key].size && r.Size >= 0 && r.Size <= 2<<20
			b := r.Bytes
			paths[*r.Key].Bytes = &b
		}
		total += r.Bytes
	}
	if len(seen) < len(paths) {
		s.Notes = append(s.Notes, "部分登记路径不在采样挂载点内")
	}
	return s, total, nil
}
func (q *request) directoryAttribution() (any, error) {
	t, e := q.dockerTarget()
	if e != nil {
		return nil, e
	}
	b, e := q.body("mount")
	if e != nil {
		return nil, e
	}
	mount := field(b, "mount")
	if !validMountPath(mount) {
		return nil, reject(400, "请选择有效挂载点")
	}
	release, ok := q.api.directoryScans.acquire(t.ID)
	if !ok {
		return nil, reject(503, "正在进行其他磁盘归因，请稍后重试")
	}
	defer release()
	var metrics, raw sql.NullString
	var at sql.NullInt64
	if e = q.row("select metrics_json,raw_json,sampled_at from monitor_hosts where server_id=?", t.ID).Scan(&metrics, &raw, &at); errors.Is(e, sql.ErrNoRows) {
		return nil, reject(400, "请先刷新服务器监控")
	} else if e != nil {
		return nil, e
	}
	var m struct{ Disks []capacityDisk }
	var host struct{ Boot string }
	if json.Unmarshal([]byte(metrics.String), &m) != nil || json.Unmarshal([]byte(raw.String), &host) != nil || !at.Valid || host.Boot == "" {
		return nil, reject(409, "请刷新挂载采样")
	}
	var disk *capacityDisk
	for i := range m.Disks {
		if m.Disks[i].Mount == mount {
			disk = &m.Disks[i]
			break
		}
	}
	if disk == nil || disk.MountID == nil || disk.DeviceID == nil {
		return nil, reject(409, "挂载身份不可用，请刷新采样")
	}
	combined := strings.HasSuffix(q.URL.Path, "/attribution")
	imageLinks := map[string][]object{}
	paths, notes, e := q.registeredPaths(t, mount, imageLinks)
	if e != nil {
		return nil, e
	}
	names := []string{}
	for _, p := range paths {
		names = append(names, p.Path)
	}
	input := encode(object{"mount": mount, "id": disk.MountID, "mountKey": disk.MountKey, "device": disk.DeviceID, "boot": host.Boot, "paths": names, "registeredImages": combined && len(imageLinks) > 0})
	quote := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "'\"'\"'") + "'" }
	ctx, cancel := context.WithTimeout(q.Context(), 22*time.Second)
	defer cancel()
	var output snapshotBuffer
	e = q.withDockerSSH(ctx, t, func(c *transport.SSHClient) error {
		metadata := "null"
		if combined {
			cctx, stop := context.WithTimeout(ctx, 4*time.Second)
			data, err := mountLayerMetadata(cctx, t.Socket, c)
			stop()
			if err != nil {
				notes = append(notes, "本次无法读取 Docker 镜像层信息")
			} else {
				metadata = encode(data)
			}
		}
		s, e := c.NewSession()
		if e != nil {
			return e
		}
		defer s.Close()
		s.Stdin = strings.NewReader(metadata)
		s.Stdout = &output
		s.Stderr = io.Discard
		return s.Run("exec python3 -I -S -c " + quote(mountscan.Probe) + " " + quote(input))
	})
	if e != nil {
		return nil, reject(503, "主机归因读取失败或超时")
	}
	if e = q.verifyDocker(t); e != nil {
		return nil, e
	}
	scan, total, e := measuredDirectories(output.buf.Bytes(), paths)
	if e != nil {
		return nil, e
	}
	notes = append(notes, scan.Notes...)
	var other *int64
	if scan.PossibleReflinks || total > *scan.Used {
		notes = append(notes, "无法可靠估算剩余物理占用")
	} else {
		v := *scan.Used - total
		other = &v
	}
	var reclaim *int64
	if combined && !scan.PossibleReflinks {
		var checkNotes []string
		reclaim, checkNotes = q.checkMeasuredFiles(ctx, t, mount, paths)
		notes = append(notes, checkNotes...)
	}
	if e = q.verifyDocker(t); e != nil {
		return nil, e
	}
	items, docker, e := mountLayerReport(t.ID, paths, scan, imageLinks)
	if e != nil {
		return nil, e
	}
	status := "COMPLETE"
	if len(notes) > 0 {
		status = "PARTIAL"
	}
	return object{"serverId": t.ID, "mount": mount, "sampledAt": at.Int64, "observedAt": now(), "status": status, "usedBytes": scan.Used, "attributedBytes": total, "unattributedBytes": other, "verifiedReclaimableBytes": reclaim, "items": items, "notes": notes, "docker": docker}, nil
}
