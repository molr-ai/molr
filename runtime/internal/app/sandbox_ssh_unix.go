//go:build !windows

package app

import (
	"os"
	"syscall"
)

func privateSSHKey(_ *os.File, info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 1 && int(st.Uid) == os.Geteuid() && info.Mode().Perm()&0077 == 0
}
