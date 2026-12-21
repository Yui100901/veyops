package control

import (
	"regexp"
	"strings"
)

// A cue can ask the model to revisit an omission. It never creates a rule,
// chooses a branch or supplies a schedule. In particular, a draft may be
// requested even when configuring a live callback is expressly prohibited.
type scheduleCues struct {
	hook, poll, timer, tagOnly, tagEvent, manual, review bool
	// Review alone keeps the safe default without adding a user requirement.
	manualFallback bool
}

var triggerDisclaimer = regexp.MustCompile(`(不要|不用|无需|别|不需要|禁止|关闭|取消|不再|不可|不允许)\s*(再|任何|自动|为其|为我|添加|创建|配置|设置|保留|启用|使用|生成|迁移|设|建|加|用|接入|开通|的|\s)*\s*(webhook|轮询|定时|触发|推送|规则|自动化|自动执行)`)
var pushEvent = regexp.MustCompile(`(分支|主干|代码|仓库|每次|收到|监听|main|master|develop|dev)\s*推送|推送(时|后|触发|自动|就)|on push`)

// Preserve an explicit case-sensitive prefix. A general mention of a tag
// (including an image label or a manual checkout) does not opt into a rule.
var literalTagPattern = regexp.MustCompile(`(?:^|[^A-Za-z0-9_./-])([A-Za-z0-9][A-Za-z0-9./_-]{0,199}\*)`)
var tagSeries = regexp.MustCompile(`(?:^|[，。；,\s：:「"']|开头为|前缀为|只在|只接受|仅在|仅接受|只允许|仅允许|以)\s*([A-Za-z0-9][A-Za-z0-9./_-]{0,199})[」"']?\s*(?:开头的?\s*(?:[Gg][Ii][Tt]\s*)?标签|系列标签)`)

func requestedTagPattern(text string) string {
	if strings.Contains(text, "语义化版本") || strings.Contains(strings.ToLower(text), "semver") {
		return "SEMVER"
	}
	if m := literalTagPattern.FindAllStringSubmatch(text, 2); len(m) == 1 && validTagPattern(m[0][1]) && strings.Contains(text, "标签") {
		return m[0][1]
	}
	if m := tagSeries.FindAllStringSubmatch(text, 2); len(m) == 1 && validTagPattern(m[0][1]+"*") {
		return m[0][1] + "*"
	}
	return ""
}

// A request for a human check does not identify a scheduler or an event.
// Preserve separately specified triggers, e.g. a webhook followed by review.
func (c scheduleCues) reviewNote() string {
	if !c.review {
		return ""
	}
	return "人工确认与启动方式分别配置。源码审核只在检出后暂停，不能替代部署前的审批。CHECK 或普通命令也不能代替人工批准。"
}

// A gate during deployment cannot be inferred from a manual start or a
// checkout review. Do not turn an explicit opt-out into a requirement.
var releaseApproval = regexp.MustCompile(`(?:人工|手动|上线|生产|发布|部署|切流)(?:审批|批准)|(?:部署|上线|切流|发布|切换|替换)前(?:需要|需|先)?(?:等待)?(?:手动|人工)?(?:确认|批准|审批)|(?:人工|手动)确认后(?:再|才)?(?:部署|切换|发布|上线|切流|替换)|审批(?:通过)?后|(?:上游成功|蓝绿发布)\s*[+＋]\s*审批`)
var approvalOptOut = regexp.MustCompile(`(?:不需要|无需|不用|不要|取消|跳过|不再|禁止|免去|不设)(?:再|进行|设置|添加|在|等待|要求|做|的|\s)*$`)

func requiresReleaseApproval(text string) bool {
	for _, m := range releaseApproval.FindAllStringIndex(text, -1) {
		if !approvalOptOut.MatchString(text[:m[0]]) {
			return true
		}
	}
	return false
}

var draftHumanReview = regexp.MustCompile(`(?:人工|手动)(?:确认|审批|批准)`)
var draftSourcePoll = regexp.MustCompile(`轮询[^，,。；;\n]{0,90}(?:源码|仓库|分支|变更|提交)`)

