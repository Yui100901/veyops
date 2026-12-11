package control

import (
	"slices"
	"strconv"
	"strings"
)

func (q *request) recordInspectionHost(scope, ref string, fields []string, values object, s configurationSample) (object, error) {
	// Find the predecessor strictly before this observation, even if a slower
	// request committed an older sample after a newer one.
	rows, err := q.rows(`with keys(field) as (`+q.listParam()+`) select k.field,coalesce(
        (select r.value from configuration_host_readings r where r.server_id=? and r.scope_id=? and r.field=k.field and r.sampled_at<? order by r.sampled_at desc limit 1),
        (select r.value from configuration_host_readings r where r.server_id=? and r.field=k.field and r.sampled_at<? order by r.sampled_at desc limit 1)) as previous,
        (select min(d.sampled_at) from configuration_field_comparisons d where d.server_id=? and d.scope_id=? and d.reference_key=? and d.field=k.field and d.matches=0 and d.sampled_at<? and d.sampled_at>coalesce(
            (select max(m.sampled_at) from configuration_field_comparisons m where m.server_id=d.server_id and m.scope_id=d.scope_id and m.reference_key=d.reference_key and m.field=d.field and m.matches=1 and m.sampled_at<?),-1)) as drift from keys k`, encode(append(slices.Clone(fields), "")), s.ID, scope, s.At, s.ID, s.At, s.ID, scope, ref, s.At, s.At)
	if err != nil {
		return nil, err
	}
	prior := map[string]object{}
	for _, r := range rows {
		prior[field(r, "field")] = r
	}
	var last any
	if text := field(prior[""], "previous"); text != "" {
		v, e := strconv.ParseInt(text, 10, 64)
		if e != nil {
			return nil, e
		}
		last = v
	}
	if len(s.Facts) > 0 {
		last = s.At
		placeholders := []string{"(?,?,?,?,?)"}
		args := []any{scope, s.ID, "", s.At, strconv.FormatInt(s.At, 10)}
		for k, v := range s.Facts {
			placeholders = append(placeholders, "(?,?,?,?,?)")
			args = append(args, scope, s.ID, k, s.At, v)
		}
		if _, err = q.exec("insert into configuration_host_readings(scope_id,server_id,field,sampled_at,value) values"+strings.Join(placeholders, ",")+" on conflict do nothing", args...); err != nil {
			return nil, err
		}
	}
	status := "MATCH"
	results := []object{}
	var comparisons []string
	var args []any
	for _, k := range fields {
		previous := prior[k]["previous"]
		var actual, first any
		expected := values[k]
		check := "UNKNOWN"
		if v, ok := s.Facts[k]; ok {
			actual = v
		}
		switch {
		case actual == nil || expected == nil:
			if status == "MATCH" {
				status = "UNKNOWN"
			}
		default:
			matches := 1
			check = "EQUAL"
			if actual != expected {
				matches = 0
				check = "DIFFERENT"
				status = "DRIFT"
				first = prior[k]["drift"]
				if first == nil {
					first = s.At
				}
			}
			comparisons = append(comparisons, "(?,?,?,?,?,?)")
			args = append(args, scope, s.ID, ref, k, s.At, matches)
		}
		results = append(results, object{"key": k, "expected": expected, "actual": actual, "previous": previous, "status": check, "changed": actual != nil && previous != nil && actual != previous, "firstDifferentAt": first})
	}
	if len(comparisons) > 0 {
		if _, err = q.exec("insert into configuration_field_comparisons(scope_id,server_id,reference_key,field,sampled_at,matches) values"+strings.Join(comparisons, ",")+" on conflict do nothing", args...); err != nil {
			return nil, err
		}
	}
	return object{"serverId": s.ID, "name": s.Name, "status": status, "sampleStatus": s.Status, "reason": s.Reason, "sampledAt": s.At, "lastSuccessfulAt": last, "fields": results}, nil
}
