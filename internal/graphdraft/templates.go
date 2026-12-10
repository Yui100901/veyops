package graphdraft

import "github.com/google/uuid"

func Template(kind, artifactType, artifactID string) (Object, error) {
	steps := []string{"CHECKOUT", "BUILD", "DEPLOY"}
	split := 2
	switch kind {
	case "MINIMAL_CI_CD":
	case "COMPLETE_CI_CD":
		steps = []string{"CHECKOUT", "CHECK", "BUILD", "DEPLOY", "HEALTH"}
		split = 3
	default:
		return nil, &Issue{Field: "templateId", Message: "请选择有效的流程模板"}
	}
	if artifactType != "DIRECTORY" && artifactType != "FILE" && artifactType != "DOCKER_IMAGE" {
		return nil, &Issue{Field: "artifactType", Message: "请选择文件、目录或 Docker 镜像"}
	}
	names := map[string]string{"CHECKOUT": "代码拉取", "BUILD": "构建", "CHECK": "检查与测试", "DEPLOY": "部署命令", "HEALTH": "发布健康检查"}
	node := func(prefix, typ, name string, col, y int) Object {
		return Object{"id": prefix + "-" + uuid.NewString(), "type": typ, "name": name, "position": Object{"x": 48 + 220*col, "y": y}}
	}
	stepsNodes := []Object{}
	for i, key := range steps {
		n := node("node", "FUNCTION", names[key], i+1, 148)
		n["operation"] = key
		switch key {
		case "DEPLOY":
			n["operation"] = "SHELL"
			n["shell"] = Object{}
		case "HEALTH":
			n["operation"] = "SHELL"
			n["shell"] = Object{"timeout": 30}
		case "CHECK":
			n["shell"] = Object{"timeout": 180}
		case "BUILD":
			if artifactType == "DOCKER_IMAGE" {
				n["build"] = Object{"dockerfilePath": "Dockerfile"}
			}
		}
		stepsNodes = append(stepsNodes, n)
	}
	input := func(source string) []any {
		if artifactID == "" {
			return []any{}
		}
		return []any{Object{"artifactDefinitionId": artifactID, "source": source}}
	}
	registered := []any{}
	if artifactID != "" {
		a := Object{"artifactDefinitionId": artifactID}
		if artifactType == "DOCKER_IMAGE" {
			a["buildNodeId"] = stepsNodes[split-1]["id"]
		}
		registered = append(registered, a)
	}
	start := func(name string, x, y int, config Object) Object {
		n := node("start", "START", name, x, y)
		n["start"] = config
		return n
	}
	end := func(name string, x, y int, artifacts []any) Object {
		n := node("end", "END", name, x, y)
		n["finish"] = Object{"workspaceRetention": "KEEP_ON_FAILURE", "artifacts": artifacts}
		return n
	}
	buildInput := func() Object { return Object{"sources": []any{Object{"id": "source"}}, "artifacts": []any{}} }
	config := buildInput()
	config["artifacts"] = input("CURRENT")
	delivery := start("构建并部署", 0, 148, config)
	config = buildInput()
	config["workspaceRebuild"] = true
	build := start("仅构建", 0, 292, config)
	release := start("仅部署", split, 12, Object{"artifacts": input("RUN_PARAMETER")})
	finish := end("发布结束", len(steps)+1, 148, registered)
	built := end("构建结束", split+1, 292, registered)
	released := end("部署结束", len(steps)+1, 12, []any{})
	edge := func(a, b Object) Object { return Object{"from": a["id"], "to": b["id"]} }
	pair := func(a, b Object) Object { return Object{"startId": a["id"], "endId": b["id"]} }
	nodes := []any{delivery}
	edges := []any{}
	previous := delivery
	for _, n := range stepsNodes {
		nodes = append(nodes, n)
		edges = append(edges, edge(previous, n))
		previous = n
	}
	nodes = append(nodes, finish, build, built, release, released)
	edges = append(edges, edge(previous, finish), edge(build, stepsNodes[0]), edge(stepsNodes[split-1], built), edge(release, stepsNodes[split]), edge(previous, released))
	return Object{"startId": delivery["id"], "canvas": Object{"model": "FLOW_V2", "nodes": nodes, "edges": edges, "endpoints": []any{pair(delivery, finish), pair(build, built), pair(release, released)}, "templates": []any{}}}, nil
}
