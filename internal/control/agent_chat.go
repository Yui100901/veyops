package control

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/agentreceipt"
	"github.com/google/uuid"
)

func (q *request) agentChat() (any, error) {
	in, err := q.chatInput()
	if err != nil {
		return nil, err
	}
	select {
	case q.api.chatSlots <- struct{}{}:
		defer func() { <-q.api.chatSlots }()
	default:
		return nil, reject(429, "AI 助手正在处理其他会话，请稍后再试")
	}
	turn, err := q.startChat(in)
	if err != nil {
		return nil, err
	}
	reply := object{"conversationId": turn.scope.Conversation, "runId": turn.scope.Run, "projectId": nullText(turn.project), "serviceId": turn.page["serviceId"], "context": turn.page, "message": "本轮消息已接收，可在会话历史查看回执。", "proposals": []object{}, "tasks": []object{}, "drafts": []object{}, "sourceChanges": []object{}}
	if turn.replay {
		return reply, nil
	}

	// A reload can disconnect the HTTP request after the USER row is durable.
	// Give the turn a bounded lifetime, tied to shutdown and its renewable lease.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(q.Context()), 6*time.Minute)
	defer cancel()
	r := *q
	r.Request = q.Request.WithContext(ctx)
	stop := turn.heartbeat(r, cancel)
	state := turnFailed
	defer func() {
		stop()
		if state != turnComplete {
			cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer done()
			r.Request = r.Request.WithContext(cleanup)
			_ = turn.close(&r, state, "")
		}
	}()
	answer, err := turn.respond(&r, &state)
	if err != nil {
		return nil, err
	}
	if err := turn.close(&r, turnComplete, answer); err != nil {
		return nil, err
	}
	state = turnComplete
	reply["message"] = answer
	if turn.proposal != nil {
		reply["proposals"] = []object{turn.proposal}
	}
	return reply, nil
}

func (turn *chatTurn) heartbeat(q request, cancel context.CancelFunc) func() {
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(agentreceipt.ChatLeaseDuration / 4)
		defer ticker.Stop()
		for {
			select {
			case <-q.Context().Done():
				return
			case <-stop:
				return
			case <-q.api.ServiceClosing:
				cancel()
				return
			case <-ticker.C:
				if turn.renew(&q) != nil {
					cancel()
					return
				}
			}
		}
	}()
	return func() { close(stop); <-done }
}

func (turn *chatTurn) ask(q *request, messages, tools []object, required bool) (agentReply, error) {
	var expiry int64
	grant := func(ctx context.Context) (string, error) {
		call := turn.scope
		call.Op = "model-grant"
		auth, err := agentreceipt.Apply(ctx, q.api.Database, call)
		if err != nil {
			return "", err
		}
		if auth.State != "authorized" || auth.Token == "" {
			return "", reject(409, "AI 本轮授权已失效")
		}
		expiry = auth.ExpiresAt
		return auth.Token, nil
	}
	verify := func(ctx context.Context) error {
		r := *q
		r.Request = q.Request.WithContext(ctx)
		_, err := turn.read(&r, func(*request) (any, error) { return nil, nil })
		if err != nil {
			return err
		}
		if now() >= expiry {
			return reject(409, "AI 模型授权已过期")
		}
		return nil
	}
	prompt := agentPrompt{messages: messages, tools: tools, requireTool: required, grant: grant, verify: verify}
	reply, err := turn.route.invoke(q, &prompt)
	if !errors.Is(err, errAgentOutputLimit) || turn.retriedOutputLimit || q.Context().Err() != nil || time.Until(prompt.deadline) <= 0 {
		return reply, err
	}
	// One recovery request per user turn, under the original deadline and
	// with a fresh grant. Never replay tools from previous rounds.
	turn.retriedOutputLimit = true
	prompt.messages = slices.Clip(prompt.messages)
	if reply.Text == "" {
		prompt.messages = append(prompt.messages, object{"role": "user", "content": "上一次输出被截断，未采用该次输出的任何工具调用。请精简回复，需要工具时只请求下一步必要的完整调用，不要重复已有回执的操作。"})
		return turn.route.invoke(q, &prompt)
	}
	// Continuations can only contribute text, never a tool call.
	prompt.tools = nil
	prompt.messages = append(prompt.messages,
		object{"role": "assistant", "content": agentTextTail(reply.Text)},
		object{"role": "user", "content": "上一段文字被截断。请从最后一个字符接续原答复，仅输出余下文字，不重复前文，不使用工具。"})
	next, err := turn.route.invoke(q, &prompt)
	if err != nil && !errors.Is(err, errAgentOutputLimit) {
		return agentReply{}, err
	}
	suffix := strings.TrimPrefix(next.Text, reply.Text)
	if len(reply.Text)+len(suffix) > agentWireLimit {
		return reply, errAgentOutputLimit
	}
	reply.Text = redactModelText(reply.Text+suffix, turn.route.redactions...)
	if suffix == "" {
		return reply, errAgentOutputLimit
	}
	return reply, err
}

