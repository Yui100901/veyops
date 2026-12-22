package graphdraft

import "github.com/Yui100901/veyops/internal/flowsteps"

// GraphField and the legacy action shapes are also needed for validating
// historical definitions supplied without a canvas. They do not re-enable
// legacy port bindings on a FLOW_V2 draft.
var dtoPorts = dtoList(0, 30, dtoObject("id name type", dtoFields{
	"id": dtoID, "name": dtoName, "referenceName": dtoReference, "exportName": dtoReference,
	"type": dtoOneOf("TEXT", "NUMBER", "BOOLEAN", "REPOSITORY", "GIT_REF", "GIT_FETCH_MODE", "ENVIRONMENT",
		"ENVIRONMENT_SET", "SERVICE", "TARGETS", "ARTIFACT", "PATH", "IMAGE", "WORKSPACE", "SOURCE",
		"RELEASE", "REVIEW", "REPORT", "CREDENTIAL", "VARIABLES"),
	"required": dtoBool, "multiple": dtoBool, "runtimeOverride": dtoBool,
	"purpose": dtoOneOf("BUILD_TARGETS", "RELEASE_TARGETS"), "defaultValue": dtoAny, "options": dtoAny,
	"selection": dtoOneOf("LATEST_COMPATIBLE"), "artifactType": dtoArtifactType, "source": dtoOneOf("CURRENT_RUN"),
}))

var dtoArtifacts = dtoList(0, 30, dtoObject("name type", dtoFields{
	"id": dtoID, "name": dtoName, "referenceName": dtoText(0, 64), "type": dtoArtifactType,
	"collection": dtoOneOf("WORK_DIRECTORY", "PATH"), "excludePaths": dtoList(0, 100, dtoPath),
	"path": dtoPath, "pathInput": dtoID, "imageReference": dtoText(0, 512), "required": dtoBool,
	"persist": dtoBool, "composeFilePath": dtoPath,
}))

var dtoReports = dtoList(1, 2, dtoObject("format path", dtoFields{
	"format": dtoOneOf("JUNIT", "COBERTURA"), "path": dtoText(1, 300), "required": dtoBool,
}))

var dtoRetry = dtoObject("safeToRepeat count backoffSeconds exitCodes", dtoFields{
	"safeToRepeat": func(v any) *Issue {
		if v != true {
			return &Issue{Message: "请先确认命令无外部副作用且可重复执行"}
		}
		return nil
	},
	"count": dtoInt(1, 3), "backoffSeconds": dtoInt(1, 60),
	"exitCodes": func(v any) *Issue {
		if issue := dtoList(1, 8, dtoInt(1, 124))(v); issue != nil {
			return issue
		}
		seen := map[any]bool{}
		for _, code := range v.([]any) {
			if seen[code] {
				return &Issue{Message: "退出码不能重复"}
			}
			seen[code] = true
		}
		return nil
	},
})

var dtoBuild = dtoObject("", dtoFields{
	"dependencyCache": dtoObject("tool toolchain lockFile maxMiB expireDays", dtoFields{
		"tool": dtoOneOf("NPM", "MAVEN", "NUGET"), "toolchain": dtoText(1, 80), "lockFile": dtoText(1, 300),
		"maxMiB": dtoInt(1, 256), "expireDays": dtoInt(1, 90),
	}),
	"reports":      dtoReports,
	"retry":        dtoRetry,
	"dependencies": dtoNullable(dtoUnique(0, 8, dtoMatches("^[a-z][a-z0-9-]{0,31}$"))),
	"repositoryId": dtoUUID, "branch": dtoRefValue, "commitSha": dtoCommit,
	"buildLocation": dtoLocation, "artifactType": dtoOneOf("FILE", "DOCKER_IMAGE"),
	"buildImage": dtoText(0, 200), "repoPath": dtoText(0, 300), "installCommand": dtoCommand,
	"buildCommand": dtoCommand, "outputPath": dtoText(0, 300), "dockerfilePath": dtoText(0, 300),
	"timeout": dtoTimeout, "imageRepository": dtoText(0, 250), "registryId": dtoUUID, "artifacts": dtoArtifacts,
})

var dtoDeploy = dtoObject("", dtoFields{
	"method": dtoOneOf("FILE", "COMPOSE"), "artifactPath": dtoPath, "deployPath": dtoPath,
	"composeSource": dtoObject("kind", dtoFields{
		"kind": dtoOneOf("ARTIFACT", "REPOSITORY_FILE"), "repositoryId": dtoUUID, "commitSha": dtoCommit, "path": dtoText(1, 300),
	}),
	"composeFilePath": dtoText(0, 300), "startCommand": dtoCommand, "stopCommand": dtoCommand, "healthCheckCommand": dtoCommand,
})

func dtoOperation(v any) *Issue {
	name, _ := v.(string)
	if dtoReservedNodeType(v) == nil || !flowsteps.Known(name) {
		return &Issue{Message: "不在允许的选项中"}
	}
	return nil
}

