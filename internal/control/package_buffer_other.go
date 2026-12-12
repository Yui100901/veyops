//go:build !unix

package control

import "os"

// Without a mapped-file backend keep a fixed memory ceiling per active import.
func withPackageBuffer(f *os.File, size int, work func([]byte) error) error {
	if size > 128<<20 {
		return errMediaSpace
	}
	buf := make([]byte, size)
	defer clear(buf)
	if _, err := f.ReadAt(buf, 0); err != nil {
		return err
	}
	if err := work(buf); err != nil {
		return err
	}
	_, err := f.WriteAt(buf, 0)
	return err
}
