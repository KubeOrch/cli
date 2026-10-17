//go:build !windows

package recovery

import (
	"os"
	"syscall"
)

func Protect(path string, directory bool) error {
	mode := os.FileMode(0600)
	if directory {
		mode = 0700
	}
	return os.Chmod(path, mode)
}
func privateFile(_ string, info os.FileInfo) bool {
	state, ok := info.Sys().(*syscall.Stat_t)
	return ok && state.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0077 == 0
}
func isReparse(_ string, info os.FileInfo) bool { return info.Mode()&os.ModeSymlink != 0 }
func singleLink(_ *os.File, info os.FileInfo) bool {
	state, ok := info.Sys().(*syscall.Stat_t)
	return ok && state.Nlink == 1
}
