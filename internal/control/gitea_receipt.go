package control

import (
	"encoding/json"
	"errors"
	"net/http"
)

// Only this allowlist crosses the trust boundary into Gitea's delivery log.
// In particular, neither a plan issue nor the persisted error is public.
type hookResult struct {
	status  int
	message string
}

var hookResults = map[string]hookResult{
	"ACCEPTED":           {202, "已持久入队，请在维序查看执行结果。"},
	"DUPLICATE":          {200, "该投递或源码变化已受理，没有再次运行。"},
	"IGNORED":            {200, "事件、仓库、引用或版本与规则不匹配，已忽略。"},
	"INVALID_DELIVERY":   {400, "请核对投递编号、事件类型、仓库、引用和完整提交。"},
	"NOT_AUTHORIZED":     {403, "自动执行未获授权，请管理员核对规则、目标及凭据授权。"},
	"RULE_PAUSED":        {409, "规则已暂停"},
	"RULE_CHANGED":       {409, "规则已变更，请重新投递"},
	"DELIVERY_CONFLICT":  {409, "该事件标识已用于另一组触发参数"},
	"RANGE_UNVERIFIED":   {422, "无法核实变更范围，请核对起止提交、强推或历史深度，确认后手动构建。"},
	"POLICY_REJECTED":    {422, "策略拒绝，请在维序核对规则预检和触发事件。"},
	"SOURCE_UNAVAILABLE": {503, "暂时无法读取来源，请核对仓库服务和网络后重投。"},
	"TARGET_UNAVAILABLE": {503, "执行机暂时无法确认源码，请核对连接及仓库访问后重投。"},
	"QUEUE_UNAVAILABLE":  {503, "未确认入队，请核对维序服务后用原投递编号重试。"},
}

func hookProblem(code string) error {
	r := hookResults[code]
	return &problem{status: r.status, message: r.message, hookCode: code}
}

func hookRejectionCode(p *problem) string {
	switch {
	case p.hookCode != "":
		return p.hookCode
	case p.status >= 500:
		return "QUEUE_UNAVAILABLE"
	case p.status == 403 || p.status == 401:
		return "NOT_AUTHORIZED"
	case p.status == 409 || p.status == 404:
		return "RULE_CHANGED"
	default:
		return "POLICY_REJECTED"
	}
}

type hookReceipt struct {
	httpStatus int
	body       object
}

func (r hookReceipt) send(w http.ResponseWriter) {
	w.WriteHeader(r.httpStatus)
	_ = json.NewEncoder(w).Encode(r.body)
}

func giteaReceipt(key string, event object, err error) hookReceipt {
	code := "QUEUE_UNAVAILABLE"
	replayed := event["replayed"] == true
	if err != nil {
		var p *problem
		if errors.As(err, &p) {
			code = hookRejectionCode(p)
			if p.status == 400 && p.hookCode == "" {
				code = "INVALID_DELIVERY"
			}
		}
	} else {
		switch event["status"] {
		case "REJECTED":
			code = field(obj(event["metadata"]), "receiptCode")
			// Rejections stored before categorized receipts are still final.
			if hookResults[code].status < 400 {
				code = "POLICY_REJECTED"
			}
		case "IGNORED":
			code = "IGNORED"
			if event["duplicateOf"] != nil && event["runId"] != nil {
				code = "DUPLICATE"
			}
		case "QUEUED":
			if event["runId"] != nil {
				code = "ACCEPTED"
				if replayed {
					code = "DUPLICATE"
				}
			}
		}
	}
	result := hookResults[code]
	body := selectFields(event, "id", "status", "version", "runId", "duplicateOf")
	body["code"], body["message"], body["replayed"] = code, result.message, replayed
	if deliveryKey.MatchString(key) {
		body["deliveryId"], body["eventId"] = key, key
	}
	envelope := "data"
	if result.status >= 400 {
		envelope = "error"
		body["retryable"] = result.status >= 500
		// A committed refusal is immutable. Correct the cause first and
		// request a new delivery, even after a transient dependency error.
		body["newDeliveryRequired"] = event["id"] != nil || code == "DELIVERY_CONFLICT"
	} else {
		body["metadata"] = selectFields(obj(event["metadata"]), "eventSource", "ref", "commitSha", "sourceId", "repositoryId", "pushBase", "changedPathCount", "pathMatched")
	}
	return hookReceipt{result.status, object{envelope: body}}
}
