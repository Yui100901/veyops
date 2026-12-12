package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

// Only completed lines from the fixed Linux probe may become report fields.
const linuxConfigurationProbe = `set -eu
export LC_ALL=C
test "$(uname -s)" = Linux
printf 'kernel=%s\n' "$(uname -r)"
printf 'architecture=%s\n' "$(uname -m)"
sed -n 's/^PRETTY_NAME=//p' /etc/os-release 2>/dev/null | head -n1 | sed 's/^"//;s/"$//;s/^/distribution=/'
getconf _NPROCESSORS_ONLN 2>/dev/null | sed 's/^/processors=/'
awk '/^MemTotal:/ {print "memory=" $2} /^SwapTotal:/ {print "swap=" $2}' /proc/meminfo
stat -f -c %T /sys/fs/cgroup 2>/dev/null | sed 's/^/cgroup=/'
if command -v dpkg-query >/dev/null 2>&1; then
  for pkg in docker-compose-plugin docker-compose-v2; do
    v=$(dpkg-query -W -f='${db:Status-Abbrev} ${Version}' "$pkg" 2>/dev/null) || continue
    case "$v" in 'ii '*) printf 'compose=%s\n' "${v##* }"; break;; esac
  done
fi`

var factLine = regexp.MustCompile(`^([a-z]+)=([^\p{C}]{1,200})$`)
var engineVersion = regexp.MustCompile(`^[a-zA-Z0-9+_.-]{1,128}$`)

type configurationSample struct {
	ID     string            `json:"serverId"`
	Name   string            `json:"serverName"`
	At     int64             `json:"sampledAt"`
	Status string            `json:"status"`
	Reason string            `json:"reason,omitempty"`
	Facts  map[string]string `json:"facts"`
}

func missingSample(t sshTarget, reason string) configurationSample {
	return configurationSample{t.ID, t.Name, now(), "UNAVAILABLE", reason, map[string]string{}}
}

