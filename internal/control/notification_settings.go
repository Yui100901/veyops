package control

import (
	"crypto/hmac"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/notifymail"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/google/uuid"
)

var smtpHost = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9.:-]{0,252}$")
var emailCode = regexp.MustCompile("^[0-9]{6}$")

func (q *request) smtpSettings() (any, error) {
	var data string
	err := q.row("select value_json from system_settings where key='notifications.smtp'").Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseObject(data)
}
func (q *request) smtpCredentials(c notifymail.Config) (map[string]string, error) {
	if c.CredentialID == "" {
		return nil, nil
	}
	if c.Security == "NONE" {
		return nil, reject(400, "SMTP 用户名密码认证须使用 TLS 或 STARTTLS")
	}
	var envelope secrets.Envelope
	err := q.row("select ciphertext,nonce,auth_tag from credentials where id=? and status='ACTIVE' and type in ('USERNAME_PASSWORD','CUSTOM_SECRET')", c.CredentialID).Scan(&envelope.Ciphertext, &envelope.Nonce, &envelope.Tag)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil && q.api.Vault != nil {
		auth, e := q.api.Vault.Open(envelope)
		if e == nil && auth["username"] != "" && auth["password"] != "" {
			return auth, nil
		}
	}
	return nil, reject(400, "请选择可用的 SMTP 用户名密码凭据")
}
func (q *request) configureSMTP() (any, error) {
	b, e := q.body("host", "port", "security", "fromEmail", "credentialId", "baseUrl")
	if e != nil {
		return nil, e
	}
	host, security, email := field(b, "host"), field(b, "security"), field(b, "fromEmail")
	sender, e := mail.ParseAddress(email)
	if !smtpHost.MatchString(host) || !inRange(b["port"], 1, 65535, true) || !slices.Contains([]string{"NONE", "STARTTLS", "TLS"}, security) || e != nil || sender.Address != email || len(email) > 254 || strings.ContainsAny(email, "\r\n") {
		return nil, reject(400, "SMTP 主机、端口、安全模式或发件邮箱无效")
	}
	base := field(b, "baseUrl")
	u, e := url.ParseRequestURI(base)
	if e != nil || len(base) > 500 || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.ContainsAny(base, "?#\\") {
		return nil, reject(400, "平台地址须为无凭据、查询参数和片段的 HTTP 或 HTTPS URL")
	}
	id := field(b, "credentialId")
	if b["credentialId"] != nil && uuid.Validate(id) != nil {
		return nil, reject(400, "SMTP 凭据 ID 无效")
	}
	if _, e = q.smtpCredentials(notifymail.Config{CredentialID: id, Security: security}); e != nil {
		return nil, e
	}
	b["credentialId"] = nullText(id)
	b["baseUrl"] = strings.TrimRight(u.String(), "/")
	if _, e = q.exec("insert into system_settings(key,value_json,updated_at) values('notifications.smtp',?,?) on conflict(key) do update set value_json=excluded.value_json,updated_at=excluded.updated_at", encode(b), now()); e != nil {
		return nil, e
	}
	return b, q.audit("notification.smtp.configure", "system-settings", nil, object{})
}
func (q *request) smtpTransport() (notifymail.Config, map[string]string, error) {
	var c notifymail.Config
	var data string
	e := q.row("select value_json from system_settings where key='notifications.smtp'").Scan(&data)
	if errors.Is(e, sql.ErrNoRows) {
		return c, nil, reject(503, "管理员尚未配置 SMTP")
	}
	if e != nil {
		return c, nil, e
	}
	if json.Unmarshal([]byte(data), &c) != nil {
		return c, nil, reject(503, "SMTP 配置无效")
	}
	auth, e := q.smtpCredentials(c)
	return c, auth, e
}
func (q *request) verifySMTP() (any, error) {
	c, auth, e := q.smtpTransport()
	if e != nil {
		return nil, e
	}
	if notifymail.Verify(q.Context(), c, auth["username"], auth["password"]) != notifymail.Sent {
		return nil, reject(503, "SMTP 连通性或认证验证失败")
	}
	return object{"success": true}, nil
}
func (q *request) requestEmailCode() (any, error) {
	if q.api.Vault == nil {
		return nil, reject(503, "邮箱验证密钥不可用")
	}
	n, e := rand.Int(rand.Reader, big.NewInt(1000000))
	if e != nil {
		return nil, e
	}
	code := fmt.Sprintf("%06d", n)
	var email, hash string
	var c notifymail.Config
	var auth map[string]string
	_, e = q.write(signed, false, func(q *request) (any, error) {
		if e := q.lockNoticePreferences(); e != nil {
			return nil, e
		}
		var verified, last sql.NullInt64
		if e := q.row("select coalesce(email,''),verified_at,verification_requested_at from notification_preferences where user_id=?", q.user.ID).Scan(&email, &verified, &last); e != nil {
			return nil, e
		}
		if email == "" || verified.Valid {
			return nil, reject(400, "请先设置待验证的收件邮箱")
		}
		at := now()
		if last.Valid && last.Int64 > at-60000 {
			return nil, reject(429, "请稍后再次发送验证码")
		}
		var e error
		c, auth, e = q.smtpTransport()
		if e != nil {
			return nil, e
		}
		hash = q.api.Vault.NotificationCode(q.user.ID, email, code)
		_, e = q.exec("update notification_preferences set verification_hash=?,verification_requested_at=?,verification_expires_at=?,verification_attempts=0 where user_id=?", hash, at, at+600000, q.user.ID)
		return nil, e
	})
	if e != nil {
		return nil, e
	}
	outcome := notifymail.Send(q.Context(), c, auth["username"], auth["password"], email, uuid.NewString(), "VeyOps 邮箱验证", "您的验证码为 "+code+"，10 分钟内有效。")
	if outcome != notifymail.Sent {
		if _, e := q.exec("update notification_preferences set verification_hash=null,verification_expires_at=null where user_id=? and verification_hash=?", q.user.ID, hash); e != nil {
			return nil, e
		}
		return nil, reject(503, "验证邮件投递失败，请稍后重试")
	}
	return object{"success": true}, nil
}
func (q *request) confirmEmailCode() (any, error) {
	b, e := q.body("code")
	if e != nil {
		return nil, e
	}
	code := field(b, "code")
	if !emailCode.MatchString(code) {
		return nil, reject(400, "验证码格式无效")
	}
	if q.api.Vault == nil {
		return nil, reject(503, "邮箱验证密钥不可用")
	}
	result, e := q.write(signed, false, func(q *request) (any, error) {
		if e := q.lockNoticePreferences(); e != nil {
			return nil, e
		}
		var email, hash string
		var expires int64
		var attempts int
		if e := q.row("select coalesce(email,''),coalesce(verification_hash,''),coalesce(verification_expires_at,0),verification_attempts from notification_preferences where user_id=?", q.user.ID).Scan(&email, &hash, &expires, &attempts); e != nil {
			return nil, e
		}
		at := now()
		if email == "" || hash == "" || expires <= at || attempts >= 5 {
			return nil, nil
		}
		if !hmac.Equal([]byte(hash), []byte(q.api.Vault.NotificationCode(q.user.ID, email, code))) {
			_, e := q.exec("update notification_preferences set verification_attempts=verification_attempts+1 where user_id=?", q.user.ID)
			return nil, e
		}
		if _, e := q.exec("update notification_preferences set verified_at=?,verification_hash=null,verification_expires_at=null,verification_attempts=0 where user_id=?", at, q.user.ID); e != nil {
			return nil, e
		}
		return q.noticePreferences()
	})
	if e == nil && result == nil {
		return nil, reject(400, "验证码无效或已过期")
	}
	return result, e
}
