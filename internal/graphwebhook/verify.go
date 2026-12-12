// Package graphwebhook authenticates the raw body delivered to a graph trigger.
package graphwebhook

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type Headers struct {
	Protocol, Secret, Authorization, Timestamp, EventID, Signature, GiteaSignature string
}

var deliveryID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,120}$`)
var timestamp = regexp.MustCompile(`^[0-9]{10}$`)

// The first line is private metadata from the controller. All remaining bytes
// are the original HTTP body, including whitespace and any trailing newline.
func Verify(in io.Reader, out io.Writer, now time.Time) error {
	r := bufio.NewReaderSize(in, 256<<10)
	line, err := r.ReadSlice('\n')
	var h Headers
	ok := err == nil && json.Unmarshal(line, &h) == nil && h.Secret != ""
	if ok {
		ok = Authenticate(h, r, now)
	}
	return json.NewEncoder(out).Encode(ok)
}

// Authenticate verifies the exact request bytes without invoking an external process.
func Authenticate(h Headers, r io.Reader, now time.Time) bool {
	if h.Secret == "" {
		return false
	}
	var bodyLimit int64 = 1 << 20
	var prefix, supplied string
	switch h.Protocol {
	case "SIGNED":
		seconds, err := strconv.ParseInt(h.Timestamp, 10, 64)
		age := now.Sub(time.Unix(seconds, 0))
		if !timestamp.MatchString(h.Timestamp) || err != nil || age < -5*time.Minute || age > 5*time.Minute || !deliveryID.MatchString(h.EventID) || len(h.Signature) != 71 || !strings.EqualFold(h.Signature[:7], "sha256=") {
			return false
		}
		bodyLimit = 8192
		prefix = h.Timestamp + "." + h.EventID + "."
		supplied = h.Signature[7:]
	case "GITEA":
		supplied = h.GiteaSignature
	case "BEARER":
		method, token, ok := strings.Cut(h.Authorization, " ")
		if !ok || !strings.EqualFold(method, "Bearer") || token == "" || strings.IndexFunc(token, unicode.IsSpace) >= 0 {
			return false
		}
		actual, expected := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(h.Secret))
		if !hmac.Equal(actual[:], expected[:]) {
			return false
		}
		n, err := io.Copy(io.Discard, io.LimitReader(r, bodyLimit+1))
		return err == nil && n <= bodyLimit
	default:
		return false
	}
	if len(supplied) != 64 {
		return false
	}
	digest, err := hex.DecodeString(supplied)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(h.Secret))
	io.WriteString(mac, prefix)
	n, err := io.Copy(mac, io.LimitReader(r, bodyLimit+1))
	return err == nil && n <= bodyLimit && hmac.Equal(mac.Sum(nil), digest)
}