func (turn *chatTurn) respond(q *request, state *string) (string, error) {
	msgs, err := turn.prompt(q)
	if err != nil {
		return "", err
	}
	definitions, allowed := q.api.agentTools(turn)
	required := turn.page["kind"] == "COMMAND_TARGETS"
	used := 0
	hasDraft := false
	repairProject := ""
	scopedContext := false
	var review string
	limit := func(reason string) (string, error) {
		if hasDraft && !required {
			note := review
			if note == "" {
				note = "请逐项核对后再采用。"
			}
			return reason + "。本轮未完成，已有候选草稿保存在工具回执中。" + note, nil
		}
		return "", reject(502, reason+"，请查看已登记的结果")
	}
	for step := range 6 {
		reply, err := turn.ask(q, msgs, definitions, required)
		if turn.draftRepair != nil && (err != nil || len(reply.Calls) != 1 || reply.Calls[0].Function.Name != draftGraphTool) {
			return review, nil
		}
		if errors.Is(err, errAgentOutputLimit) && !required {
			if reply.Text != "" {
				return reply.Text + "\n\n（模型输出仍未完成，可回复「继续」接着查看。）", nil
			}
			if hasDraft {
				return limit(err.Error())
			}
		}
		if err != nil {
			return "", err
		}
		if len(reply.Calls) == 0 {
			if required || strings.TrimSpace(reply.Text) == "" {
				return "", reject(502, "模型未返回有效答复")
			}
			if review != "" {
				return review, nil
			}
			return reply.Text, nil
		}
		if len(reply.Calls) == 1 && required && reply.Calls[0].Function.Name == "respond_to_operator" {
			args, e := parseObject(reply.Calls[0].Function.Arguments)
			text := strings.TrimSpace(field(args, "message"))
			if e != nil || text == "" || !known(args, "message") {
				return "", reject(502, "模型答复格式错误")
			}
			return redactModelText(text, turn.route.redactions...), nil
		}
		used += len(reply.Calls)
		if used > 16 {
			return limit("本轮工具调用超过上限")
		}
		msgs = append(msgs, object{"role": "assistant", "content": reply.Text, "tool_calls": reply.Calls})
		for _, c := range reply.Calls {
			if !allowed[c.Function.Name] {
				return "", reject(403, "该会话未授权请求的工具")
			}
			// Once dispatch is possible, a reconnect may only read the receipt.
			*state = turnInterrupted
			result, err := turn.dispatch(q, c)
			if err != nil {
				return "", err
			}
			if turn.proposal != nil {
				if sourceWrite(field(turn.proposal, "actionType")) {
					return "请核对仓库、基线提交和变更内容。确认后才会推送评审分支或创建 PR。", nil
				}
				if turn.proposal["actionType"] == agentFlowTool {
					return "已生成执行流提案。请核对发布版本、目标和节点，批准后才会开始运行。", nil
				}
				return "已生成待确认的操作提案。请核对目标服务器和操作内容，确认后才会创建任务。", nil
			}
			if c.Function.Name == "list_project_resources" || c.Function.Name == "get_project" {
				data, _ := parseObject(result)
				scopedContext = scopedContext || turn.project != "" && data["projectId"] == turn.project
			}
			repairProject = ""
			// Count only successful receipts. Recommendations and invalid
			// inputs can come back from the same tools without any draft.
			if !hasDraft && (c.Function.Name == draftGraphTool || c.Function.Name == suggestPlanTool) {
				receipt, err := parseObject(result)
				hasDraft = err == nil && receipt["draftOnly"] == true && receipt["definition"] != nil &&
					(receipt["type"] == "PROJECT_GRAPH" || receipt["type"] == "OPERATION_PLAN")
				if c.Function.Name == draftGraphTool && receipt["correctable"] == true && scopedContext {
					args, _ := parseObject(c.Function.Arguments)
					if args["projectId"] == turn.project {
						repairProject = turn.project
					}
				}
			}
			msgs = append(msgs, object{"role": "tool", "tool_call_id": c.ID, "content": result})
			if c.Function.Name == draftGraphTool {
				receipt, _ := parseObject(result)
				if turn.draftRepair != nil {
					if receipt["type"] == "PROJECT_GRAPH" && receipt["draftOnly"] == true {
						return "已保留原候选和修正后的草稿。" + draftReviewSummary(receipt), nil
					}
					if review == "" {
						review = draftReviewSummary(turn.previousDraft)
					}
					if review == "" {
						review = "未能安全补齐缺项，原候选保持不变。"
					}
					return review, nil
				}
				if receipt["type"] == "PROJECT_GRAPH" && receipt["draftOnly"] == true {
					review = draftReviewSummary(receipt)
					if !required && review != "" && len(reply.Calls) == 1 && step < 5 && used < 16 {
						if plan := nextDraftRepair(receipt); plan != nil {
							turn.draftRepair = plan
							definitions = []object{turn.graphSchema()}
							msgs = append(msgs, object{"role": "user", "content": plan.instruction()})
						}
					}
				}
			}
		}
	}
	if !required && !hasDraft && used < 16 && repairProject != "" {
		return turn.repairGraphDraft(q, msgs, repairProject)
	}
	return limit("达到本轮工具调用轮数上限")
}

