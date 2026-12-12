package control

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/Yui100901/veyops/internal/imagearchive"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

func (q *request) backupAppTransfer(ctx context.Context, c *client.Client, row object, dir string, verify func() error) error {
	input, err := parseObject(row["request_json"])
	options := obj(input["options"])
	engine := field(row, "engine_id")
	if err != nil || input["kind"] != "BACKUP" || options == nil {
		return errAppPackage
	}
	check := func() (object, error) {
		if err := verify(); err != nil {
			return nil, err
		}
		m, pin, blocks, err := appCapturePlan(ctx, c, engine, options, false)
		if err != nil || pin != row["fingerprint"] || len(blocks) != 0 {
			return nil, errAppPackage
		}
		return m, nil
	}
	m, err := check()
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var total int64
	for i, v := range items(m["images"]) {
		im := obj(v)
		id := field(im, "id")
		status := "REFERENCE"
		if options["offline"] == true {
			tmp := uuid.NewString()
			result, err := imagearchive.ExportArtifact(ctx, c, root, tmp, engine, id, id, func(context.Context) error { return verify() })
			if err != nil {
				return err
			}
			total += result.Bytes
			if total > packageLimit || result.Config != id || result.Platform != im["platform"] {
				return errAppPackage
			}
			file := fmt.Sprintf("image-%d.tgz", i)
			if err = root.Rename(tmp+".tar.gz", file); err != nil {
				return err
			}
			im["archive"] = object{"file": file, "bytes": result.Bytes, "sha256": result.Checksum}
			status = "EXPORTED"
		}
		if err = q.appJournal(row, "image", id, status, ""); err != nil {
			return err
		}
	}
	for i, v := range items(m["volumes"]) {
		vol := obj(v)
		name := field(vol, "name")
		if !slices.Contains(items(options["volumes"]), any(name)) {
			if err = q.appJournal(row, "volume", name, "NOT_COPIED", ""); err != nil {
				return err
			}
			continue
		}
		if err = q.appJournal(row, "volume", name, "COPYING", ""); err != nil {
			return err
		}
		var image string
		for _, cv := range items(m["containers"]) {
			for _, mv := range items(obj(cv)["mounts"]) {
				mount := obj(mv)
				if mount["source"] == name && mount["kind"] == "named" {
					image = field(obj(cv), "image")
				}
			}
		}
		file := fmt.Sprintf("volume-%d.tar", i)
		if _, err = check(); err == nil {
			err = appVolumeHelper(ctx, c, field(row, "id"), name, image, false, verify, func(id, p string) error {
				f, e := root.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
				if e != nil {
					return e
				}
				defer f.Close()
				read := func(dst io.Writer) (object, error) {
					res, e := c.CopyFromContainer(ctx, id, client.CopyFromContainerOptions{SourcePath: p + "/."})
					if e != nil {
						return nil, e
					}
					defer res.Content.Close()
					return appVolumeTree(ctx, io.TeeReader(res.Content, dst))
				}
				digest := sha256.New()
				tree, e := read(io.MultiWriter(f, digest))
				if e != nil {
					return e
				}
				st, e := f.Stat()
				if e != nil {
					return e
				}
				total += st.Size()
				if total > packageLimit {
					return errAppPackage
				}
				if e = verify(); e != nil {
					return e
				}
				other, e := read(io.Discard)
				if e != nil || selectionHash(other) != selectionHash(tree) {
					return errAppPackage
				}
				vol["archive"] = object{"file": file, "bytes": st.Size(), "sha256": fmt.Sprintf("%x", digest.Sum(nil))}
				vol["tree"] = tree
				return f.Close()
			})
		}
		if err != nil {
			_ = q.appJournal(row, "volume", name, "FAILED", "")
			return err
		}
		tree := obj(vol["tree"])
		status := "VERIFIED"
		if tree["files"] == 0 && tree["directories"] == 0 {
			status = "EMPTY"
		}
		if err = q.appJournal(row, "volume", name, status, fmt.Sprintf("%v 文件 · %v 字节 · %v", tree["files"], tree["bytes"], tree["digest"])); err != nil {
			return err
		}
	}
	if _, err = check(); err != nil {
		return err
	}
	m["created"] = now()
	manifest, state, sealed, err := q.sealApp(ctx, dir, m)
	if err != nil {
		return err
	}
	if err = verify(); err != nil {
		return err
	}
	_, err = q.registerApp(field(row, "package_id"), field(input, "name"), manifest, state, sealed, row)
	return err
}