func draftScheduleCues(text string) scheduleCues {
	s := strings.ToLower(text)
	has := func(words ...string) bool {
		for _, v := range words {
			if strings.Contains(s, v) {
				return true
			}
		}
		return false
	}
	// “仅人工审批后再部署” limits deployment, not the start event.
	review := false
	for _, m := range draftHumanReview.FindAllStringIndex(s, -1) {
		if !approvalOptOut.MatchString(s[:m[0]]) {
			review = true
			break
		}
	}
	s = draftHumanReview.ReplaceAllString(s, "审批")
	if has("改成手动", "改为手动", "换成手动", "仅手动", "只手动", "只允许手动", "仅允许手动", "仅人工", "触发方式为手动", "手动触发即可", "不要任何自动触发", "不要自动触发", "不需要自动触发", "无需自动触发", "不要添加触发器", "不添加触发器") {
		return scheduleCues{manual: true, review: review}
	}
	tag := strings.Contains(text, "标签") && literalTagPattern.MatchString(text) || has("git tag", "git 标签", "git标签", "refs/tags/", "版本标签", "推送标签", "标签发布", "标签推送", "tag 推送", "tag发布", "tag 发布", "tag push")
	manualStart := has("手动启动", "手动运行", "人工启动") && !has("无需手动", "不需要手动", "不要手动", "不用手动")
	if (review || manualStart) && !tag && !pushEvent.MatchString(s) && !has("webhook", "轮询", "上游", "定时", "每天", "每晚", "每周", "每隔", "cron", "自动触发", "分支变化", "分支变更", "api 触发", "api触发", "接口触发", "成功触发", "成功时触发", "成功后触发") {
		return scheduleCues{manual: true, review: review, manualFallback: !manualStart}
	}
	if triggerDisclaimer.MatchString(s) || has("不轮询", "不做轮询", "不加触发", "不设触发", "不建触发", "不配触发", "不创建触发", "不需要自动", "不要改", "通知 webhook", "告警 webhook", "消息 webhook", "通知webhook", "告警webhook", "不使用标签") {
		return scheduleCues{review: review}
	}
	if tag && !has("镜像标签", "分支推送", "同时监听", "也监听", "也要监听") {
		event := has("触发", "webhook", "推送标签", "标签推送", "标签发布", "tag 推送", "tag push", "tag 发布", "tag发布") &&
			!has("不按标签", "不要标签", "不要监听", "不使用 git 标签", "不使用git标签", "不使用 git tag", "不要 git 标签", "不要git标签", "不要 git tag", "不监听标签", "不要触发", "不需要触发", "禁止触发", "不触发", "不要推送", "仅查询", "不要自动")
		return scheduleCues{tagOnly: true, tagEvent: event, review: review}
	}
	poll := draftSourcePoll.MatchString(s) || has("轮询触发器", "轮询变更", "轮询源码", "轮询仓库", "源码轮询", "scm轮询", "scm 轮询", "轮询构建", "定时检查变更", "轮询去重") || has("有变化", "有变更", "变化后", "提交变化") && has("轮询", "定时", "每隔")
	return scheduleCues{
		review: review,
		hook:   has("webhook") || pushEvent.MatchString(s),
		poll:   poll,
		timer:  !poll && has("每晚定时", "定时构建", "每晚构建", "定时运行", "定时触发", "定时执行", "定时发布", "定时部署"),
	}
}

func (c scheduleCues) missing(rules []any, hasRepository bool) string {
	if c.tagEvent && hasRepository {
		for _, v := range rules {
			if at(v, "kind") == "WEBHOOK" && at(v, "tagPattern") != nil {
				return ""
			}
		}
		return "用户要求 Git 标签事件。请用 WEBHOOK 并填写 tagPattern，不要改成分支或只在脚本中判断。"
	}
	if !hasRepository {
		c.hook, c.poll = false, false
	}
	for _, v := range rules {
		switch at(v, "kind") {
		case "WEBHOOK":
			c.hook = false
		case "CRON":
			if at(v, "cronMode") == "POLL" {
				c.poll = false
			} else {
				c.timer = false
			}
		}
	}
	var needs []string
	if c.hook {
		needs = append(needs, "Webhook 推送（WEBHOOK）")
	}
	if c.poll {
		needs = append(needs, "源码轮询（CRON、POLL）")
	}
	if c.timer {
		needs = append(needs, "定时运行（CRON、RUN）")
	}
	if len(needs) == 0 {
		return ""
	}
	return "请核对需求中的" + strings.Join(needs, "、") + "。若要求保留这种触发方式，请在 triggers 中提交暂停的规则候选，并列明尚待核对的外部配置。起草不会启用规则，不要声称已生效。"
}
