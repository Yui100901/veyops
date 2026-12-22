// Package gitcheckout defines the source options shared by graph publication,
// admission and execution. Only explicitly selected gitlinks are materialized.
package gitcheckout

import (
	"regexp"
	"strings"

	"github.com/google/uuid"
)

const MaxModules = 8

type Module struct {
	Path         string `json:"path"`
	RepositoryID string `json:"repositoryId"`
}

var component = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func ValidPath(path string) bool {
	if path == "" || len(path) > 512 || strings.Count(path, "/") > 15 {
		return false
	}
	for _, p := range strings.Split(path, "/") {
		if !component.MatchString(p) || len(p) > 128 || strings.HasSuffix(p, ".") {
			return false
		}
	}
	return true
}

// A gitlink is a leaf. Disallow duplicates and parent/child collisions even
// if the file system is case insensitive.
func Modules(source map[string]any) ([]Module, bool) {
	raw, present := source["submodules"]
	if !present {
		return nil, true
	}
	list, ok := raw.([]any)
	if !ok || len(list) > MaxModules {
		return nil, false
	}
	var result []Module
	for _, v := range list {
		row, _ := v.(map[string]any)
		path, _ := row["path"].(string)
		id, _ := row["repositoryId"].(string)
		u, err := uuid.Parse(id)
		if len(row) != 2 || err != nil || u.String() != id || id == source["repositoryId"] || !ValidPath(path) {
			return nil, false
		}
		key := strings.ToLower(path) + "/"
		for _, prev := range result {
			p := strings.ToLower(prev.Path) + "/"
			if strings.HasPrefix(key, p) || strings.HasPrefix(p, key) {
				return nil, false
			}
		}
		result = append(result, Module{path, id})
	}
	return result, true
}