func (q *request) probeConfiguration(ctx context.Context, t sshTarget) configurationSample {
	s := missingSample(t, "无法连接或验证 SSH 主机")
	release, err := q.api.Connections.Acquire(ctx, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if err != nil {
		s.Reason = "等待 SSH 连接超时"
		return s
	}
	defer release()
	err = q.withDockerSSH(ctx, t, func(c *transport.SSHClient) error {
		session, e := c.NewSession()
		if e == nil {
			var out probeOutput
			session.Stdout = &out
			session.Stderr = io.Discard
			e = session.Run(linuxConfigurationProbe)
			session.Close()
			if !out.overflow {
				lines := strings.Split(out.String(), "\n")
				if e != nil {
					lines = lines[:len(lines)-1]
				}
				for _, line := range lines {
					match := factLine.FindStringSubmatch(strings.TrimSuffix(line, "\r"))
					if match != nil && match[1] != "docker" && slices.Contains(configurationFields, match[1]) {
						s.Facts[match[1]] = match[2]
					}
				}
			}
		}
		engine, err := dockerendpoint.Open(t.Socket, c.DialContext)
		if err == nil {
			defer engine.Close()
			check, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			v, err := engine.ServerVersion(check, client.ServerVersionOptions{})
			if err == nil && engineVersion.MatchString(v.Version) {
				s.Facts["docker"] = v.Version
			}
		}
		s.Reason = "主机未返回可读配置字段"
		if len(s.Facts) > 0 {
			s.Status = "PARTIAL"
			s.Reason = "部分主机配置字段不可读取"
			if e == nil && len(s.Facts) == len(configurationFields) {
				s.Status = "OK"
				s.Reason = ""
			}
		}
		return nil
	})
	if errors.Is(err, transport.ErrChangedHostKey) {
		s.Reason = "SSH 主机指纹已变化"
	}
	s.At = now()
	return s
}

func sampleConcurrency() int {
	n, err := strconv.Atoi(os.Getenv("CONFIGURATION_SAMPLE_CONCURRENCY"))
	if err != nil || n < 1 || n > 16 {
		return 4
	}
	return n
}

func (q *request) inspectionHostAllowed(t sshTarget, automatic bool) (bool, error) {
	sql := "select exists(select 1 from servers s join credentials c on c.id=s.credential_id where s.id=? and s.is_active=1 and s.host=? and s.port=? and s.username=? and s.docker_socket_path=? and s.host_key_fingerprint=? and c.id=? and c.nonce=? and c.status='ACTIVE' and c.type in ('SSH_PASSWORD','SSH_KEY')"
	if automatic {
		sql += " and s.automatic_execution_credential_nonce=c.nonce"
	}
	var ok bool
	err := q.row(sql+")", t.ID, t.Host, t.Port, t.Username, t.Socket, t.Fingerprint, t.CredentialID, t.Nonce).Scan(&ok)
	return ok, err
}

// Share the database admission guard with scheduled samplers and other API processes.
func (q *request) collectConfiguration(t sshTarget, limit int, automatic bool) (configurationSample, error) {
	if t.Nonce == "" || t.Fingerprint == "" {
		return missingSample(t, "缺少可用 SSH 凭据或已确认的主机指纹"), nil
	}
	key, lease, start := dockerEndpoint(t), uuid.NewString(), now()
	var waiting string
	for {
		var acquired bool
		var cached *configurationSample
		_, err := q.jobTransaction(func() (any, error) {
			if _, e := q.exec("update configuration_probe_guard set id=1 where id=1"); e != nil {
				return nil, e
			}
			allowed, e := q.inspectionHostAllowed(t, automatic)
			if e != nil {
				return nil, e
			}
			if !allowed {
				s := missingSample(t, "服务器身份已变化或缺少自动执行授权")
				cached = &s
				return nil, nil
			}
			rows, e := q.rows("select * from configuration_probe_hosts where server_id=?", t.ID)
			if e != nil {
				return nil, e
			}
			at := now()
			if len(rows) > 0 {
				r := rows[0]
				completed, _ := r["completed_at"].(int64)
				if r["result_identity"] == key && (completed > start || waiting != "" && r["result_lease"] == waiting) {
					var s configurationSample
					if e = json.Unmarshal([]byte(field(r, "sample_json")), &s); e != nil {
						return nil, e
					}
					cached = &s
					return nil, nil
				}
				if r["lease_until"].(int64) > at {
					if r["identity_key"] == key {
						waiting = field(r, "lease")
					}
					return nil, nil
				}
			}
			var count int
			if e = q.row("select count(*) from configuration_probe_hosts where lease_until>?", at).Scan(&count); e != nil || count >= limit {
				return nil, e
			}
			_, e = q.exec("insert into configuration_probe_hosts(server_id,lease,lease_until,identity_key) values(?,?,?,?) on conflict(server_id) do update set lease=excluded.lease,lease_until=excluded.lease_until,identity_key=excluded.identity_key", t.ID, lease, at+45000, key)
			acquired = e == nil
			return nil, e
		})
		if err != nil {
			return configurationSample{}, err
		}
		if cached != nil {
			return *cached, nil
		}
		if acquired {
			break
		}
		select {
		case <-q.Context().Done():
			return configurationSample{}, q.Context().Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	ctx, cancel := context.WithTimeout(q.Context(), 20*time.Second)
	defer cancel()
	s := q.probeConfiguration(ctx, t)
	allowed, err := q.inspectionHostAllowed(t, automatic)
	if err != nil {
		return configurationSample{}, err
	}
	if !allowed {
		_, err = q.exec("update configuration_probe_hosts set lease=null,lease_until=0 where server_id=? and lease=?", t.ID, lease)
		return missingSample(t, "服务器身份或自动执行授权在采样期间已变化"), err
	}
	at := now()
	result, err := q.exec("update configuration_probe_hosts set lease=null,lease_until=0,result_lease=?,result_identity=?,completed_at=?,sample_json=? where server_id=? and lease=? and lease_until>?", lease, key, at, encode(s), t.ID, lease, at)
	if err != nil {
		return s, err
	}
	n, err := result.RowsAffected()
	if n != 1 {
		return missingSample(t, "采集租约已失效"), err
	}
	return s, err
}
