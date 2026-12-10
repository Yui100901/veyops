package registryapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/Yui100901/docker-manager/sdk/images"
)

// The SDK accepts missing listing keys as empty slices. Only explicit Registry V2
// listings may evict entries from the shared browse cache.
type listTransport struct {
	base      http.RoundTripper
	path, key string
}

func (t listTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, e := t.base.RoundTrip(req)
	if e != nil || req.URL.Path != t.path || res.StatusCode != http.StatusOK {
		return res, e
	}
	defer res.Body.Close()
	data, e := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
	if e != nil || len(data) > 2<<20 {
		return nil, errors.New("invalid registry page size")
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil || len(raw[t.key]) == 0 || (raw[t.key][0] != '[' && !(t.key == "tags" && string(raw[t.key]) == "null")) {
		return nil, errors.New("invalid registry page shape")
	}
	res.Body = io.NopCloser(bytes.NewReader(data))
	return res, nil
}
func Page(ctx context.Context, c images.Registry, repo, after string) (images.Page, error) {
	path, key := "/v2/_catalog", "repositories"
	if repo != "" {
		path, key = "/v2/"+repo+"/tags/list", "tags"
	}
	httpClient := *c.HTTP
	t := httpClient.Transport
	if t == nil {
		t = http.DefaultTransport
	}
	httpClient.Transport = listTransport{t, path, key}
	c.HTTP = &httpClient
	if repo != "" {
		return c.Tags(ctx, repo, 100, after)
	}
	return c.Catalog(ctx, 100, after)
}
