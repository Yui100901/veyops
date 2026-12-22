package graphdraft

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// A graph stays in JSON form for projection and storage. Validate it without
// coercion so absent and explicitly null fields remain distinguishable. Only
// schema-defined keys and array indices may appear in a diagnostic path.
type dtoRule func(any) *Issue
type dtoFields map[string]dtoRule

func dtoAt(key string, err *Issue) *Issue {
	if err.Field != "" {
		key += "." + err.Field
	}
	err.Field = key
	return err
}

func dtoObject(required string, fields dtoFields) dtoRule {
	keys := strings.Fields(required)
	ordered := slices.Sorted(maps.Keys(fields))
	return func(v any) *Issue {
		o, ok := v.(Object)
		if !ok || o == nil {
			return &Issue{Message: "须为对象"}
		}
		for k := range o {
			if fields[k] == nil {
				return &Issue{Message: "包含未知字段"}
			}
		}
		for _, key := range keys {
			if _, ok := o[key]; !ok {
				return &Issue{Field: key, Message: "为必填字段"}
			}
		}
		for _, key := range ordered {
			if value, ok := o[key]; ok {
				if err := fields[key](value); err != nil {
					return dtoAt(key, err)
				}
			}
		}
		return nil
	}
}

func dtoList(min, max int, rule dtoRule) dtoRule {
	return func(v any) *Issue {
		items, ok := v.([]any)
		if !ok || items == nil || len(items) < min || len(items) > max {
			return &Issue{Message: fmt.Sprintf("须为包含 %d 到 %d 项的数组", min, max)}
		}
		for i, item := range items {
			if err := rule(item); err != nil {
				return dtoAt(strconv.Itoa(i), err)
			}
		}
		return nil
	}
}

func dtoUnique(min, max int, rule dtoRule) dtoRule {
	validate := dtoList(min, max, rule)
	return func(v any) *Issue {
		if err := validate(v); err != nil {
			return err
		}
		seen := map[string]bool{}
		for i, item := range v.([]any) {
			s, ok := item.(string)
			if !ok || seen[s] {
				return &Issue{Field: strconv.Itoa(i), Message: "须为不重复的字符串"}
			}
			seen[s] = true
		}
		return nil
	}
}

func dtoNullable(rule dtoRule) dtoRule {
	return func(v any) *Issue {
		if v == nil {
			return nil
		}
		return rule(v)
	}
}

func dtoBlank(rule dtoRule) dtoRule {
	return func(v any) *Issue {
		if v == "" {
			return nil
		}
		return rule(v)
	}
}

func dtoOneOf(options ...string) dtoRule {
	return func(v any) *Issue {
		s, ok := v.(string)
		if !ok || !slices.Contains(options, s) {
			return &Issue{Message: "不在允许的选项中"}
		}
		return nil
	}
}

func dtoInt(min, max int) dtoRule {
	return func(v any) *Issue {
		switch n := v.(type) {
		case int: // In-memory template expansion.
			if n >= min && n <= max {
				return nil
			}
		case float64:
			if n >= float64(min) && n <= float64(max) && n == math.Trunc(n) {
				return nil
			}
		}
		return &Issue{Message: fmt.Sprintf("须为 %d 到 %d 的整数", min, max)}
	}
}

func dtoText(min, max int) dtoRule {
	return func(v any) *Issue {
		s, ok := v.(string)
		size := utf8.RuneCountInString(s)
		if !ok || size < min || size > max {
			return &Issue{Message: fmt.Sprintf("须为 %d 到 %d 个字符的字符串", min, max)}
		}
		return nil
	}
}

func dtoMatches(expression string) dtoRule {
	re := regexp.MustCompile(expression)
	return func(v any) *Issue {
		s, ok := v.(string)
		if !ok || !re.MatchString(s) {
			return &Issue{Message: "格式无效"}
		}
		return nil
	}
}

func dtoNotBlank(max int) dtoRule {
	text := dtoText(1, max)
	return func(v any) *Issue {
		if err := text(v); err != nil {
			return err
		}
		if dtoNonBlank(v) != nil {
			return &Issue{Message: "不能只包含空白字符"}
		}
		return nil
	}
}

func graphUUID(v any) bool {
	s, ok := v.(string)
	if !ok || len(s) != 36 {
		return false
	}
	id, err := uuid.Parse(s)
	return err == nil && (id == uuid.Nil || id == uuid.Max || id.Variant() == uuid.RFC4122 && id.Version() >= 1 && id.Version() <= 8)
}