var dtoReservedNodeType = dtoOneOf("START", "END", "CONDITION", "SWITCH", "FUNCTION")

var dtoNode = dtoObject("id name type", dtoFields{
	"operationCall": dtoObject("operationId revision parameters outputs", dtoFields{"operationId": dtoID, "revision": dtoInt(1, 2147483647), "parameters": dtoRecord, "outputs": dtoRecord, "sceneId": dtoID}),
	"resourceQuery": dtoObject("", dtoFields{"roleId": dtoText(1, 64),
		"grantId": dtoUUID, "nodeId": dtoID, "field": dtoVariable, "maxAgeSeconds": dtoInt(1, 86400), "windowSeconds": dtoInt(1, 86400), "limit": dtoInt(1, 100),
		"level": dtoOneOf("TRACE", "DEBUG", "INFO", "WARN", "ERROR", "FATAL"), "contains": dtoNotBlank(80), "aggregate": dtoOneOf("MIN", "MAX", "AVG", "LAST"),
	}),
	"resourceSignal": dtoObject("queryId ruleKey title", dtoFields{"queryId": dtoID, "ruleKey": dtoVariable, "title": dtoNotBlank(100), "recipientIds": dtoUnique(1, 10, dtoID)}),
	"resourceAction": dtoObject("capability parameters timeoutSeconds", dtoFields{"roleId": dtoText(1, 64),
		"grantId": dtoUUID, "target": dtoObject("", dtoFields{"nodeId": dtoID, "groupId": dtoID, "dynamic": dtoObject("typeId groupId", dtoFields{"typeId": dtoID, "groupId": dtoID, "tags": dtoUnique(0, 20, dtoText(1, 64))})}),
		"capability": dtoObject("key version", dtoFields{"key": dtoText(1, 64), "version": dtoInt(1, 2147483647)}),
		"parameters": dtoRecord, "policy": dtoRecord, "timeoutSeconds": dtoInt(1, 604800), "outputField": dtoVariable,
	}),
	"confirmation": dtoObject("prompt role timeoutSeconds", dtoFields{
		"prompt": dtoNotBlank(500), "role": dtoOneOf("ADMIN", "OPERATOR"), "independent": dtoBool, "timeoutSeconds": dtoInt(1, 604800), "userIds": dtoUnique(1, 20, dtoID),
	}),
	"iteration": dtoObject("maxAttempts intervalSeconds probe key op value", dtoFields{
		"maxAttempts": dtoInt(1, flowsteps.MaxRounds), "intervalSeconds": dtoInt(1, 3600),
		"probe": dtoObject("type", dtoFields{"type": dtoOperation, "stepVersion": dtoInt(1, 2147483647), "settings": dtoRecord}),
		"items": dtoList(1, flowsteps.MaxRounds, dtoAny), "key": dtoVariable, "op": dtoOneOf("EQ", "NE", "GT", "GTE", "LT", "LTE"), "value": dtoText(0, 500),
	}),
	"reads":    dtoList(0, 16, dtoObject("as from key type onMissing", dtoFields{"as": dtoVariable, "from": dtoOneOf("STEP", "PARAMETER", "PROJECT", "EVENT", "SYSTEM"), "key": dtoVariable, "nodeId": dtoID, "type": dtoOneOf("TEXT", "NUMBER", "BOOLEAN"), "onMissing": dtoOneOf("FAIL", "OMIT", "ROUTE")})),
	"settings": dtoRecord, "stepVersion": dtoInt(1, 2147483647),
	"id": dtoID, "name": dtoName, "model": dtoModel, "referenceName": dtoReference,
	"type": func(v any) *Issue {
		if dtoReservedNodeType(v) == nil {
			return nil
		}
		return dtoOperation(v)
	},
	"contract": dtoOneOf("PRESET"), "buildLocation": dtoOneOf("INHERIT", "MANAGER", "TARGET"),
	"sameHostRelease": dtoBool, "start": dtoStart, "finish": dtoFinish, "operation": dtoOperation,
	"declaredPorts": dtoBool, "inputDefaults": dtoRecord, "environmentDefaults": dtoRecord,
	"moduleId": dtoText(0, 80), "moduleVersion": dtoInt(1, 2147483647), "inputs": dtoPorts, "outputs": dtoPorts,
	"build": dtoBuild, "deploy": dtoDeploy, "healthCheck": dtoObject("", dtoFields{
		"command": dtoCommand, "timeoutSeconds": dtoInt(1, 180), "requireHealthy": dtoBool,
	}),
	"registerArtifacts": dtoObject("artifacts", dtoFields{"artifacts": dtoArtifacts}),
	"loadEnvironment": dtoObject("", dtoFields{
		"envFile": dtoPath, "directory": dtoPath, "required": dtoBool,
		"pathRule": dtoObject("key paths", dtoFields{"key": dtoID, "paths": dtoRecord}),
	}),
	"environmentSet": dtoObject("mode", dtoFields{
		"mode": dtoOneOf("NONE", "FIXED", "INPUT"), "environmentSetId": dtoUUID, "fieldId": dtoID,
	}),
	"message": dtoNotBlank(2000),
	"condition": dtoObject("value", dtoFields{
		"key": dtoConditionKey, "targetFact": dtoTargetFact, "parameterKey": dtoVariable, "value": dtoText(0, 2000),
	}),
	"branch": dtoObject("cases", dtoFields{
		"targetFact": dtoTargetFact, "parameterKey": dtoVariable,
		"cases": dtoList(1, 10, dtoObject("id value", dtoFields{"id": dtoID, "value": dtoText(0, 500), "label": dtoText(0, 100), "op": dtoOneOf("EQ", "NE", "GT", "GTE", "LT", "LTE", "QUALITY")})),
	}),
	"switch": dtoObject("cases", dtoFields{
		"key": dtoConditionKey, "targetFact": dtoTargetFact, "parameterKey": dtoVariable, "cases": dtoUnique(1, 10, dtoText(0, 500)),
	}),
	"delaySeconds": dtoInt(1, 86400),
	"approval":     dtoObject("", dtoFields{"timeoutSeconds": dtoInt(1, 604800), "releaseNodeId": dtoID, "buildNodeId": dtoID}),
	"checkout": dtoObject("", dtoFields{
		"repositoryId": dtoUUID, "mode": dtoRefKind, "branch": dtoRefValue, "tag": dtoRefValue, "commitSha": dtoCommit, "fullClone": dtoBool,
	}),
	"shell": dtoObject("", dtoFields{
		"reports":  dtoReports,
		"retry":    dtoRetry,
		"serverId": dtoUUID, "command": dtoCommand, "location": dtoLocation, "timeout": dtoTimeout,
		"directory": dtoPath, "artifactPath": dtoPath, "continueOnFailure": dtoBool, "params": dtoPorts,
		"outputs": dtoPorts, "artifacts": dtoArtifacts,
	}),
	"flowId":   dtoID,
	"position": dtoObject("x y", dtoFields{"x": dtoInt(0, 30000), "y": dtoInt(0, 30000)}),
})

