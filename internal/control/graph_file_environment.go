package control

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/Yui100901/veyops/internal/gitmetadata"
	"github.com/Yui100901/veyops/internal/targetgit"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/Yui100901/veyops/internal/transport"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

type graphFileRequest struct {
	index        int
	source, path string
}
type graphFileWriter struct {
	index  int
	source string
	secret bool
}
type graphFilePlan struct {
	requests []graphFileRequest
	writers  map[string][]graphFileWriter
}

func requestedGraphFiles(in graphStart, config object) (*graphFilePlan, error) {
	files := &graphFilePlan{writers: map[string][]graphFileWriter{}}
	add := func(index int, entry object) error {
		if in.triggerType != "" || in.gitRule != nil || in.gitValidation {
			return reject(400, "自动执行不能使用仓库变量文件")
		}
		id := field(entry, "sourceId")
		loc, err := targetgit.EnvironmentPath(field(entry, "path"))
		if err != nil || id == "" || findObject(items(config["sources"]), "id", id) == nil || !known(entry, "kind", "sourceId", "path") {
			return reject(400, "请选择有效的变量文件和对应源码项")
		}
		files.requests = append(files.requests, graphFileRequest{index, id, loc})
		return nil
	}
	if config["dotenv"] != nil {
		if config["environmentEntries"] != nil {
			return nil, reject(400, "请统一使用环境变量列表")
		}
		// The legacy file precedes even project variables.
		if err := add(-2, obj(config["dotenv"])); err != nil {
			return nil, err
		}
	}
	entries := items(config["environmentEntries"])
	if len(entries) > 40 {
		return nil, reject(400, "开始节点的环境变量列表过长")
	}
	for index, item := range entries {
		if at(item, "kind") == "FILE" {
			if err := add(index, obj(item)); err != nil {
				return nil, err
			}
		}
	}
	if len(files.requests) == 0 {
		return nil, nil
	}
	return files, nil
}

// Historical execution never follows the current tip. Only the prior
// artifact's uniquely identified source is eligible for a file read.
func (p *graphFilePlan) historyBindings(git []object, history object) ([]object, error) {
	if history == nil {
		return git, nil
	}
	var result []object
	for _, b := range git {
		if !slices.ContainsFunc(p.requests, func(x graphFileRequest) bool { return b["id"] == x.source }) {
			continue
		}
		var matches []string
		for _, item := range items(history["sources"]) {
			if at(item, "repositoryId") == at(b, "source", "repositoryId") {
				matches = append(matches, field(obj(item), "commitSha"))
			}
		}
		if len(matches) != 1 || !objectID.MatchString(matches[0]) {
			return nil, reject(409, "历史工作区不能唯一定位变量文件的仓库和提交")
		}
		b["mode"], b["selected"] = "COMMIT", matches[0]
		result = append(result, b)
	}
	return result, nil
}

// Probe outside database transactions. Discard cleartext before retaining a
// pin in request memory. The authenticated command worker reads the blob anew.
func (pin *graphGitPin) inspectFiles(c *transport.SSHClient, requests []graphFileRequest, checkout object, remote gitmetadata.Repository, guard func() error) error {
	for _, file := range requests {
		if file.source != checkout["id"] {
			continue
		}
		var binding taskworker.GraphCheckout
		if json.Unmarshal([]byte(encode(checkout)), &binding) != nil {
			return reject(400, "源码绑定无效")
		}
		if err := guard(); err != nil {
			return err
		}
		source := binding.Source
		values, err := targetgit.EnvironmentWithIdentity(c, source.Access.URL, remote.User, remote.Password, source.CommitSHA, file.path, remote.SSH)
		if err != nil {
			return reject(400, "已确认的源码缺少有效的变量文件，请检查 UTF-8 格式和 64 KiB 大小限制")
		}
		if pin.files == nil {
			pin.files = map[int]taskworker.GraphEnvironmentFile{}
		}
		pin.files[file.index] = taskworker.GraphEnvironmentFile{Checkout: binding, Path: file.path, Keys: slices.Sorted(maps.Keys(values))}
	}
	return nil
}

// Merge per target, keeping the shared batch source immutable. All file
// values are sensitive, including simple strings. Only final writers reach
// the command and no file value may be used for conditional routing.
func (p *graphFilePlan) bind(plan, base object, entries []any, pin graphGitPin) (object, []any, error) {
	if p == nil {
		return base, entries, nil
	}
	env := maps.Clone(base)
	entries = slices.Clone(entries)
	for _, field := range []string{"variables", "secretVariables", "secretScopes", "secretCredentialNonces"} {
		if m := obj(base[field]); m != nil {
			env[field] = maps.Clone(m)
		}
	}
	files := make([]taskworker.GraphEnvironmentFile, 0, len(p.requests))
	winners := map[int]int{}
	sources := map[string]object{}
	for _, raw := range items(base["variableSources"]) {
		sources[field(obj(raw), "key")] = obj(raw)
	}
	writers := map[string][]graphFileWriter{}
	for _, req := range p.requests {
		f, ok := pin.files[req.index]
		if !ok || f.Checkout.ID != req.source || f.Path != req.path {
			return nil, nil, reject(409, "环境文件来源已变化，请重新预览")
		}
		summary := object{"repositoryId": f.Checkout.Source.RepositoryID, "commitSha": f.Checkout.Source.CommitSHA, "path": f.Path}
		if req.index < 0 {
			plan["dotenv"] = summary
		} else {
			summary["kind"] = "FILE"
			entries[req.index] = summary
		}
		for _, key := range f.Keys {
			if findObject(items(env["runtimeInputs"]), "key", key) != nil {
				return nil, nil, reject(400, "仓库文件与运行参数同名，请调整变量名")
			}
			if writers[key] == nil {
				writers[key] = slices.Clone(p.writers[key])
			}
			writers[key] = append(writers[key], graphFileWriter{req.index, "FILE", true})
		}
		winners[req.index] = len(files)
		f.Keys = []string{}
		files = append(files, f)
	}
	for _, key := range slices.Sorted(maps.Keys(writers)) {
		layers := writers[key]
		slices.SortStableFunc(layers, func(a, b graphFileWriter) int { return a.index - b.index })
		latest := layers[len(layers)-1]
		summary := object{"key": key, "source": latest.source, "isSecret": latest.secret}
		if len(layers) > 1 {
			var overridden []any
			for _, old := range layers[:len(layers)-1] {
				overridden = append(overridden, old.source)
			}
			summary["overriddenSources"] = overridden
		}
		sources[key] = summary
		if latest.source == "FILE" {
			i := winners[latest.index]
			files[i].Keys = append(files[i].Keys, key)
			for _, field := range []string{"variables", "secretVariables", "secretScopes", "secretCredentialNonces"} {
				delete(obj(env[field]), key)
			}
		}
	}
	order := collate.New(language.AmericanEnglish)
	var sorted []any
	for _, key := range slices.SortedFunc(maps.Keys(sources), order.CompareString) {
		sorted = append(sorted, sources[key])
	}
	env["variableSources"] = sorted
	env["fileBindings"] = files
	if entries != nil {
		pins := []object{}
		for _, file := range files {
			pins = append(pins, object{"repositoryId": file.Checkout.Source.RepositoryID, "commitSha": file.Checkout.Source.CommitSHA, "path": file.Path, "keys": file.Keys})
		}
		plan["environmentFiles"] = pins
	}
	plan["environment"] = env
	return env, entries, nil
}
