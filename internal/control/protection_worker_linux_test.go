package control

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/pgarchive"
	"github.com/Yui100901/veyops/internal/tasklog"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/google/uuid"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Run the embedded helper and real SFTP on loopback. Only the machine ID
// differs between test hosts. No credentials are accepted in the command.
func protectionHostFixture(t *testing.T, password string) (int, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "machine-id"), []byte(randomHex(16)), 0600); err != nil {
		t.Fatal(err)
	}
	config := ssh.ServerConfig{PasswordCallback: func(m ssh.ConnMetadata, key []byte) (*ssh.Permissions, error) {
		if m.User() == "ops" && string(key) == password && len(password) >= 32 {
			return nil, nil
		}
		return nil, errors.New("bad password")
	}}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serve := func(ch ssh.Channel, requests <-chan *ssh.Request) {
		defer ch.Close()
		for req := range requests {
			var p struct{ Command string }
			if ssh.Unmarshal(req.Payload, &p) != nil {
				req.Reply(false, nil)
				continue
			}
			switch {
			case req.Type == "subsystem" && p.Command == "sftp":
				req.Reply(true, nil)
				server, err := sftp.NewServer(ch)
				if err != nil {
					t.Error(err)
					return
				}
				defer server.Close()
				_ = server.Serve()
				return
			case req.Type == "exec" && p.Command == pgarchive.Command:
				req.Reply(true, nil)
				command := exec.CommandContext(t.Context(), "/bin/sh", "-c", strings.Replace(p.Command, "/etc/machine-id", "machine-id", 1))
				command.Dir = dir
				command.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH")}
				command.Stdin, command.Stdout, command.Stderr = ch, ch, ch.Stderr()
				code := uint32(0)
				if err := command.Run(); err != nil {
					code = 1
				}
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
				return
			default:
				req.Reply(false, nil)
			}
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer conn.Close()
				client, channels, requests, err := ssh.NewServerConn(conn, &config)
				if err != nil {
					return
				}
				defer client.Close()
				go ssh.DiscardRequests(requests)
				for req := range channels {
					if req.ChannelType() != "session" {
						req.Reject(ssh.UnknownChannelType, "session required")
						continue
					}
					ch, requests, err := req.Accept()
					if err != nil {
						return
					}
					wg.Go(func() { serve(ch, requests) })
				}
			})
		}
	})
	t.Cleanup(func() { listener.Close(); wg.Wait() })
	return listener.Addr().(*net.TCPAddr).Port, ssh.FingerprintSHA256(signer.PublicKey())
}

