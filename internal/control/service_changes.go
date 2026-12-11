package control

import (
	"fmt"
	"slices"
)

type serviceChange struct {
	kind, message string
	instances     []observedInstance
}

func changeKind(s string) string {
	switch s {
	case "RESTARTING":
		return "RESTARTED"
	case "PENDING":
		return "UNKNOWN"
	}
	return s
}
func unreadableState(s string) bool { return s == "PENDING" || s == "UNREACHABLE" || s == "UNKNOWN" }
func serviceChanges(old, new runtimeReading) []serviceChange {
	var changes []serviceChange
	recovery := -1
	if old.status != new.status {
		kind, msg, affected := changeKind(new.status), new.message, old.instances
		if new.status == "RUNNING" && old.status != "PENDING" {
			kind = "RECOVERED"
			msg = "运行恢复，" + msg
			recovery = 0
		}
		if !unreadableState(new.status) && len(new.instances) > 0 {
			affected = nil
			for _, i := range new.instances {
				if i.State == new.status {
					affected = append(affected, i)
				}
			}
		}
		changes = append(changes, serviceChange{kind, msg, affected})
	}
	previous := map[string]observedInstance{}
	for _, i := range old.instances {
		previous[i.Name] = i
	}
	add := func(k, m string, i observedInstance) {
		changes = append(changes, serviceChange{k, m, []observedInstance{i}})
	}
	for _, i := range new.instances {
		p, ok := previous[i.Name]
		if !ok {
			if old.status == new.status && i.State != "RUNNING" {
				add(changeKind(i.State), i.Name+" "+serviceStates[i.State], i)
			}
			continue
		}
		increased := p.Restarts != nil && i.Restarts != nil && *i.Restarts > *p.Restarts
		replaced := i.State == "RUNNING" && p.State == "RUNNING" && (i.ID != p.ID || (i.RunToken != nil && p.RunToken != nil && *i.RunToken != *p.RunToken))
		if (replaced || increased) && !(i.State == "RESTARTING" && new.status == "RESTARTING" && old.status != new.status) {
			msg := i.Name + " 发生重启"
			if increased {
				msg += fmt.Sprintf("，自动重启计数 %d → %d", *p.Restarts, *i.Restarts)
			}
			if recovery >= 0 {
				changes[recovery].message += "。" + msg
			} else {
				add("RESTARTED", msg, i)
			}
		}
		if old.status == new.status && i.State != p.State && i.State != "RESTARTING" && p.State != "RESTARTING" {
			k := changeKind(i.State)
			if k == "RUNNING" {
				k = "RECOVERED"
			}
			add(k, i.Name+" "+serviceStates[i.State], i)
		}
	}
	if len(new.instances) > 0 && !unreadableState(new.status) {
		for _, p := range old.instances {
			if !slices.ContainsFunc(new.instances, func(i observedInstance) bool { return i.Name == p.Name }) {
				add("MISSING", p.Name+" 已从部署位置移除", p)
			}
		}
	}
	return changes
}
