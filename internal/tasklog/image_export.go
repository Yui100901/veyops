package tasklog

import (
	"errors"
	"os"
	"regexp"
	"strings"

	"github.com/Yui100901/veyops/internal/archivefile"
)

var exportMonth = regexp.MustCompile(`^logs/[0-9]{4}/(0[1-9]|1[012])$`)
var ErrExportDirectory = errors.New("镜像任务目录无效")

// OpenImageExport reads an existing published task attachment without creating directories.
func OpenImageExport(dir, id, key string) (*os.File, error) {
	slash := strings.LastIndexByte(key, '/')
	if slash < 0 || !serverID.MatchString(id) || key[slash+1:] != id+".log" || !exportMonth.MatchString(key[:slash]) {
		return nil, os.ErrNotExist
	}
	root, err := archivefile.Directory(dir, strings.Split(key[:slash], "/")...)
	if err != nil {
		return nil, ErrExportDirectory
	}
	defer root.Close()
	name := id + ".log.image.tar.gz"
	f, err := archivefile.Open(root, name)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || info.Size() == 0 || !singleLink(root, name, info) {
		f.Close()
		return nil, os.ErrInvalid
	}
	return f, nil
}