func safeGraphID(id string) bool {
	return dtoID(id) == nil && id != "__proto__" && id != "prototype" && id != "constructor"
}

func dtoUUID(v any) *Issue {
	if !graphUUID(v) {
		return &Issue{Message: "须为有效的 UUID"}
	}
	return nil
}
func dtoBool(v any) *Issue {
	if _, ok := v.(bool); !ok {
		return &Issue{Message: "须为布尔值"}
	}
	return nil
}
func dtoRecord(v any) *Issue {
	if m, ok := v.(Object); !ok || m == nil {
		return &Issue{Message: "须为对象"}
	}
	return nil
}
func dtoAny(any) *Issue { return nil }

var (
	dtoNonBlank = dtoMatches("[^\\s\\p{Z}\\x0b\\x{feff}]")
	dtoName     = func(v any) *Issue {
		if name, ok := v.(string); ok && strings.ContainsRune(name, 0) {
			return &Issue{Message: "名称不能包含空字符"}
		}
		return dtoNotBlank(100)(v)
	}
	dtoID           = dtoMatches("^[A-Za-z0-9_-]{1,64}$")
	dtoReference    = dtoMatches("^[A-Za-z_][A-Za-z0-9_-]{0,63}$")
	dtoVariable     = dtoMatches("^[A-Za-z_][A-Za-z0-9_]{0,127}$")
	dtoCommit       = dtoMatches("(?i)^(?:[0-9a-f]{40}|[0-9a-f]{64})$")
	dtoModel        = dtoOneOf("FLOW_V2")
	dtoArtifactType = dtoOneOf("FILE", "DIRECTORY", "DOCKER_IMAGE")
	dtoTargetFact   = dtoOneOf("OS", "PACKAGE_MANAGER")
	dtoConditionKey = dtoNullable(dtoOneOf("input", "commitSha"))
	dtoLocation     = dtoOneOf("TARGET", "MANAGER")
	dtoTimeout      = dtoInt(1, 7200)
	dtoCommand      = dtoText(0, 65536)
	dtoPath         = dtoText(0, 1024)
	dtoRefKind      = dtoOneOf("BRANCH", "COMMIT", "TAG")
	dtoRefValue     = dtoText(1, 255)
)

// Simplified starts use a discriminated environment entry list. Empty
// selections are editable placeholders; publication checks completeness.
var (
	dtoEnvironmentSet = dtoObject("kind environmentSetId", dtoFields{
		"kind": dtoOneOf("SET"), "environmentSetId": dtoBlank(dtoUUID),
	})
	dtoEnvironmentFile = dtoObject("kind sourceId path", dtoFields{
		"kind": dtoOneOf("FILE"), "sourceId": dtoBlank(dtoID), "path": dtoPath,
	})
	dtoEnvironmentVariable = dtoObject("kind key", dtoFields{
		"kind": dtoOneOf("VARIABLE"), "key": dtoBlank(dtoVariable), "value": dtoCommand, "credentialId": dtoUUID,
	})
)

func dtoEnvironmentEntry(v any) *Issue {
	o, _ := v.(Object)
	switch o["kind"] {
	case "SET":
		return dtoEnvironmentSet(o)
	case "FILE":
		return dtoEnvironmentFile(o)
	case "VARIABLE":
		return dtoEnvironmentVariable(o)
	}
	return &Issue{Field: "kind", Message: "请选择环境集合、文件或变量"}
}

