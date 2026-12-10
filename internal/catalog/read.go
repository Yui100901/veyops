package catalog

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/store"
)

//go:embed sql/*.sql
var fragments embed.FS

type Row map[string]any
type Reader struct{ *store.Store }

func str(a any) string {
	if a == nil {
		return ""
	}
	return fmt.Sprint(a)
}
func number(a any) int64 { v, _ := strconv.ParseInt(str(a), 10, 64); return v }
func first(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}
func (s Reader) query(ctx context.Context, q string, args ...any) ([]Row, error) {
	rows, err := s.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []Row{}
	for rows.Next() {
		values := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range cols {
			dest[i] = &values[i]
		}
		if err = rows.Scan(dest...); err != nil {
			return nil, err
		}
		r := Row{}
		for i, c := range cols {
			v := values[i]
			if bytes, ok := v.([]byte); ok {
				v = string(bytes)
			}
			r[c] = v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
func (s Reader) fragment(name string) string {
	for _, p := range []string{s.Dialect + "-" + name, name} {
		if b, e := fragments.ReadFile("sql/" + p + ".sql"); e == nil {
			return string(b)
		}
	}
	panic("missing catalog SQL: " + name)
}
func (s Reader) values(expr string) string {
	if s.Dialect == "postgres" {
		return "jsonb_array_elements_text(cast(" + expr + " as jsonb)) as labels(value)"
	}
	return "json_each(" + expr + ") as labels"
}
func packed(rows []Row, key string) string {
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = str(r[key])
	}
	b, _ := json.Marshal(ids)
	return string(b)
}
func labels(v any) []string   { a := []string{}; _ = json.Unmarshal([]byte(str(v)), &a); return a }
func escaped(s string) string { return strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(s) }
func page(total int, f url.Values, defaultSize int) (int, int) {
	n, _ := strconv.Atoi(f.Get("pageSize"))
	if n == 0 {
		n = defaultSize
	}
	p, _ := strconv.Atoi(f.Get("page"))
	return max(1, min(p, (total+n-1)/n)), n
}

const visible = "p.deleted_at is null and p.id<>'00000000-0000-4f70-8000-000000000001'"
const services = " from services s join projects p on p.id=s.project_id "
const activeServices = "s.archived_at is null and s.slug<>'_veyops_artifacts' and " + visible