func dtoGraphNode(v any) *Issue {
	n, _ := v.(Object)
	err := dtoNode(n)
	if err == nil && n["type"] == "FUNCTION" && n["operation"] == nil {
		err = &Issue{Field: "operation", Message: "功能节点必须选择执行方式"}
	}
	if err != nil && safeGraphID(str(n, "id")) {
		err.Node = str(n, "id")
	}
	return err
}

var dtoEdge = dtoObject("from to", dtoFields{
	"from": dtoID, "to": dtoID, "when": dtoMatches("^(?:TRUE|FALSE|DEFAULT|CASE:[A-Za-z0-9_-]{1,64}|SUCCESS|PARTIAL_SUCCESS)$"),
})

func dtoFlowConfig(required string, fields dtoFields) dtoRule {
	fields["serviceId"] = dtoNullable(dtoUUID)
	for _, key := range []string{"inputBindings", "outputBindings", "environmentBindings", "edgeSelections"} {
		fields[key] = dtoNullable(dtoRecord)
	}
	return dtoObject(required, fields)
}

var dtoLegacyFlows = dtoList(1, 50, dtoFlowConfig("id name nodes edges", dtoFields{
	"model": dtoModel, "id": dtoID, "name": dtoName,
	"nodes": dtoList(2, 100, dtoGraphNode), "edges": dtoList(1, 300, dtoEdge),
}))

var dtoCanvas = dtoObject("nodes edges endpoints templates", dtoFields{
	"model":     dtoModel,
	"nodes":     dtoList(0, 500, dtoGraphNode),
	"edges":     dtoList(0, 1500, dtoEdge),
	"endpoints": dtoList(0, 50, dtoFlowConfig("startId endId", dtoFields{"startId": dtoID, "endId": dtoID})),
	"templates": dtoList(0, 100, dtoGraphNode),
})

// ValidateDraftDTO enforces the HTTP input contract separately from editing
// diagnostics. When a canvas is present flows are an untrusted projection and
// must be ignored, including any historical module metadata they contain.
func ValidateDraftDTO(definition Object) error {
	for key := range definition {
		if key != "canvas" && key != "flows" {
			return &Issue{Field: "definition", Message: "执行图定义包含未知字段"}
		}
	}
	if canvas, ok := definition["canvas"]; ok {
		return dtoDiagnostic("canvas", dtoCanvas(canvas))
	}
	return dtoDiagnostic("flows", dtoLegacyFlows(definition["flows"]))
}

func dtoDiagnostic(field string, err *Issue) error {
	if err == nil {
		return nil
	}
	dtoAt(field, err)
	err.Message = "执行图字段 " + err.Field + " " + err.Message
	return err
}