var dtoStart = dtoObject("", dtoFields{
	"environmentRoleId": dtoText(1, 64), "allowedSources": dtoUnique(0, len(entrySources), dtoOneOf(entrySources...)),
	"parameters": dtoList(0, 12, dtoObject("key kind", dtoFields{
		"key": dtoText(1, 64), "kind": dtoOneOf("TEXT", "SELECT", "BOOLEAN", "NUMBER"), "label": dtoText(0, 80), "help": dtoText(0, 240),
		"options": dtoUnique(1, 20, dtoText(1, 80)), "maxLength": dtoInt(1, 500), "required": dtoBool, "useVariable": dtoBool,
		"defaultValue": func(v any) *Issue {
			if _, ok := v.(float64); ok {
				return nil
			}
			if _, ok := v.(bool); ok {
				return nil
			}
			return dtoText(0, 500)(v)
		},
	})),
	"scheduling": dtoObject("mode", dtoFields{
		"mode":           dtoOneOf("PARALLEL", "FIFO", "LATEST", "CANCEL_SAFE"),
		"scope":          dtoOneOf("FLOW", "REF", "TARGET", "REF_TARGET"),
		"pushes":         dtoOneOf("HEAD", "EACH"),
		"timeoutSeconds": dtoInt(1, 604800),
	}),
	"deployment": dtoObject("", dtoFields{
		"scope": dtoMatches("^[a-zA-Z0-9_-]{1,64}$"), "writeNodeId": dtoID, "verificationNodeId": dtoID,
		"sourcePolicy": dtoOneOf("SAME_REF", "SUBMISSION"),
	}),
	"workspaceRebuild": dtoBool,
	"sources": dtoList(0, 20, dtoObject("id", dtoFields{
		"id": dtoID, "repositoryId": dtoUUID,
		"lfs":        dtoBool,
		"submodules": dtoList(0, 8, dtoObject("", dtoFields{"path": dtoText(0, 512), "repositoryId": dtoUUID})),
		"ref":        dtoObject("kind value", dtoFields{"kind": dtoRefKind, "value": dtoRefValue}),
	})),
	"execution": dtoObject("", dtoFields{
		"serverId": dtoUUID, "serverIds": dtoUnique(0, 100, dtoUUID),
	}),
	"release": dtoObject("", dtoFields{
		"serviceId": dtoUUID, "artifactId": dtoUUID, "artifactDefinitionId": dtoUUID,
		"pathArtifactDefinitionId": dtoUUID, "composeArtifactDefinitionId": dtoUUID,
		"artifactSource": dtoOneOf("RUN_PARAMETER"), "useUpstreamArtifact": dtoBool,
		"allowArtifactOverride": dtoBool, "imageId": dtoID, "imageIds": dtoUnique(0, 20, dtoID),
		"upstreamArtifactName": dtoText(0, 255),
		"compose":              dtoObject("path", dtoFields{"sourceId": dtoID, "path": dtoText(1, 1024)}),
	}),
	"artifacts": dtoList(0, 20, dtoObject("artifactDefinitionId", dtoFields{
		"key": dtoMatches("^[A-Z][A-Z0-9_]{0,63}$"), "artifactDefinitionId": dtoUUID,
		"source": dtoOneOf("CURRENT", "FIXED", "UPSTREAM", "RUN_PARAMETER"), "artifactId": dtoUUID, "consumerNodeId": dtoID, "defaultArtifactId": dtoUUID,
	})),
	"environmentEntries": dtoList(0, 40, dtoEnvironmentEntry),
	"environmentSetId":   dtoUUID,
	"variables": dtoList(0, 100, dtoObject("key", dtoFields{
		"key": dtoVariable, "allowOverride": dtoBool, "value": dtoCommand, "credentialId": dtoUUID,
	})),
	"dotenv": dtoObject("sourceId path", dtoFields{"sourceId": dtoID, "path": dtoText(1, 1024)}),
})

var dtoFinish = dtoObject("", dtoFields{
	"workspaceRetention": dtoOneOf("ALWAYS_CLEAN", "KEEP_ON_FAILURE", "ALWAYS_KEEP"),
	"artifacts": dtoList(0, 20, dtoObject("artifactDefinitionId", dtoFields{
		"artifactDefinitionId": dtoUUID, "buildNodeId": dtoID, "pushRegistryId": dtoUUID, "pushRepository": dtoText(1, 255),
	})),
	// Historical output declarations can still be opened and edited.
	"saveWorkspace": dtoBool, "workspaceDefinitionId": dtoUUID,
	"pathArtifactDefinitionIds": dtoUnique(0, 20, dtoUUID),
	"images": dtoList(0, 20, dtoObject("id name source", dtoFields{
		"id": dtoID, "name": dtoText(0, 255), "artifactDefinitionId": dtoUUID,
		"source": dtoOneOf("BUILT_IN", "WORKSPACE", "REGISTRY"), "reference": dtoText(1, 512),
		"registryId": dtoUUID, "buildNodeId": dtoID, "composePath": dtoText(1, 1024), "composeArtifactDefinitionId": dtoUUID,
	})),
	"requireRelease": dtoOneOf("ACTIVATED", "HEALTHY"),
})
