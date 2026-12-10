package imagearchive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
)

// VerifiedUpload returns a private copy of the bytes authorized by the upload
// preview. Never feed bytes from a mutable source to the daemon after hashing it.
func VerifiedUpload(ctx context.Context, dir, id, key, sum string, size int64) (*os.File, error) {
	if size <= 0 || size > 2<<30 || len(sum) != 64 {
		return nil, archiveError("上传归档大小或摘要无效")
	}
	root, err := taskFolder(dir, id, key)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := path.Base(key) + ".image-import.tar"
	stat, err := root.Lstat(name)
	if err != nil || !stat.Mode().IsRegular() || stat.Size() != size {
		return nil, archiveError("上传归档已截断、被替换或不存在")
	}
	in, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	f, err := os.CreateTemp(dir, ".image-upload-*")
	if err != nil {
		return nil, err
	}
	bad := func(err error) (*os.File, error) { f.Close(); os.Remove(f.Name()); return nil, err }
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(in, size+1))
	if err != nil || n != size || hex.EncodeToString(hash.Sum(nil)) != sum {
		return bad(archiveError("上传归档已截断或校验摘要不匹配"))
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return bad(err)
	}
	if err = ctx.Err(); err != nil {
		return bad(err)
	}
	return f, nil
}

func OpenDownload(dir, id, key string) (*os.File, error) {
	root, err := taskFolder(dir, id, key)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := path.Base(key) + ".image.tar.gz"
	stat, err := root.Lstat(name)
	if err != nil || !stat.Mode().IsRegular() {
		return nil, errors.New("export unavailable")
	}
	return root.Open(name)
}
