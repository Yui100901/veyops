package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Yui100901/veyops/internal/notifymail"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/google/uuid"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

var noticeLevels = []string{"NORMAL", "WARNING", "FAILURE"}

type mailReceipt struct {
	status, reason string
	delay          int64
}

func (a *API) AdvanceNotificationMail(ctx context.Context, at int64) error {
	req, e := http.NewRequestWithContext(ctx, "GET", "/", nil)
	if e != nil {
		return e
	}
	q := &request{api: a, Request: req}
	if _, e = q.exec("update notification_mail set status='NEEDS_ATTENTION',error='Worker 中断，投递结果尚未确认',lease_id=null,lease_expires_at=null where status='SENDING' and lease_expires_at<=?", at); e != nil {
		return e
	}
	for range 10 {
		rows, e := q.rows("select id from notification_mail where status='PENDING' and available_at<=? order by available_at,id limit 1", at)
		if e != nil || len(rows) == 0 {
			return e
		}
		id := field(rows[0], "id")
		lease := uuid.NewString()
		var attempts int
		var notice string
		e = q.row("update notification_mail set status='SENDING',attempts=attempts+1,lease_id=?,lease_expires_at=? where id=? and status='PENDING' and available_at<=? returning attempts,notification_id", lease, now()+120000, id, at).Scan(&attempts, &notice)
		if errors.Is(e, sql.ErrNoRows) {
			continue
		}
		if e != nil {
			return e
		}
		result, e := q.deliverNotice(id, notice, attempts)
		if e != nil {
			return e
		}
		var sent any
		finished := now()
		if result.status == "SENT" {
			sent = finished
		}
		if _, e = q.exec("update notification_mail set status=?,error=?,available_at=?,sent_at=?,lease_id=null,lease_expires_at=null where id=? and status='SENDING' and lease_id=?", result.status, nullText(result.reason), finished+result.delay, sent, id, lease); e != nil {
			return e
		}
	}
	return nil
}
func (q *request) deliverNotice(id, notice string, attempts int) (mailReceipt, error) {
	rows, e := q.rows(`select e.status,e.level,e.stage,e.task_id,e.project_id,e.summary_json,p.email,p.minimum_level,n.user_id,t.payload_json,pr.name as project,s.name as service,env.name as environment from user_notifications n join notification_events e on e.id=n.event_id join notification_preferences p on p.user_id=n.user_id join users u on u.id=n.user_id join tasks t on t.id=e.task_id join projects pr on pr.id=e.project_id left join services s on s.id=e.service_id left join environments env on env.id=e.environment_id where n.id=? and u.status='ACTIVE' and u.role in('ADMIN','OPERATOR','VIEWER') and pr.deleted_at is null and p.email_enabled=1 and p.verified_at<=n.created_at`, notice)
	if e != nil {
		return mailReceipt{}, e
	}
	var r object
	if len(rows) > 0 {
		r = rows[0]
	}
	minimum := slices.Index(noticeLevels, field(r, "minimum_level"))
	if field(r, "email") == "" || minimum < 0 || slices.Index(noticeLevels, field(r, "level")) < minimum {
		return mailReceipt{"SKIPPED", "收件人权限或邮件设置已变化", 0}, nil
	}
	payload, e := parseObject(r["payload_json"])
	if e != nil {
		return mailReceipt{}, e
	}
	trigger := obj(payload["serviceProtection"])["trigger"]
	if trigger == nil {
		trigger = obj(payload["pipeline"])["triggerType"]
	}
	if trigger != nil && trigger != "" && trigger != "MANUAL" {
		var subscribed bool
		if e = q.row("select exists(select 1 from notification_subscriptions where user_id=? and project_id=? and stage=?)", r["user_id"], r["project_id"], r["stage"]).Scan(&subscribed); e != nil {
			return mailReceipt{}, e
		}
		if !subscribed {
			return mailReceipt{"SKIPPED", "收件人已取消订阅该阶段", 0}, nil
		}
	}
	var raw string
	e = q.row("select value_json from system_settings where key='notifications.smtp'").Scan(&raw)
	if errors.Is(e, sql.ErrNoRows) {
		return mailReceipt{"FAILED", "SMTP 尚未配置", 0}, nil
	}
	if e != nil {
		return mailReceipt{}, e
	}
	var config notifymail.Config
	if e = json.Unmarshal([]byte(raw), &config); e != nil {
		return mailReceipt{"FAILED", "SMTP 配置无效", 0}, nil
	}
	var auth map[string]string
	if config.CredentialID != "" {
		var enc secrets.Envelope
		e = q.row("select ciphertext,nonce,auth_tag from credentials where id=? and status='ACTIVE' and type in ('USERNAME_PASSWORD','CUSTOM_SECRET')", config.CredentialID).Scan(&enc.Ciphertext, &enc.Nonce, &enc.Tag)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return mailReceipt{}, e
		}
		if e == nil && q.api.Vault != nil {
			auth, e = q.api.Vault.Open(enc)
		}
		if e != nil || auth["username"] == "" || auth["password"] == "" || config.Security == "NONE" {
			return mailReceipt{"FAILED", "SMTP 凭据不可用", 0}, nil
		}
	}
	summary, e := parseObject(r["summary_json"])
	if e != nil {
		return mailReceipt{}, e
	}
	subject, body := notificationMessage(r, summary, config.BaseURL)
	switch notifymail.Send(q.Context(), config, auth["username"], auth["password"], field(r, "email"), id, subject, body) {
	case notifymail.Sent:
		return mailReceipt{status: "SENT"}, nil
	case notifymail.Uncertain:
		return mailReceipt{"NEEDS_ATTENTION", "SMTP 投递结果尚未确认", 0}, nil
	case notifymail.Retry:
		if attempts >= 1 && attempts <= 2 {
			delay := []time.Duration{5 * time.Second, 30 * time.Second}[attempts-1]
			return mailReceipt{"PENDING", "SMTP 投递失败，等待重试", delay.Milliseconds()}, nil
		}
	}
	return mailReceipt{"FAILED", "SMTP 投递失败", 0}, nil
}
func notificationMessage(r, summary object, base string) (string, string) {
	stage := map[string]string{"BUILD": "构建", "DEPLOY": "部署", "ROLLBACK": "回滚", "SERVICE_PROTECTION": "数据保护"}[field(r, "stage")]
	if action := field(summary, "protectionAction"); action != "" {
		stage = map[string]string{"BACKUP": "数据库备份", "VERIFY": "恢复演练", "CLEANUP": "副本清理"}[action]
	}
	level := map[string]string{"NORMAL": "普通", "WARNING": "告警", "FAILURE": "失败"}[field(r, "level")]
	status := map[string]string{"SUCCESS": "成功", "FAILED": "失败", "PARTIAL_FAILED": "部分失败", "TIMED_OUT": "超时", "NEEDS_ATTENTION": "需要人工核查"}[field(r, "status")]
	subject := "[VeyOps] " + level + " · " + stage + status
	names := []string{}
	for _, k := range []string{"project", "service", "environment"} {
		if name := field(r, k); name != "" {
			names = append(names, name)
		}
	}
	lines := []string{subject, strings.Join(names, " / "), fmt.Sprintf("成功 %v，失败 %v，跳过 %v，待核查 %v", summary["success"], summary["failed"], summary["skipped"], summary["needsAttention"])}
	if summary["deploymentSkipped"] == true {
		lines = append(lines, "本次未开始部署")
	}
	versions := []string{}
	for _, release := range items(summary["releases"]) {
		if s, ok := release.(string); ok {
			versions = append(versions, s)
		}
	}
	if len(versions) > 0 {
		lines = append(lines, "恢复版本 "+strings.Join(versions, "、"))
	}
	lines = append(lines, "登录查看任务 "+base+"/#/tasks/"+url.PathEscape(field(r, "task_id")))
	return subject, strings.Join(lines, "\n")
}
