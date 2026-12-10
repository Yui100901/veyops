// Package registryapi verifies credentials against HTTPS Distribution V2.
package registryapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var addressPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*(?::[0-9]{1,5})?$`)
var bearer = regexp.MustCompile(`(?i)(?:^|,)\s*Bearer\s+(.+)`)
var basic = regexp.MustCompile(`(?i)(?:^|,)\s*Basic(?:\s|,|$)`)
var parameter = regexp.MustCompile(`(?i)(?:^|,)\s*([a-z][a-z0-9_-]*)\s*=\s*(?:"([^"\\]*)"|([^\s,]+))`)
var validToken = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]+$`)

func authEndpoint(registry *url.URL, header string) (*url.URL, bool) {
	match := bearer.FindStringSubmatch(header)
	if match == nil {
		return nil, false
	}
	fields := map[string]string{}
	for _, m := range parameter.FindAllStringSubmatch(match[1], -1) {
		v := m[2]
		if v == "" {
			v = m[3]
		}
		fields[strings.ToLower(m[1])] = v
	}
	u, e := url.Parse(fields["realm"])
	if e != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Host == "" {
		return nil, false
	}
	known := map[string]string{"registry-1.docker.io": "https://auth.docker.io/token", "registry.gitlab.com": "https://gitlab.com/jwt/auth"}
	if u.Host != registry.Host && known[registry.Host] != u.Scheme+"://"+u.Host+u.EscapedPath() {
		return nil, false
	}
	if service := fields["service"]; service != "" {
		q := u.Query()
		q.Set("service", service)
		u.RawQuery = q.Encode()
	}
	return u, true
}

func Verify(ctx context.Context, address, user, password string, trans http.RoundTripper) (reachable, authenticated bool) {
	address = strings.ToLower(strings.TrimSpace(address))
	if !addressPattern.MatchString(address) || (user == "") != (password == "") || strings.Contains(user, ":") || len(user)+len(password) > 4096 {
		return false, false
	}
	if address == "docker.io" || address == "index.docker.io" {
		address = "registry-1.docker.io"
	}
	endpoint, e := url.Parse("https://" + address + "/v2/")
	if e != nil {
		return false, false
	}
	if p := endpoint.Port(); p != "" {
		n, e := strconv.Atoi(p)
		if e != nil || n < 1 || n > 65535 {
			return false, false
		}
	}
	client := http.Client{Transport: trans, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request := func(u *url.URL, auth string) (*http.Response, error) {
		r, e := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
		if e != nil {
			return nil, e
		}
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		return client.Do(r)
	}
	ping := func(auth string) (int, string, bool) {
		res, e := request(endpoint, auth)
		if e != nil {
			return 0, "", false
		}
		defer res.Body.Close()
		return res.StatusCode, res.Header.Get("WWW-Authenticate"), res.Header.Get("Docker-Distribution-Api-Version") == "registry/2.0"
	}
	status, header, version := ping("")
	if !version {
		return false, false
	}
	if status == 200 {
		return true, false
	}
	if status != 401 {
		return false, false
	}
	auth := ""
	if user != "" {
		auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
	}
	if bearer.MatchString(header) {
		target, ok := authEndpoint(endpoint, header)
		if !ok {
			return false, false
		}
		res, e := request(target, auth)
		if e != nil {
			return false, false
		}
		defer res.Body.Close()
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return false, false
		}
		data, e := io.ReadAll(io.LimitReader(res.Body, 16385))
		if e != nil || len(data) > 16384 {
			return false, false
		}
		var payload struct {
			Token  string
			Access string `json:"access_token"`
		}
		if json.Unmarshal(data, &payload) != nil {
			return false, false
		}
		token := payload.Token
		if token == "" {
			token = payload.Access
		}
		if len(token) > 8192 || !validToken.MatchString(token) {
			return false, false
		}
		auth = "Bearer " + token
	} else if !basic.MatchString(header) || auth == "" {
		return false, false
	}
	status, _, version = ping(auth)
	ok := status == 200 && version
	return ok, ok && user != ""
}
