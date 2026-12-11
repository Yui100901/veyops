// Package tasknotice materializes task completion notices inside the transaction
// that commits the terminal task state. The Nest producer executes the same SQL.
package tasknotice

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"fmt"
	"strings"
)

//go:embed sql
var assets embed.FS

type Plan struct{ events, notices, mail string }

func loadPlans() map[string]Plan {
	read := func(path string) string {
		b, e := assets.ReadFile("sql/" + path)
		if e != nil {
			panic(e)
		}
		return string(b)
	}
	var dialects map[string]map[string]string
	if e := json.Unmarshal([]byte(read("dialects.json")), &dialects); e != nil {
		panic(e)
	}
	plans := map[string]Plan{}
	for d, m := range dialects {
		var pairs []string
		for token, v := range m {
			pairs = append(pairs, "{{"+token+"}}", v)
		}
		r := strings.NewReplacer(pairs...)
		plans[d] = Plan{r.Replace(read("events.sql")), r.Replace(read("notices.sql")), r.Replace(read("mail.sql"))}
	}
	return plans
}

var plans = loadPlans()

func Record(ctx context.Context, tx *sql.Tx, dialect, task string, at int64) error {
	p, ok := plans[dialect]
	if !ok {
		return fmt.Errorf("unsupported notification dialect %q", dialect)
	}
	rows, e := tx.QueryContext(ctx, p.events, task, at)
	if e != nil {
		return e
	}
	var events []string
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			rows.Close()
			return e
		}
		events = append(events, id)
	}
	if e = rows.Err(); e != nil {
		rows.Close()
		return e
	}
	if e = rows.Close(); e != nil {
		return e
	}
	for _, id := range events {
		if _, e = tx.ExecContext(ctx, p.notices, id); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, p.mail, id); e != nil {
			return e
		}
	}
	return nil
}