func protectionCluster(t *testing.T, admin string) (int, func(string) string) {
	t.Helper()
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	password := filepath.Join(dir, "password")
	if err := os.WriteFile(password, []byte(admin+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Env = append(os.Environ(), "PGPASSWORD="+admin)
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v %s", name, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	run("initdb", "-D", data, "--no-locale", "-E", "UTF8", "-U", "postgres", "--auth-local=trust", "--auth-host=scram-sha-256", "--pwfile="+password)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "log"), "-o", "-p "+strconv.Itoa(port)+" -c unix_socket_directories='' -c jit=off -c listen_addresses=127.0.0.1 -c shared_buffers=16MB", "start")
	t.Cleanup(func() {
		if err := exec.Command("pg_ctl", "-D", data, "-m", "fast", "stop").Run(); err != nil {
			t.Error(err)
		}
	})
	return port, func(statement string) string {
		return run("psql", "-h", "127.0.0.1", "-p", strconv.Itoa(port), "-U", "postgres", "-d", "postgres", "-X", "-qAt", "-v", "ON_ERROR_STOP=1", "-c", statement)
	}
}

func TestProtectionWorker(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("initdb needs an unprivileged user")
	}
	for _, name := range []string{"initdb", "pg_ctl", "psql", "pg_dump", "pg_restore", "python3"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip("requires " + name)
		}
	}
	admin, drill, sshPassword := randomHex(24), randomHex(24), randomHex(24)
	production, sqlSource := protectionCluster(t, admin)
	validation, sqlDrill := protectionCluster(t, admin)
	sqlSource("create table public.marker(value text); insert into public.marker values ('orders');")
	sqlDrill("create role drill login createdb password '" + drill + "'; grant execute on function pg_catalog.pg_control_system() to drill;")
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newArtifactFixture(t, driver, location)
		q := f.q
		q.user.ID = "u"
		credential := func(id, typ, user, password string) string {
			key, err := q.api.Vault.Seal(map[string]string{"username": user, "password": password})
			if err != nil {
				t.Fatal(err)
			}
			f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,?,?,?,?,?,'u',0,0)", id, id, typ, key.Ciphertext, key.Nonce, key.Tag)
			return key.Nonce
		}
		nonce := credential("ssh", "SSH_PASSWORD", "ops", sshPassword)
		host := func(name string) object {
			port, fp := protectionHostFixture(t, sshPassword)
			id := uuid.NewString()
			f.put(t, "insert into servers(id,name,host,port,username,credential_id,host_key_fingerprint,automatic_execution_credential_nonce,created_at,updated_at) values(?,?,'127.0.0.1',?,'ops','ssh',?,?,0,0)", id, name, port, fp, nonce)
			target, err := q.protectionHost(id, true)
			if err != nil {
				t.Fatal(err)
			}
			return target
		}
		endpoint := func(name, user, password string, port int) object {
			return object{"target": host(name), "database": "postgres", "port": port, "credentialId": name, "credentialNonce": credential(name, "USERNAME_PASSWORD", user, password)}
		}
		source := endpoint("source", "postgres", admin, production)
		storage := object{"target": host("storage"), "directory": f.root}
		check := object{"schema": "public", "table": "marker", "column": "value", "value": "orders"}
		config := object{"source": source, "storage": storage, "validation": endpoint("validation", "drill", drill, validation), "retentionDays": 1, "cron": "*/5 * * * *", "timeZone": "UTC", "check": check}
		f.put(t, "insert into service_protection_configs(service_id,project_id,config_json,owner_id,revision,cleanup_at,updated_at) values(?,?,?,'u',1,?,0)", f.service, f.project, encode(config), now())
		queue := taskworker.NewQueue(q.api.Database)
		queue.ServiceProtection = true
		h := taskworker.NewHost(queue, nil, f.root, 2)
		h.ServiceProtection = q.api.ProtectService
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- h.Run(ctx) }()
		t.Cleanup(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		run := func(kind, copyID, trigger, wantCode string) string {
			t.Helper()
			task, err := q.jobTransaction(func() (any, error) { return q.queueProtection(f.project, f.service, kind, copyID, trigger, now()) })
			if err != nil || task == "" {
				t.Fatalf("enqueue %s: %v", kind, err)
			}
			h.Wake()
			limit := time.Now().Add(30 * time.Second)
			for {
				var status, code, id, db string
				if err := q.row("select t.status,coalesce(j.error_code,''),coalesce(j.copy_id,''),coalesce(j.verified_database,'') from tasks t join service_protection_jobs j on j.task_id=t.id where t.id=?", task).Scan(&status, &code, &id, &db); err != nil {
					t.Fatal(err)
				}
				if status == "RUNNING" || status == "PENDING" {
					if time.Now().After(limit) {
						t.Fatalf("%s timed out in %s", kind, status)
					}
					time.Sleep(40 * time.Millisecond)
					continue
				}
				if code != wantCode || code == "" && status != "SUCCESS" || code != "" && status != "FAILED" {
					t.Fatalf("%s: %s code=%q expected=%q", kind, status, code, wantCode)
				}
				if kind == "VERIFY" && (strings.HasPrefix(db, "veyops_verify_") != (code == "")) {
					t.Fatalf("invalid verification receipt %q", db)
				}
				var mismatched int
				exit := 0
				if code != "" {
					exit = 1
				}
				if err := q.row("select count(*) from task_targets where task_id=? and (status<>? or coalesce(exit_code,-1)<>?)", task, status, exit).Scan(&mismatched); err != nil || mismatched != 0 {
					t.Fatalf("target receipt mismatch: %v", err)
				}
				if kind == "BACKUP" && code == "" {
					var key string
					if err := q.row("select log_file_key from tasks where id=?", task).Scan(&key); err != nil {
						t.Fatal(err)
					}
					if log, err := tasklog.Tail(f.root, key); err != nil || log != "DUMP\nTRANSFER_TO_VAULT\nPUBLISH\n" {
						t.Fatalf("unexpected backup stage log: %v", err)
					}
				}
				return id
			}
		}
		verified := run("BACKUP", "", "SCHEDULED", "")
		run("VERIFY", verified, "MANUAL", "")
		check["value"] = "missing"
		f.put(t, "update service_protection_configs set config_json=?", encode(config))
		run("VERIFY", verified, "MANUAL", "CHECK_FAILED")
		if sqlDrill("select count(*) from pg_database where datname like 'veyops_verify_%'") != "0" {
			t.Fatal("verification database left behind")
		}
		blocked := run("BACKUP", "", "MANUAL", "")
		old := at(storage, "target", "id")
		storage["target"] = host("new-storage")
		f.put(t, "update service_protection_configs set config_json=?", encode(config))
		f.put(t, "update servers set automatic_execution_credential_nonce=null where id=?", old)
		expired := run("BACKUP", "", "MANUAL", "")
		latest := run("BACKUP", "", "MANUAL", "")
		f.put(t, "update service_protection_copies set created_at=0 where id<>?", latest)
		run("CLEANUP", "", "RETENTION", "AUTHORIZATION_CHANGED")
		file := func(id string) string { return filepath.Join(f.root, ".veyops-postgres", id+".dump") }
		if _, err := os.Stat(file(expired)); !os.IsNotExist(err) {
			t.Fatal("expired copy still exists")
		}
		if _, err := os.Stat(file(blocked)); err != nil {
			t.Fatal("revoked vault was cleaned")
		}
		f.put(t, "update servers set automatic_execution_credential_nonce=? where id=?", nonce, old)
		run("CLEANUP", "", "RETENTION", "")
		if _, err := os.Stat(file(blocked)); !os.IsNotExist(err) {
			t.Fatal("reauthorized historical copy not removed")
		}
		for _, id := range []string{verified, latest} {
			if _, err := os.Stat(file(id)); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(file(latest), []byte("changed"), 0600); err != nil {
			t.Fatal(err)
		}
		run("VERIFY", latest, "MANUAL", "INTEGRITY_FAILED")
		f.put(t, "update servers set automatic_execution_credential_nonce=null where id=?", at(source, "target", "id"))
		run("BACKUP", "", "SCHEDULED", "AUTHORIZATION_CHANGED")
		f.put(t, "update credentials set nonce='rotated' where id='source'")
		run("BACKUP", "", "MANUAL", "AUTHORIZATION_CHANGED")
	})
}
