package catalog

import (
	"context"
	"slices"
	"sort"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

func failed(v any) bool {
	return slices.Contains([]string{"FAILED", "PARTIAL_FAILED", "TIMED_OUT", "NEEDS_ATTENTION"}, str(v))
}
func group(rows []Row, key string) map[string][]Row {
	out := map[string][]Row{}
	for _, r := range rows {
		k := str(r[key])
		out[k] = append(out[k], r)
	}
	return out
}
func (s Reader) status(ctx context.Context, projects []Row, onlyAbnormal bool) ([]Row, error) {
	if len(projects) == 0 {
		return projects, nil
	}
	var services []Row
	for _, p := range projects {
		services = append(services, p["services"].([]Row)...)
	}
	if len(services) == 0 {
		if onlyAbnormal {
			return []Row{}, nil
		}
		return projects, nil
	}
	ids := packed(services, "id")
	read := func(name, key, packed string) ([]Row, error) {
		return s.query(ctx, s.Bind(s.fragment(name), key), packed)
	}
	heads, err := s.query(ctx, s.headsSQL(false), ids)
	if err != nil {
		return nil, err
	}
	recent, err := read("recent", "services", ids)
	if err != nil {
		return nil, err
	}
	locations, err := read("locations", "projects", packed(projects, "id"))
	if err != nil {
		return nil, err
	}
	key := func(r Row) [3]string { return [3]string{str(r["serviceId"]), str(r["serverId"]), str(r["scopeKey"])} }
	current := map[[3]string]Row{}
	for _, h := range heads {
		if h["kind"] == "CURRENT" {
			current[key(h)] = h
		}
	}
	cmp := collate.New(language.English)
	sort.SliceStable(heads, func(i, j int) bool {
		n := cmp.CompareString(str(heads[i]["serverName"]), str(heads[j]["serverName"]))
		if n == 0 {
			n = cmp.CompareString(str(heads[i]["scopeKey"]), str(heads[j]["scopeKey"]))
		}
		return n < 0
	})
	targets := map[string][]Row{}
	for _, h := range heads {
		if h["kind"] != "ATTEMPT" {
			continue
		}
		c := current[key(h)]
		id := str(h["serviceId"])
		targets[id] = append(targets[id], Row{"serverId": h["serverId"], "current": c["status"], "health": c["healthStatus"], "healthObservedAt": c["healthObservedAt"], "lastAttempt": h["status"], "at": first(h["finishedAt"], h["startedAt"], h["queuedAt"])})
	}
	now := time.Now().UnixMilli()
	for _, r := range locations {
		r["status"] = first(r["status"], "PENDING")
		r["stale"] = r["checkedAt"] != nil && number(r["checkedAt"]) < now-120000
	}
	loc := group(locations, "serviceId")
	flows := group(recent, "serviceId")
	out := []Row{}
	for _, p := range projects {
		svcs := []Row{}
		for _, svc := range p["services"].([]Row) {
			id := str(svc["id"])
			ts := list(targets, id)
			ls := list(loc, id)
			fs := []Row{}
			newer := map[string]bool{}
			ab := false
			for _, r := range flows[id] {
				if slices.ContainsFunc(ts, func(t Row) bool {
					return t["serverId"] == r["serverId"] && number(t["at"]) >= number(first(r["finishedAt"], r["startedAt"]))
				}) {
					continue
				}
				newer[str(r["serverId"])] = true
				ab = ab || failed(r["status"])
				delete(r, "serviceId")
				delete(r, "serverId")
				fs = append(fs, r)
			}
			for _, t := range ts {
				ab = ab || failed(t["current"]) || slices.Contains([]string{"FAILED", "UNHEALTHY", "UNKNOWN"}, str(t["health"])) || (!newer[str(t["serverId"])] && failed(t["lastAttempt"]))
				delete(t, "serverId")
			}
			for _, l := range ls {
				ab = ab || (l["status"] != "PENDING" && l["status"] != "RUNNING")
			}
			svc["abnormal"] = ab
			svc["targets"] = ts
			svc["locations"] = ls
			svc["flowAttempts"] = fs
			if !onlyAbnormal || ab {
				svcs = append(svcs, svc)
			}
		}
		if !onlyAbnormal || len(svcs) > 0 {
			p["services"] = svcs
			out = append(out, p)
		}
	}
	return out, nil
}