func (turn *chatTurn) dispatch(q *request, c agentToolCall) (string, error) {
	if !q.api.Plan.AllowsTool(c.Function.Name) {
		return "", reject(403, "工具所属模块未启用")
	}
	call := turn.scope
	call.Op, call.CallID, call.Tool, call.Token = "claim", c.ID, c.Function.Name, uuid.NewString()
	call.Digest = selectionHash([]string{call.Tool, c.Function.Arguments})
	claim, err := agentreceipt.Apply(q.Context(), q.api.Database, call)
	if err != nil {
		return "", err
	}
	switch claim.State {
	case "done":
		return claim.Text, nil
	case "running":
		if claim.Text != "" {
			return claim.Text, nil
		}
		return "", reject(409, "工具调用仍在处理中，请查看会话回执")
	case "claimed":
	case "denied":
		return "", reject(403, "工具访问权限已变化")
	default:
		return "", reject(409, "工具调用标识冲突或仍在处理中，请查看会话回执")
	}
	var value any
	args, parseErr := parseObject(c.Function.Arguments)
	switch {
	case parseErr != nil || args == nil:
		value = object{"error": "工具参数格式无效"}
	case sourceWrite(call.Tool):
		value, err = turn.proposeSource(q, claim.Proposal, call.Tool, args)
	case call.Tool == inspectTool:
		value, err = turn.inspectServers(q, args)
	case call.Tool == agentFlowTool:
		value, err = turn.proposeAgentFlow(q, claim.Proposal, args)
	case call.Tool == listServerImagesTool:
		value, err = turn.listServerImages(q, args)
	case call.Tool == browseRegistryTool:
		value, err = turn.browseImageRegistry(q, args)
	case call.Tool == adviseProjectTool:
		value, err = turn.adviseProject(q, args)
	case call.Tool == "execute_command" || call.Tool == agentComponentTool || call.Tool == agentImageTool:
		value, err = q.agentProposalTransaction(func() (any, error) {
			return turn.proposeAgentTask(q, claim.Proposal, call.Tool, args)
		})
	default:
		value, err = turn.read(q, func(r *request) (any, error) { return turn.readTool(r, call.Tool, args) })
	}
	var bad *problem
	var hint draftInputHint
	if errors.As(err, &hint) {
		value, err = object{"error": hint.Error(), "correctable": true}, nil
	} else if errors.As(err, &bad) && bad.status >= 400 && bad.status < 500 && bad.status != 409 {
		value, err = object{"error": "资源不可用或请求超出授权范围，请核对参数"}, nil
	}
	if err != nil {
		return "", err
	}
	call.Op = "finish"
	call.Text = encodedModelData(value, turn.route.redactions...)
	if len(call.Text) > 200000 {
		call.Text = encode(object{"error": "结果过大，请缩小查询范围"})
	}
	result, err := agentreceipt.Apply(q.Context(), q.api.Database, call)
	if err != nil {
		return "", err
	}
	if result.State != "done" {
		return "", reject(409, "工具回执未通过校验，请刷新会话")
	}
	return result.Text, nil
}

// If the final tool call failed with static input guidance, allow one
// correction within the original tool budget. No fresh reads, task requests,
// proposals, additional capabilities or cross-project retries are allowed.
func (turn *chatTurn) repairGraphDraft(q *request, msgs []object, project string) (string, error) {
	msgs = append(msgs, object{"role": "user", "content": "只依据已核对的项目资料和最后的参数校验提示，修正并提交同一项目的一份执行链候选。不要重新查询资源，无法安全修正时说明缺项。"})
	reply, err := turn.ask(q, msgs, []object{turn.graphSchema()}, false)
	if err != nil {
		return "", err
	}
	if len(reply.Calls) == 0 && strings.TrimSpace(reply.Text) != "" {
		return "草稿未通过校验。" + reply.Text, nil
	}
	if len(reply.Calls) != 1 || reply.Calls[0].Function.Name != draftGraphTool {
		return "", reject(502, "仅可修正一次当前项目的执行链草稿")
	}
	c := reply.Calls[0]
	args, err := parseObject(c.Function.Arguments)
	if err != nil || args["projectId"] != project {
		return "", reject(403, "请重新核对当前项目")
	}
	result, err := turn.dispatch(q, c)
	if err != nil {
		return "", err
	}
	receipt, err := parseObject(result)
	if err != nil || receipt["draftOnly"] != true || receipt["type"] != "PROJECT_GRAPH" || receipt["definition"] == nil || receipt["projectId"] != project {
		return "", reject(502, "草稿修正仍未通过，请核对工具回执中的配置要求")
	}
	return "已根据校验反馈修正执行链候选，请核对工具回执中的配置和待处理项。尚未采用或运行。", nil
}
