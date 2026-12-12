package control

import (
	"context"
	"errors"
	"maps"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/pgarchive"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/google/uuid"
)

func (w *protectionWork) target(endpoint object) sshTarget {
	return w.targets[field(obj(endpoint["target"]), "id")]
}

func (w *protectionWork) remote(ctx context.Context, t sshTarget, action string, args object, fallback protectionError) (object, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	release, err := w.api.Connections.Acquire(ctx, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if err != nil {
		return nil, fallback
	}
	defer release()
	var out object
	err = w.api.recoveryRequest(ctx).withDockerSSH(ctx, t, func(c *transport.SSHClient) error {
		if err := w.stage(ctx, "", nil); err != nil {
			return pgFailure(err, pgAuth)
		}
		input := maps.Clone(args)
		input["action"] = action
		var code string
		var e error
		out, code, e = pgarchive.Execute(c, input)
		if e != nil {
			if errors.Is(e, pgarchive.ErrUnknown) && (action == "publish" || action == "remove" || action == "restore") {
				w.uncertain = true
			}
			return pgFailure(protectionError(code), fallback)
		}
		return nil
	})
	if err != nil {
		return nil, pgFailure(err, fallback)
	}
	return out, nil
}

func (w *protectionWork) hostID(ctx context.Context, t sshTarget, fallback protectionError) (string, error) {
	out, err := w.remote(ctx, t, "identity", object{}, fallback)
	if err != nil {
		return "", err
	}
	id := field(out, "hostId")
	if !planHash.MatchString(id) {
		return "", pgIsolation
	}
	return id, nil
}

func (w *protectionWork) staged(ctx context.Context, t sshTarget, hostID, dir string, fallback protectionError, work func(object, string) error) (err error) {
	id := uuid.NewString()
	args := object{"hostId": hostID, "stageId": id}
	root := "/tmp"
	if dir != "" {
		if len(dir) > 1024 || !vaultPath.MatchString(dir) {
			return pgStorage
		}
		args["directory"] = dir
		root = dir + "/.veyops-postgres"
	}
	expected := root + "/veyops-pg-" + id + "/archive"
	out, err := w.remote(ctx, t, "stage", args, fallback)
	if err != nil {
		return err
	}
	if out["stage"] != expected {
		return fallback
	}
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if _, e := w.remote(clean, t, "cleanup", args, pgCleanup); e != nil {
			w.uncertain = true
			if err == nil {
				err = e
			}
		}
	}()
	return work(args, expected)
}

func (w *protectionWork) login(ctx context.Context, ep object) (object, error) {
	var key secrets.Envelope
	q := w.api.recoveryRequest(ctx)
	if w.api.Vault == nil || q.row("select ciphertext,nonce,auth_tag from credentials where id=? and nonce=? and type='USERNAME_PASSWORD' and status='ACTIVE'", ep["credentialId"], ep["credentialNonce"]).Scan(&key.Ciphertext, &key.Nonce, &key.Tag) != nil {
		return nil, pgAuth
	}
	value, err := w.api.Vault.Open(key)
	if err != nil || value["username"] == "" || value["password"] == "" {
		return nil, pgAuth
	}
	return object{"username": value["username"], "password": value["password"], "database": ep["database"], "port": ep["port"]}, nil
}

// Never hold one file slot while waiting for the other. The vault may also
// host the isolated validation cluster, so both SFTP channels may share SSH.
func (w *protectionWork) transfer(ctx context.Context, from sshTarget, source string, to sshTarget, destination string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	first := net.JoinHostPort(from.Host, strconv.Itoa(from.Port))
	second := net.JoinHostPort(to.Host, strconv.Itoa(to.Port))
	for {
		release, err := w.api.Connections.Acquire(ctx, first, true)
		if err != nil {
			return pgStorage
		}
		if done, ok := w.api.Connections.TryAcquire(second, true); ok {
			defer release()
			defer done()
			break
		}
		release()
		select {
		case <-ctx.Done():
			return pgStorage
		case <-time.After(100 * time.Millisecond):
		}
	}
	q := w.api.recoveryRequest(ctx)
	err := q.withDockerSSH(ctx, from, func(a *transport.SSHClient) error {
		relay := func(b *transport.SSHClient) error {
			if err := w.stage(ctx, "", nil); err != nil {
				return pgAuth
			}
			return pgarchive.Transfer(ctx, a, source, b, destination, int64(w.archive["size"].(float64)), field(w.archive, "sha256"))
		}
		if from.ID == to.ID {
			return relay(a)
		}
		return q.withDockerSSH(ctx, to, relay)
	})
	if errors.Is(err, pgarchive.ErrIntegrity) {
		return pgIntegrity
	}
	if err != nil {
		return pgFailure(err, pgStorage)
	}
	return nil
}

