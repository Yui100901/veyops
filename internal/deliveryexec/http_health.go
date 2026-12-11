package deliveryexec

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Execute curl on the selected server to use that server's DNS, proxies and CA store.
func HTTPProbe(raw string, seconds int) (string, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.ContainsAny(raw, "\r\n\x00") || seconds < 1 || seconds > 3600 {
		return "", errors.New("HTTP 健康探针配置无效")
	}
	quoted := "'" + strings.ReplaceAll(raw, "'", "'\\''") + "'"
	return fmt.Sprintf("curl --disable --silent --output /dev/null --write-out '%%{http_code}' --max-time %d --proto '=http,https' -- %s", seconds, quoted), nil
}
