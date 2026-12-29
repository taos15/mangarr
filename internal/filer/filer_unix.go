//go:build !windows

package filer

import (
	"fmt"
	"os"
	"syscall"
)

func fileID(info os.FileInfo) string {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
	}
	return ""
}

func sameAccess(a, b os.FileInfo) bool {
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	return okA && okB && sa.Uid == sb.Uid && sa.Gid == sb.Gid && a.Mode() == b.Mode()
}

// sameDevice reports whether two files live on the same filesystem device.
// Used to tell "an existing destination that is a different file" (a real
// conflict) from "an existing destination that is a byte-copy made by the
// cross-device hardlink fallback" (not a conflict). When the device cannot be
// determined the answer is true, so the conservative outcome is a reported
// conflict rather than a silent skip.
func sameDevice(a, b os.FileInfo) bool {
	sa, ok1 := a.Sys().(*syscall.Stat_t)
	sb, ok2 := b.Sys().(*syscall.Stat_t)
	if !ok1 || !ok2 {
		return true
	}
	return sa.Dev == sb.Dev
}