func (w *protectionWork) backup(ctx context.Context) error {
	source := obj(w.config["source"])
	src, vault := w.target(source), w.target(w.storage)
	dir := field(w.storage, "directory")
	if len(dir) > 1024 || !vaultPath.MatchString(dir) {
		return pgStorage
	}
	production, err := w.hostID(ctx, src, pgBackup)
	if err != nil {
		return err
	}
	storage, err := w.hostID(ctx, vault, pgStorage)
	if err != nil {
		return err
	}
	if production == storage {
		return pgIsolation
	}
	return w.staged(ctx, src, production, "", pgBackup, func(stage object, path string) error {
		if err := w.stage(ctx, "DUMP", nil); err != nil {
			return err
		}
		login, err := w.login(ctx, source)
		if err != nil {
			return err
		}
		maps.Copy(login, stage)
		dump, err := w.remote(ctx, src, "dump", login, pgBackup)
		if err != nil {
			return err
		}
		a := selectFields(dump, "size", "sha256", "sourceSystemId", "dumpMajor")
		a["id"], a["path"] = w.copyID, dir+"/.veyops-postgres/"+w.copyID+".dump"
		a["sourceHostId"], a["storageHostId"] = production, storage
		if a["dumpMajor"] == nil || !validProtectionArchive(a, dir) {
			return pgBackup
		}
		w.archive = a
		return w.staged(ctx, vault, storage, dir, pgStorage, func(stage object, dst string) error {
			if err := w.stage(ctx, "TRANSFER_TO_VAULT", nil); err != nil {
				return err
			}
			if err := w.transfer(ctx, src, path, vault, dst); err != nil {
				return err
			}
			if err := w.stage(ctx, "PUBLISH", nil); err != nil {
				return err
			}
			args := archiveArgs(a, w.storage)
			args["stageId"] = stage["stageId"]
			_, err := w.remote(ctx, vault, "publish", args, pgStorage)
			return err
		})
	})
}

func archiveArgs(a, v object) object {
	return object{"directory": v["directory"], "hostId": a["storageHostId"], "id": a["id"], "sha256": a["sha256"], "size": a["size"]}
}

func (w *protectionWork) verify(ctx context.Context) error {
	a := w.archive
	source, validation := obj(w.config["source"]), obj(w.config["validation"])
	src, vault, drill := w.target(source), w.target(w.storage), w.target(validation)
	if _, err := w.remote(ctx, vault, "inspect", archiveArgs(a, w.storage), pgStorage); err != nil {
		return err
	}
	production, err := w.hostID(ctx, src, pgIsolation)
	if err != nil {
		return err
	}
	target, err := w.hostID(ctx, drill, pgRestore)
	if err != nil {
		return err
	}
	if target == production || target == a["sourceHostId"] {
		return pgIsolation
	}
	login, err := w.login(ctx, source)
	if err != nil {
		return err
	}
	login["hostId"] = production
	cluster, err := w.remote(ctx, src, "cluster", login, pgIsolation)
	if err != nil {
		return err
	}
	current := field(cluster, "systemId")
	if !pgSystemID.MatchString(current) {
		return pgIsolation
	}
	return w.staged(ctx, drill, target, "", pgRestore, func(stage object, dst string) error {
		if err := w.stage(ctx, "TRANSFER_TO_DRILL", nil); err != nil {
			return err
		}
		if err := w.transfer(ctx, vault, field(a, "path"), drill, dst); err != nil {
			return err
		}
		if err := w.stage(ctx, "RESTORE_AND_CHECK", nil); err != nil {
			return err
		}
		args, err := w.login(ctx, validation)
		if err != nil {
			return err
		}
		maps.Copy(args, stage)
		maps.Copy(args, selectFields(a, "sourceSystemId", "sha256", "size", "dumpMajor"))
		args["currentSourceSystemId"], args["check"] = current, w.config["check"]
		out, err := w.remote(ctx, drill, "restore", args, pgRestore)
		if err != nil {
			return err
		}
		db := "veyops_verify_" + strings.ReplaceAll(field(stage, "stageId"), "-", "")
		system := field(out, "systemId")
		if out["database"] != db || !pgSystemID.MatchString(system) || system == a["sourceSystemId"] || system == current || !inRange(out["restoreMajor"], 10, 999, true) {
			return pgRestore
		}
		w.verifiedDB = db
		return nil
	})
}

func (w *protectionWork) remove(ctx context.Context, a, v object) error {
	_, err := w.remote(ctx, w.target(v), "remove", archiveArgs(a, v), pgCleanup)
	return err
}
