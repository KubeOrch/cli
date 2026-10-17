//go:build !windows

package recovery

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

type privateOwnershipInfo struct {
	os.FileInfo
	metadata any
}

func (i privateOwnershipInfo) Sys() any { return i.metadata }

func TestProtectedUnixInputRequiresCurrentOwnerAndPrivatePermissions(t *testing.T) {
	file := filepath.Join(t.TempDir(), "private")
	if err := os.WriteFile(file, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	if !privateFile(file, info) {
		t.Fatal("current-owner private input must be admitted")
	}
	foreign := *info.Sys().(*syscall.Stat_t)
	foreign.Uid++
	if privateFile(file, privateOwnershipInfo{FileInfo: info, metadata: &foreign}) {
		t.Fatal("a different owner must reject even with mode 0600")
	}
	if privateFile(file, privateOwnershipInfo{FileInfo: info}) {
		t.Fatal("unknown ownership must reject")
	}
	if err = os.Chmod(file, 0640); err != nil {
		t.Fatal(err)
	}
	info, err = os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	if privateFile(file, info) {
		t.Fatal("group-readable input must reject")
	}
}
