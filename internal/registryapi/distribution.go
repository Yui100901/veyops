package registryapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/Yui100901/docker-manager/sdk/images"
)

var repository = regexp.MustCompile("^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$")
var tag = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$")

func ValidName(s string, isTag bool) bool {
	if len(s) > 255 {
		return false
	}
	if isTag {
		return tag.MatchString(s)
	}
	return repository.MatchString(s)
}

// ValidImageRepository accepts an untagged image name used by a local Engine.
// A registry port may only appear on the first component. Distribution API
// paths still use ValidName without a registry prefix.
func ValidImageRepository(s string) bool {
	if len(s) > 255 {
		return false
	}
	host, name, hasPath := strings.Cut(s, "/")
	if !hasPath || !strings.Contains(host, ":") {
		return ValidName(s, false)
	}
	addr, err := Address(host)
	return err == nil && addr == host && ValidName(name, false)
}

func Address(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	host, p, hasPort := strings.Cut(s, ":")
	invalid := errors.New("invalid registry address")
	if len(host) > 253 || !addressPattern.MatchString(s) {
		return "", invalid
	}
	for _, l := range strings.Split(host, ".") {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return "", invalid
		}
	}
	// Reject alternate IPv4 spellings that URL parsers normalize to a different host.
	labels := strings.Split(host, ".")
	last := labels[len(labels)-1]
	if _, e := strconv.ParseUint(last, 10, 64); e == nil || strings.HasPrefix(last, "0x") {
		ip, e := netip.ParseAddr(host)
		if e != nil || !ip.Is4() {
			return "", invalid
		}
	}
	if hasPort {
		n, e := strconv.Atoi(p)
		if e != nil || n < 1 || n > 65535 {
			return "", invalid
		}
		return host + ":" + strconv.Itoa(n), nil
	}
	return host, nil
}

// Distribution creates a request-scoped client. Scope is derived from the selected repository.
func Distribution(address, user, password, repo string, tr http.RoundTripper) (images.Registry, error) {
	host, e := Address(address)
	if e != nil {
		return images.Registry{}, e
	}
	if repo != "" && !ValidName(repo, false) {
		return images.Registry{}, errors.New("invalid repository")
	}
	if (user == "") != (password == "") || strings.Contains(user, ":") || len(user)+len(password) > 4096 {
		return images.Registry{}, errors.New("invalid registry login")
	}
	if host == "docker.io" || host == "index.docker.io" {
		host = "registry-1.docker.io"
	}
	origin := &url.URL{Scheme: "https", Host: host}
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	login := ""
	if user != "" {
		login = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
	}
	auth := func(ctx context.Context, challenge string) (string, error) {
		denied := errors.New("registry authentication failed")
		if !bearer.MatchString(challenge) {
			if login != "" && basic.MatchString(challenge) {
				return login, nil
			}
			return "", denied
		}
		realm, ok := authEndpoint(origin, challenge)
		if !ok {
			return "", denied
		}
		q := realm.Query()
		scope := "registry:catalog:*"
		if repo != "" {
			scope = "repository:" + repo + ":pull"
		}
		q.Set("scope", scope)
		realm.RawQuery = q.Encode()
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
		if e != nil {
			return "", e
		}
		if login != "" {
			req.Header.Set("Authorization", login)
		}
		res, e := client.Do(req)
		if e != nil {
			return "", denied
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return "", denied
		}
		data, e := io.ReadAll(io.LimitReader(res.Body, 16385))
		var v struct {
			Token  string
			Access string `json:"access_token"`
		}
		if e != nil || len(data) > 16384 || json.Unmarshal(data, &v) != nil {
			return "", denied
		}
		if v.Token == "" {
			v.Token = v.Access
		}
		if len(v.Token) > 8192 || !validToken.MatchString(v.Token) {
			return "", denied
		}
		return "Bearer " + v.Token, nil
	}
	return images.Registry{BaseURL: origin.String(), HTTP: &http.Client{Transport: tr, CheckRedirect: func(_ *http.Request, via []*http.Request) error {
		if len(via) > 0 {
			parts := strings.Split(via[0].URL.Path, "/")
			if len(parts) > 3 && parts[len(parts)-2] == "blobs" {
				return nil
			}
		}
		return http.ErrUseLastResponse
	}}, Authorize: auth}, nil
}

var (
	ErrManifestMissing = errors.New("registry manifest not found")
	ErrManifestChanged = errors.New("registry manifest identity changed")
	manifestDigest     = regexp.MustCompile("^sha256:[0-9a-f]{64}$")
)

// Digest hashes the distribution manifest itself, including a multi-platform index.
func Digest(ctx context.Context, r images.Registry, repo, ref string) (string, error) {
	id, _, err := ReadManifest(ctx, r, repo, ref)
	return id, err
}

func ReadManifest(ctx context.Context, r images.Registry, repo, ref string) (string, []byte, error) {
	if !ValidName(repo, false) || (!ValidName(ref, true) && !manifestDigest.MatchString(ref)) {
		return "", nil, errors.New("invalid manifest reference")
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, r.BaseURL+"/v2/"+repo+"/manifests/"+ref, nil)
	if e != nil {
		return "", nil, e
	}
	req.Header.Set("Accept", "application/vnd.oci.image.manifest.v1+json,application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.v2+json,application/vnd.docker.distribution.manifest.list.v2+json")
	client := *r.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, e := client.Do(req)
	if e != nil {
		return "", nil, e
	}
	if res.StatusCode == 401 {
		res.Body.Close()
		auth, e := r.Authorize(ctx, res.Header.Get("WWW-Authenticate"))
		if e != nil {
			return "", nil, e
		}
		req.Header.Set("Authorization", auth)
		res, e = client.Do(req)
		if e != nil {
			return "", nil, e
		}
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return "", nil, ErrManifestMissing
	}
	if res.StatusCode != 200 {
		return "", nil, errors.New("manifest unavailable")
	}
	body, e := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
	n := len(body)
	if e != nil || n == 0 || n > 4<<20 {
		return "", nil, errors.New("invalid manifest size")
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	if header := res.Header.Get("Docker-Content-Digest"); header != "" && header != digest || manifestDigest.MatchString(ref) && ref != digest {
		return "", nil, ErrManifestChanged
	}
	return digest, body, nil
}
