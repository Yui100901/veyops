// Package notifymail sends transactional platform notifications with a known
// boundary between safe retries and uncertain relay acceptance.
package notifymail

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Host                                       string
	Port                                       int
	Security, FromEmail, BaseURL, CredentialID string
}
type Result int

const (
	Sent Result = iota
	Retry
	Rejected
	Uncertain
)

func failure(err error, submitted bool) Result {
	var response *textproto.Error
	if errors.As(err, &response) {
		if response.Code >= 400 && response.Code < 500 {
			return Retry
		}
		return Rejected
	}
	if submitted {
		return Uncertain
	}
	return Retry
}

type login struct{ username, password string }

func (l login) Start(s *smtp.ServerInfo) (string, []byte, error) {
	if !s.TLS {
		return "", nil, errors.New("TLS required")
	}
	return "LOGIN", nil, nil
}
func (l login) Next(challenge []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(string(challenge))) {
	case "username:", "username":
		return []byte(l.username), nil
	case "password:", "password":
		return []byte(l.password), nil
	}
	return nil, errors.New("unexpected SMTP challenge")
}
func mailbox(s string) bool {
	v, e := mail.ParseAddress(s)
	return e == nil && v.Address == s && !strings.ContainsAny(s, "\r\n")
}

// Verify negotiates and authenticates without submitting an envelope.
func Verify(ctx context.Context, c Config, user, password string) Result {
	return session(ctx, c, user, password, func(client *smtp.Client) Result {
		if err := client.Noop(); err != nil {
			return failure(err, false)
		}
		return Sent
	})
}

func session(ctx context.Context, c Config, user, password string, work func(*smtp.Client) Result) Result {
	if c.Port < 1 || c.Port > 65535 {
		return Rejected
	}
	if c.Security != "TLS" && c.Security != "STARTTLS" && c.Security != "NONE" || c.Security == "NONE" && (user != "" || c.CredentialID != "") {
		return Rejected
	}
	ctx, stop := context.WithTimeout(ctx, 35*time.Second)
	defer stop()
	dial := net.Dialer{Timeout: 10 * time.Second}
	conn, e := dial.DialContext(ctx, "tcp", net.JoinHostPort(c.Host, strconv.Itoa(c.Port)))
	if e != nil {
		return Retry
	}
	defer conn.Close()
	closeOnCancel := context.AfterFunc(ctx, func() { conn.Close() })
	defer closeOnCancel()
	deadline, _ := ctx.Deadline()
	if e = conn.SetDeadline(deadline); e != nil {
		return Retry
	}
	tlsConfig := &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12}
	var transport net.Conn = conn
	if c.Security == "TLS" {
		transport = tls.Client(conn, tlsConfig)
	}
	client, e := smtp.NewClient(transport, c.Host)
	if e != nil {
		return failure(e, false)
	}
	defer client.Close()
	if c.Security == "STARTTLS" {
		if e = client.StartTLS(tlsConfig); e != nil {
			return failure(e, false)
		}
	}
	if user != "" {
		yes, options := client.Extension("AUTH")
		if !yes {
			return Rejected
		}
		var auth smtp.Auth = smtp.PlainAuth("", user, password, c.Host)
		methods := " " + strings.ToUpper(options) + " "
		if !strings.Contains(methods, " PLAIN ") {
			if !strings.Contains(methods, " LOGIN ") {
				return Rejected
			}
			auth = login{user, password}
		}
		if e = client.Auth(auth); e != nil {
			return failure(e, false)
		}
	}
	return work(client)
}

func Send(ctx context.Context, c Config, user, password, to, id, subject, body string) Result {
	if !mailbox(c.FromEmail) || !mailbox(to) || strings.ContainsAny(subject+id, "\r\n") {
		return Rejected
	}
	return session(ctx, c, user, password, func(client *smtp.Client) Result {
		var e error
		if e = client.Mail(c.FromEmail); e != nil {
			return failure(e, false)
		}
		if e = client.Rcpt(to); e != nil {
			return failure(e, false)
		}
		writer, e := client.Data()
		if e != nil {
			return failure(e, false)
		}
		message := fmt.Sprintf("From: VeyOps <%s>\r\nTo: <%s>\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@veyops.local>\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n", c.FromEmail, to, mime.QEncoding.Encode("UTF-8", subject), time.Now().Format(time.RFC1123Z), id)
		b64 := base64.StdEncoding.EncodeToString([]byte(body))
		var msg strings.Builder
		msg.WriteString(message)
		for len(b64) > 0 {
			n := min(76, len(b64))
			msg.WriteString(b64[:n])
			msg.WriteString("\r\n")
			b64 = b64[n:]
		}
		if _, e = io.WriteString(writer, msg.String()); e != nil {
			return failure(e, false)
		}
		// Close sends the DATA terminator and reads the final reply. A lost reply can
		// mean the relay accepted the message; do not automatically send it again.
		if e = writer.Close(); e != nil {
			return failure(e, true)
		}
		return Sent
	})
}
