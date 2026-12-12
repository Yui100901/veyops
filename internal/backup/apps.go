package backup

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/google/uuid"
)

const appDirectory = "app-transfers"

type appEntry struct {
	path string
	size int64
}

func validAppPath(path string) bool {
	id := strings.TrimSuffix(strings.TrimPrefix(path, appDirectory+"/"), ".veyapp")
	u, err := uuid.Parse(id)
	return err == nil && path == appDirectory+"/"+u.String()+".veyapp"
}

// Only registered, sealed packages are durable. In particular, never infer a
// package from its filename in a folder containing transient plaintext.
func appCatalog(ctx context.Context, tx *sql.Tx) ([]appEntry, error) {
	var enabled bool
	if err := tx.QueryRowContext(ctx, "select exists(select 1 from kysely_migration where name='090_docker_app_transfers')").Scan(&enabled); err != nil {
		return nil, err
	}
	if !enabled { // Older installations predate the transfer catalogue.
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, "select id, bytes from docker_app_packages order by id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var apps []appEntry
	for rows.Next() {
		var id string
		var size int64
		if err := rows.Scan(&id, &size); err != nil {
			return nil, err
		}
		path := appDirectory + "/" + id + ".veyapp"
		if !validAppPath(path) || size <= secrets.PackageHeaderSize+16 {
			return nil, errors.New("invalid application package registration")
		}
		apps = append(apps, appEntry{path, size})
	}
	return apps, rows.Err()
}

// Authenticate the wrapped key on the private copy without expanding a
// multi-gigabyte package. The signed backup manifest binds its entire ciphertext.
func (a appEntry) check(root *os.Root, key []byte) error {
	f, err := checkedFile(root, a.path)
	if err != nil {
		return err
	}
	defer f.Close()
	var header [secrets.PackageHeaderSize]byte
	info, err := f.Stat()
	if err != nil || info.Size() != a.size {
		return errors.New("application package size differs from registration")
	}
	if _, err = io.ReadFull(f, header[:]); err != nil {
		return err
	}
	v, err := secrets.New(key)
	if err != nil {
		return err
	}
	_, err = v.RewrapPackageHeader(header[:], key)
	return err
}
