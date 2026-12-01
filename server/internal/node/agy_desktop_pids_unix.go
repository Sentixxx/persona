//go:build !windows

package node

import (
	"os"
	"syscall"
)

func agyDesktopFileOwnedByCurrentUser(info os.FileInfo) bool {
	if info == nil || info.Mode().Perm()&0o077 != 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return int(st.Uid) == os.Getuid()
}
