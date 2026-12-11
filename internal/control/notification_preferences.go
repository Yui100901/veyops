package control

import (
	"database/sql"
	"errors"
	"net/mail"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// Serialize a user's preference, subscription and email-verification changes
// on the same row. All writes run inside the signed route transaction.
func (q *request) lockNoticePreferences() error {
	_, err := q.exec("insert into notification_preferences(user_id) values(?) on conflict(user_id) do update set user_id=excluded.user_id", q.user.ID)
	return err
}
func (q *request) noticePreferences() (any, error) {
	var email sql.NullString
	var verified sql.NullInt64
	var enabled int
	level := "FAILURE"
	err := q.row("select email,email_enabled,minimum_level,verified_at from notification_preferences where user_id=?", q.user.ID).Scan(&email, &enabled, &level, &verified)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	result := object{"email": nil, "verifiedAt": nil, "emailEnabled": enabled == 1, "minimumLevel": level}
	if email.Valid {
		result["email"] = email.String
	}
	if verified.Valid {
		result["verifiedAt"] = verified.Int64
	}
	return result, nil
}
func (q *request) saveNoticePreferences() (any, error) {
	b, err := q.body("email", "emailEnabled", "minimumLevel")
	if err != nil {
		return nil, err
	}
	enabled, ok := b["emailEnabled"].(bool)
	level := field(b, "minimumLevel")
	if !ok || !slices.Contains(noticeLevels, level) {
		return nil, reject(400, "邮件通知设置无效")
	}
	var email any
	if b["email"] != nil {
		address := strings.ToLower(strings.TrimSpace(field(b, "email")))
		parsed, err := mail.ParseAddress(address)
		if err != nil || parsed.Address != address || len(address) > 254 || strings.ContainsAny(address, "\r\n") {
			return nil, reject(400, "收件邮箱无效")
		}
		email = address
	}
	if enabled && email == nil {
		return nil, reject(400, "启用邮件通知须先设置收件邮箱")
	}
	if err = q.lockNoticePreferences(); err != nil {
		return nil, err
	}
	var current any
	if err = q.row("select email from notification_preferences where user_id=?", q.user.ID).Scan(&current); err != nil {
		return nil, err
	}
	update := "update notification_preferences set email=?,email_enabled=?,minimum_level=?"
	if current != email {
		update += ",verified_at=null,verification_hash=null,verification_expires_at=null,verification_attempts=0"
	}
	if _, err = q.exec(update+" where user_id=?", email, flag(enabled), level, q.user.ID); err != nil {
		return nil, err
	}
	if err = q.audit("notification.preferences.update", "user", q.user.ID, object{"emailEnabled": enabled, "minimumLevel": level}); err != nil {
		return nil, err
	}
	return q.noticePreferences()
}
func (q *request) noticeSubscriptions() (any, error) {
	rows, err := q.rows(`select p.id as "projectId",s.stage from notification_subscriptions s join projects p on p.id=s.project_id where s.user_id=? and p.deleted_at is null order by p.id,s.stage`, q.user.ID)
	return object{"subscriptions": rows}, err
}
func (q *request) saveNoticeSubscriptions() (any, error) {
	b, err := q.body("subscriptions")
	if err != nil {
		return nil, err
	}
	raw, ok := b["subscriptions"].([]any)
	if !ok || len(raw) > 300 {
		return nil, reject(400, "单次最多设置 300 项订阅")
	}
	seen := map[[2]string]bool{}
	args := []any{}
	for _, v := range raw {
		row := obj(v)
		project, stage := field(row, "projectId"), field(row, "stage")
		if _, err := uuid.Parse(project); err != nil || !slices.Contains([]string{"BUILD", "DEPLOY", "ROLLBACK", "SERVICE_PROTECTION"}, stage) {
			return nil, reject(400, "订阅的项目或阶段无效")
		}
		key := [2]string{project, stage}
		if !seen[key] {
			seen[key] = true
			args = append(args, project, stage)
		}
	}
	if err = q.lockNoticePreferences(); err != nil {
		return nil, err
	}
	if _, err = q.exec("delete from notification_subscriptions where user_id=?", q.user.ID); err != nil {
		return nil, err
	}
	if len(seen) > 0 {
		values := strings.TrimSuffix(strings.Repeat("(?,?),", len(seen)), ",")
		query := "with requested(project_id,stage) as (values " + values + ") insert into notification_subscriptions (user_id,project_id,stage) select ?,p.id,r.stage from requested r join projects p on p.id=r.project_id where p.deleted_at is null returning project_id"
		inserted, err := q.rows(query, append(args, q.user.ID)...)
		if err != nil {
			return nil, err
		}
		if len(inserted) != len(seen) {
			return nil, reject(400, "订阅含不可访问项目")
		}
	}
	if err = q.audit("notification.subscriptions.update", "user", q.user.ID, object{"count": len(seen)}); err != nil {
		return nil, err
	}
	return q.noticeSubscriptions()
}
