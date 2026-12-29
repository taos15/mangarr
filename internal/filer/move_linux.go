package filer

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

const canExchange = true

func moveExclusive(src, dst string) error {
	return unix.Renameat2(unix.AT_FDCWD, src, unix.AT_FDCWD, dst, unix.RENAME_NOREPLACE)
}

func publishCopy(src, dst string) error {
	err := moveExclusive(src, dst)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) {
		return os.Link(src, dst) // safe fallback where exclusive rename is unavailable but links work
	}
	return err
}

func exchange(src, dst string) error {
	err := unix.Renameat2(unix.AT_FDCWD, src, unix.AT_FDCWD, dst, unix.RENAME_EXCHANGE)
	switch err {
	case unix.ENOSYS, unix.EINVAL, unix.EOPNOTSUPP, unix.EXDEV:
		return fmt.Errorf("%w: atomic exchange unavailable: %w", errRepairDeferred, err)
	}
	return err
}

// Unlike a cooperative lock, a read lease refuses existing write handles and
// delays new write opens until we close it. Fail closed if leases are unavailable.
func leaseDisplaced(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if _, err := unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_RDLCK); err != nil {
		_ = f.Close()
		switch err {
		case unix.EAGAIN, unix.EACCES, unix.EPERM, unix.ENOSYS, unix.EINVAL, unix.EOPNOTSUPP:
			return nil, fmt.Errorf("%w: read lease unavailable: %w", errRepairDeferred, err)
		}
		return nil, err
	}
	return f, nil
}

func checkLease(f *os.File) error {
	typ, err := unix.FcntlInt(f.Fd(), unix.F_GETLEASE, 0)
	if err != nil {
		return err
	}
	if typ != unix.F_RDLCK {
		return fmt.Errorf("%w: read lease was broken", errRepairDeferred)
	}
	return nil
}
