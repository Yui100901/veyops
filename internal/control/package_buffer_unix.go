//go:build unix

package control

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// VEYAPP01 authenticates the whole tar in a single GCM message. Map only
// private, already-written staging files so a 4 GiB bundle need not fit in Go's heap.
func withPackageBuffer(f *os.File, size int, work func([]byte) error) error {
	buf, err := unix.Mmap(int(f.Fd()), 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return err
	}
	defer unix.Munmap(buf)
	if err := work(buf); err != nil {
		return err
	}
	return errors.Join(unix.Msync(buf, unix.MS_SYNC), f.Sync())
}
