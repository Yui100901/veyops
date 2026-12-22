package control

import (
	"fmt"
	"github.com/Yui100901/veyops/internal/secrets"
	"regexp"

	"strings"
)

func (q *request) logSecretValues(s logSource) (map[string]string, error) {
	query := "select id,ciphertext,nonce,auth_tag from credentials where id=?"
	args := []any{s.Target.CredentialID}
	if s.Project != "" && s.Service != "" {
		query += ` or id in(select credential_id from project_variables where project_id=? union select v.credential_id from project_environment_set_variables v join project_environment_sets e on e.id=v.environment_set_id where e.project_id=? union select v.credential_id from environment_variables v join environments e on e.id=v.environment_id where e.project_id=? union select credential_id from service_environment_variables where service_id=?)`
		args = append(args, s.Project, s.Project, s.Project, s.Service)
	}
	rows, e := q.rows(query, args...)
	if e != nil {
		return nil, e
	}
	vals := map[string]string{}
	for _, r := range rows {
		v, e := q.api.Vault.Open(secrets.Envelope{Ciphertext: field(r, "ciphertext"), Nonce: field(r, "nonce"), Tag: field(r, "auth_tag")})
		if e != nil {
			return nil, e
		}
		for _, value := range v {
			if value != "" {
				vals[value] = value
			}
		}
	}
	return vals, nil
}

// Match the JavaScript reader's Unicode whitespace around field separators.
// RE2's shorthand alone only recognizes ASCII whitespace.
const logSpace = `[\s\p{Z}\x0b\x{feff}]`

var logFilters = []struct {
	p  *regexp.Regexp
	to string
}{
	{regexp.MustCompile(`(?i)("(?:authorization|password|api[_-]?key|access[_-]?token|refresh[_-]?token|secret|cookie|set-cookie)"` + logSpace + `*:` + logSpace + `*)"(?:\\.|[^"\\])*"`), `${1}"[REDACTED]"`},
	{regexp.MustCompile(`(?i)(\bauthorization` + logSpace + `*[:=]` + logSpace + `*(?:Bearer|Basic)` + logSpace + `+)\S+`), `${1}[REDACTED]`},
	{regexp.MustCompile(`(?im)(\b(?:set-cookie|cookie):[ \t]*).*$`), `${1}[REDACTED]`},
	{regexp.MustCompile(`(?i)((?:https?|postgres(?:ql)?|mysql|rediss?)://[^\s/@:]+:)[^\s/@]+@`), `${1}[REDACTED]@`},
	{regexp.MustCompile(`(?i)((?:password|api[_-]?key|access[_-]?token|secret)` + logSpace + `*[=:]` + logSpace + `*)\S+`), `${1}[REDACTED]`},
}

func redactLogText(text string, patterns [][]byte) string {
	for _, p := range patterns {
		text = strings.ReplaceAll(text, string(p), "[REDACTED]")
	}
	for _, filter := range logFilters {
		text = filter.p.ReplaceAllString(text, filter.to)
	}
	return strings.ReplaceAll(text, "\x00", "�")
}

func cleanLogMessage(text string, patterns [][]byte) string {
	r := []rune(redactLogText(text, patterns))
	if len(r) > 8192 {
		return string(r[:8192]) + "…"
	}
	return string(r)
}
func (q *request) storeLogPage(s logSource, id, name string, p sourcePage, before map[string]string) (bool, error) {
	valid := false
	_, e := q.jobTransaction(func() (any, error) {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		ok, e := q.ownsLogSource(s, now())
		if e != nil || !ok {
			return nil, e
		}
		vals, e := q.logSecretValues(s)
		if e != nil {
			return nil, e
		}
		for k, v := range before {
			vals[k] = v
		}
		patterns := secrets.RedactionPatterns(vals)
		for _, line := range p.Lines {
			hash := selectionHash([]string{s.ID, id, line.Identity})
			key := fmt.Sprintf("%05x%08x%s", line.Sub, line.Ordinal, hash[:51])
			clean := cleanLogMessage(line.Text, patterns)
			result, err := q.exec("insert into service_log_entries(id,source_id,instance_id,instance_name,at,stream,message) values(?,?,?,?,?,?,?) on conflict(id) do nothing", key, s.ID, id, name, line.At, line.Stream, clean)
			if err != nil {
				return nil, err
			}
			if n, err := result.RowsAffected(); err != nil {
				return nil, err
			} else if n > 0 {
				if err = q.attachServiceLog(s, key, line, clean); err != nil {
					return nil, err
				}
			}
		}
		if p.Cursor != (logPosition{}) {
			if _, e = q.exec("insert into service_log_streams(source_id,instance_id,cursor,updated_at) values(?,?,?,?) on conflict(source_id,instance_id) do update set cursor=excluded.cursor,updated_at=excluded.updated_at", s.ID, id, encode(p.Cursor), now()); e != nil {
				return nil, e
			}
		}
		valid = true
		return nil, nil
	})
	return valid, e
}
