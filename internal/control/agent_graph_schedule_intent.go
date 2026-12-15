package control

import (
	"regexp"
	"strings"
)

// A cue can ask the model to revisit an omission. It never creates a rule,
// chooses a branch or supplies a schedule. In particular, a draft may be
// requested even when configuring a live callback is expressly prohibited.
type scheduleCues struct {
	hook, poll, timer, tagOnly, manual, review bool
}

var triggerDisclaimer = regexp.MustCompile(`(不要|不用|无需|别|不需要|禁止|关闭|取消|不再|不可|不允许)\s*(再|任何|自动|为其|为我|添加|创建|配置|设置|保留|启用|使用|生成|迁移|设|建|加|用|接入|开通|的|\s)*\s*(webhook|轮询|定时|触发|推送|规则|自动化|自动执行)`)
var pushEvent = regexp.MustCompile(`(分支|主干|代码|仓库|每次|收到|监听|main|master|develop|dev)\s*推送|推送(时|后|触发|自动|就)|on push`)

// A request for a human check does not identify a scheduler or an event.
// Preserve separately specified triggers, e.g. a webhook followed by review.
func (c scheduleCues) reviewNote() string {
	if !c.review {
		return ""
	}
	return "人工确认与启动方式分别配置。源码审核只在检出后暂停，不能替代部署前的审批。CHECK 或普通命令也不能代替人工批准。"
}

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
	review := has("手动确认", "人工确认", "手动审批", "人工审批")
	if has("仅手动", "只手动", "只允许手动", "仅允许手动", "仅人工", "触发方式为手动", "手动触发即可", "不要任何自动触发", "不要自动触发", "不需要自动触发", "无需自动触发", "不要添加触发器", "不添加触发器") {
		return scheduleCues{manual: true, review: review}
	}
	tag := has("git 标签", "git标签", "refs/tags/", "版本标签", "推送标签", "标签发布", "标签推送", "tag 推送", "tag发布", "tag 发布", "tag push")
	if review && !tag && !pushEvent.MatchString(s) && !has("webhook", "轮询", "上游", "定时", "每天", "每晚", "每周", "每隔", "cron", "自动触发", "分支变化", "分支变更", "api 触发", "api触发", "接口触发", "成功触发") {
		return scheduleCues{manual: true, review: true}
	}
	if triggerDisclaimer.MatchString(s) || has("不加触发", "不设触发", "不建触发", "不配触发", "不创建触发", "不需要自动", "不要改", "通知 webhook", "告警 webhook", "消息 webhook", "通知webhook", "告警webhook", "不使用标签") {
		return scheduleCues{review: review}
	}
	if tag && !has("镜像标签", "分支推送", "同时监听", "也监听", "也要监听") {
		return scheduleCues{tagOnly: true, review: review}
	}
	poll := has("轮询变更", "轮询源码", "轮询仓库", "源码轮询", "scm轮询", "scm 轮询", "轮询构建", "定时检查变更", "轮询去重") || has("有变化", "有变更", "变化后", "提交变化") && has("轮询", "定时", "每隔")
	return scheduleCues{
		review: review,
		hook:   has("webhook") || pushEvent.MatchString(s),
		poll:   poll,
		timer:  !poll && has("每晚定时", "定时构建", "每晚构建", "定时运行", "定时触发", "定时执行", "定时发布", "定时部署"),
	}
}

func (c scheduleCues) missing(rules []any, hasRepository bool) string {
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
