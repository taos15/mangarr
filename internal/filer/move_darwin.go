package filer

import "golang.org/x/sys/unix"

func moveExclusive(src, dst string) error {
	return unix.RenamexNp(src, dst, unix.RENAME_EXCL)
}

func publishCopy(src, dst string) error { return moveExclusive(src, dst) }
