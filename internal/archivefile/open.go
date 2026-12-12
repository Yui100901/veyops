// Package archivefile opens retained archives under verified data directories.
package archivefile

import "os"

// Directory resolves each expected directory component under the pinned parent.
func Directory(base string, parts ...string) (*os.Root, error) {
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	for _, part := range parts {
		meta, err := root.Lstat(part)
		if err != nil {
			root.Close()
			return nil, err
		}
		if !meta.IsDir() {
			root.Close()
			return nil, os.ErrInvalid
		}
		child, err := root.OpenRoot(part)
		root.Close()
		if err != nil {
			return nil, err
		}
		info, err := child.Stat(".")
		if err != nil || !os.SameFile(meta, info) {
			child.Close()
			return nil, os.ErrInvalid
		}
		root = child
	}
	return root, nil
}

func Open(root *os.Root, name string) (*os.File, error) {
	meta, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if meta.Mode()&os.ModeSymlink != 0 {
		return nil, os.ErrNotExist
	}
	if !meta.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	f, err := root.OpenFile(name, archiveReadFlags, 0)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(meta, opened) {
		f.Close()
		return nil, os.ErrInvalid
	}
	return f, nil
}
