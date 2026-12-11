package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/moby/moby/client"
)

type layerImage struct {
	ID      string
	Tags    []string
	Logical *int64
}

func mountLayerMetadata(ctx context.Context, socket string, ssh *transport.SSHClient) (object, error) {
	c, e := dockerendpoint.Open(socket, ssh.DialContext)
	if e != nil {
		return nil, e
	}
	defer c.Close()
	before, e := c.Info(ctx, client.InfoOptions{})
	if e != nil {
		return nil, e
	}
	if before.Info.ID == "" {
		return nil, errors.New("missing Engine ID")
	}
	list, e := c.ImageList(ctx, client.ImageListOptions{All: true})
	if e != nil {
		return nil, e
	}
	records := []object{}
	details := object{}
	budget := 512 << 10
	for i, v := range list.Items[:min(len(list.Items), 65)] {
		tags := []string{}
		for _, tag := range v.RepoTags[:min(12, len(v.RepoTags))] {
			if len(tag) <= 256 {
				tags = append(tags, tag)
			}
		}
		records = append(records, object{"Id": v.ID, "RepoTags": tags, "Size": v.Size})
		if i >= 64 || budget <= 0 || before.Info.Driver != "overlay2" || !dockerinventory.ImageID.MatchString(v.ID) {
			continue
		}
		im, e := c.ImageInspect(ctx, v.ID)
		if e != nil || im.ID != v.ID || im.GraphDriver == nil {
			continue
		}
		driver := im.GraphDriver
		detail := object{"Id": v.ID, "GraphDriver": object{"Name": driver.Name, "Data": object{"UpperDir": driver.Data["UpperDir"], "LowerDir": driver.Data["LowerDir"]}}}
		size := len(encode(detail))
		if size <= budget {
			details[v.ID] = detail
			budget -= size
		}
	}
	after, e := c.Info(ctx, client.InfoOptions{})
	if e != nil {
		return nil, e
	}
	if before.Info.ID != after.Info.ID || before.Info.DockerRootDir != after.Info.DockerRootDir || before.Info.Driver != after.Info.Driver {
		return nil, errors.New("Engine changed")
	}
	return object{"info": object{"DockerRootDir": before.Info.DockerRootDir, "Driver": before.Info.Driver}, "records": records, "details": details}, nil
}
func mountLayerReport(host string, paths []measuredPath, s directoryScan, links map[string][]object) ([]object, object, error) {
	rows := []object{}
	images := []object{}
	entries := map[string]object{}
	for _, p := range paths {
		rows = append(rows, object{"kind": p.Kind, "label": p.Label, "path": p.Path, "links": p.Links, "bytes": p.Bytes, "reclaimableBytes": p.Reclaimable})
	}
	for _, im := range s.Images {
		if !dockerinventory.ImageID.MatchString(im.ID) || entries[im.ID] != nil || len(im.Tags) > 12 || (im.Logical != nil && *im.Logical < 0) {
			return nil, nil, errors.New("invalid image measurement")
		}
		href := "#/images?serverId=" + url.QueryEscape(host) + "&imageId=" + url.QueryEscape(im.ID)
		label := im.ID
		if len(im.Tags) > 0 {
			label = im.Tags[0]
		}
		images = append(images, object{"imageId": im.ID, "tags": im.Tags, "logicalBytes": im.Logical, "href": href})
		entries[im.ID] = object{"kind": "IMAGE", "label": label, "path": nil, "bytes": (*int64)(nil), "reclaimableBytes": nil, "links": append([]object{{"label": "查看镜像", "href": href}}, links[im.ID]...)}
	}
	entries["*"] = object{"kind": "SHARED_IMAGE_LAYER", "label": "共享镜像层", "path": nil, "bytes": (*int64)(nil), "reclaimableBytes": nil, "links": []object{}}
	seen := map[string]bool{}
	for _, r := range s.Rows {
		if r.Image == "" {
			continue
		}
		item := entries[r.Image]
		if item == nil {
			return nil, nil, errors.New("unknown measured image")
		}
		if !seen[r.Image] {
			rows = append(rows, item)
			seen[r.Image] = true
		}
		if r.OK || r.Bytes != 0 {
			v, _ := item["bytes"].(*int64)
			if v == nil {
				v = new(int64)
				item["bytes"] = v
			}
			*v += r.Bytes
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i]["bytes"].(*int64), rows[j]["bytes"].(*int64)
		return a != nil && (b == nil || *a > *b)
	})
	return rows, object{"images": images, "sharedBytes": entries["*"]["bytes"]}, nil
}

// The artifact module owns the cleanup plan and physical checksum verification.
func (q *request) checkMeasuredFiles(ctx context.Context, t sshTarget, mount string, paths []measuredPath) (*int64, []string) {
	ids := []string{}
	byID := map[string]*measuredPath{}
	notes := []string{}
	for i := range paths {
		p := &paths[i]
		if !p.single || p.instance == "" || len(p.Links) != 1 || p.Bytes == nil {
			continue
		}
		if slices.ContainsFunc(paths, func(other measuredPath) bool {
			return other.Path != p.Path && (strings.HasPrefix(p.Path, other.Path+"/") || strings.HasPrefix(other.Path, p.Path+"/"))
		}) {
			continue
		}
		if len(ids) == 8 {
			notes = append(notes, "部分文件超出回收条件核实上限")
			break
		}
		ids = append(ids, p.instance)
		byID[p.instance] = p
	}
	if len(ids) == 0 {
		return nil, notes
	}
	unknown := append(slices.Clone(notes), "部分产物无法核实回收条件")
	if q.api.CapacityPlanner == nil {
		return nil, unknown
	}
	u := q.api.CapacityPlanner.JoinPath(prefix, "monitoring", "servers", t.ID, "capacity", "reclaim-check")
	req, e := http.NewRequestWithContext(ctx, "POST", u.String(), strings.NewReader(encode(object{"mount": mount, "instances": ids})))
	if e != nil {
		return nil, unknown
	}
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "veyops_session", Value: q.token})
	c := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := c.Do(req)
	if e != nil {
		return nil, unknown
	}
	defer res.Body.Close()
	var result struct {
		Data []struct {
			ID, Path, State string
			Size            int64
		}
	}
	if res.StatusCode/100 != 2 || json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&result) != nil {
		return nil, unknown
	}
	var total *int64
	for _, r := range result.Data {
		p := byID[r.ID]
		if p == nil || p.Path != r.Path || p.size != r.Size {
			continue
		}
		if r.State == "PROTECTED" {
			p.Reclaimable = new(int64)
		} else if r.State == "AVAILABLE" {
			p.Reclaimable = p.Bytes
			if total == nil {
				total = new(int64)
			}
			*total += *p.Bytes
		} else {
			continue
		}
		delete(byID, r.ID)
	}
	if len(byID) > 0 {
		return total, unknown
	}
	return total, notes
}
