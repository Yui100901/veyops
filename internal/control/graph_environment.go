package control

import (
	"database/sql"
	"errors"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
	"maps"
	"slices"
	"strings"
)

// Only credential references and revisions are frozen. The last writer wins
// across project, selected sets and inline entries, including changes between
// secret and ordinary values. Never leave a shadowed value in the snapshot.
func (q *request) controlRunEnvironment(project, slug string, config object) (object, []any, error) {
	return q.graphEnvironmentLayers(project, slug, config, nil)
}
func (q *request) graphEnvironmentLayers(project, slug string, config object, files *graphFilePlan) (object, []any, error) {
	if files == nil && config["dotenv"] != nil {
		return nil, nil, controlRunUnavailable()
	}
	position := -1
	vars, refs, nonces, scopes := object{}, object{}, object{}, object{}
	sources := map[string]object{}
	ordered := config["environmentEntries"] != nil
	var summaries, tail []any
	setValue := func(key, source, value, credential, scope string) error {
		if !variableName.MatchString(key) || strings.HasPrefix(strings.ToUpper(key), "VEYOPS_") || slices.Contains([]string{"__proto__", "prototype", "constructor"}, key) {
			return reject(400, "变量名无效或已保留")
		}
		delete(vars, key)
		delete(refs, key)
		delete(nonces, key)
		delete(scopes, key)
		if credential != "" {
			var nonce string
			types := externalVariableTypes
			if source != "NODE" {
				types = "('ENVIRONMENT_VARIABLE','API_KEY','API_SECRET','CUSTOM_SECRET','USERNAME_PASSWORD')"
			}
			err := q.row("select nonce from credentials where id=? and status='ACTIVE' and type in "+types, credential).Scan(&nonce)
			if errors.Is(err, sql.ErrNoRows) || err == nil && nonce == "" {
				return reject(400, "流程变量的凭据不可用")
			}
			if err != nil {
				return err
			}
			refs[key], nonces[key], scopes[key] = credential, nonce, scope
		} else {
			if !validText(value, 0, 65536) || strings.ContainsRune(value, 0) || source == "NODE" && redactLogText(value, nil) != value {
				return reject(400, "开始节点普通变量无效")
			}
			vars[key] = value
		}
		if files != nil {
			files.writers[key] = append(files.writers[key], graphFileWriter{position, source, credential != ""})
		}
		summary := object{"key": key, "source": source, "isSecret": credential != ""}
		if !ordered && source == "NODE" {
			delete(sources, key)
			tail = append(tail, summary)
			return nil
		}
		if old := sources[key]; old != nil {
			summary["overriddenSources"] = append(items(old["overriddenSources"]), old["source"])
		}
		sources[key] = summary
		return nil
	}
	apply := func(rows []object, source, scope string) error {
		for _, row := range rows {
			key := field(row, "key")
			if strings.HasPrefix(strings.ToUpper(key), "VEYOPS_") {
				continue
			}
			credential := field(row, "credential_id")
			if (row["is_secret"] == int64(1)) != (credential != "") {
				return reject(400, "变量的敏感标记与凭据不匹配")
			}
			if err := setValue(key, source, field(row, "value_text"), credential, scope); err != nil {
				return err
			}
		}
		return nil
	}
	if project != "" {
		vars["VEYOPS_PROJECT_ID"], vars["VEYOPS_PROJECT_SLUG"] = project, slug
		for key := range vars {
			sources[key] = object{"key": key, "source": "SYSTEM", "isSecret": false}
		}
		rows, err := q.projectVars(project)
		if err != nil {
			return nil, nil, err
		}
		if err = apply(rows, "PROJECT", "PROJECT"); err != nil {
			return nil, nil, err
		}
	}
	entries := items(config["variables"])
	if ordered {
		if config["environmentSetId"] != nil || config["variables"] != nil {
			return nil, nil, reject(400, "请统一使用环境变量列表")
		}
		entries = items(config["environmentEntries"])
		summaries = []any{}
	} else if id := config["environmentSetId"]; id != nil {
		entries = append([]any{object{"kind": "SET", "environmentSetId": id}}, entries...)
	}
	env := object{}
	for i, raw := range entries {
		position = i
		entry := obj(raw)
		if entry["kind"] == "SET" {
			id := field(entry, "environmentSetId")
			set, err := q.environment(project, id, false)
			if err != nil {
				return nil, nil, err
			}
			if set["archivedAt"] != nil {
				return nil, nil, reject(409, "项目变量集合已归档")
			}
			rows, err := q.rows("select key,value_text,is_secret,credential_id from project_environment_set_variables where environment_set_id=? order by key", id)
			if err != nil {
				return nil, nil, err
			}
			if err = apply(rows, "ENVIRONMENT_SET", id); err != nil {
				return nil, nil, err
			}
			summary := selectFields(set, "id", "name", "revision")
			env["environmentSet"] = maps.Clone(summary)
			if ordered {
				summary["kind"] = "SET"
				summaries = append(summaries, summary)
			}
			continue
		}
		if ordered && entry["kind"] == "FILE" && files != nil {
			summaries = append(summaries, nil)
			continue
		}
		if ordered && entry["kind"] != "VARIABLE" {
			return nil, nil, controlRunUnavailable()
		}
		key := field(entry, "key")
		value, hasValue := entry["value"].(string)
		credential := field(entry, "credentialId")
		if hasValue == (credential != "") || entry["credentialId"] != nil && credential == "" || entry["value"] != nil && !hasValue {
			return nil, nil, reject(400, "请为变量指定普通值或凭据")
		}
		if err := setValue(key, "NODE", value, credential, "NODE"); err != nil {
			return nil, nil, err
		}
		if ordered {
			summaries = append(summaries, object{"kind": "VARIABLE", "key": key, "isSecret": credential != ""})
		}
	}
	order := collate.New(language.AmericanEnglish)
	out := make([]any, 0, len(sources)+len(tail))
	for _, key := range slices.SortedFunc(maps.Keys(sources), order.CompareString) {
		out = append(out, sources[key])
	}
	env["variables"], env["secretVariables"], env["variableSources"] = vars, refs, append(out, tail...)
	if !ordered || len(entries) > 0 || len(refs) > 0 {
		env["secretCredentialNonces"] = nonces
	}
	if len(refs) > 0 {
		env["secretScopes"] = scopes
	}
	return env, summaries, nil
}
