package recovery

import (
	"crypto/rand"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
)

func absoluteLocal(path string) bool {
	return filepath.IsAbs(path) && !strings.HasPrefix(path, `\\`) && !strings.HasPrefix(path, "//") && !strings.Contains(path, "://")
}
func validDockerHost(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host != "" || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || u.Opaque != "" || strings.ContainsAny(raw, "%\\\r\n\t") {
		return false
	}
	if u.Scheme == "unix" {
		return strings.HasPrefix(raw, "unix:///") && u.Path != "/" && path.Clean(u.Path) == u.Path
	}
	return u.Scheme == "npipe" && strings.HasPrefix(raw, "npipe:////./pipe/") && len(strings.TrimPrefix(raw, "npipe:////./pipe/")) > 0 && !strings.Contains(strings.TrimPrefix(raw, "npipe:////./pipe/"), "/")
}
func realAncestors(path string) bool {
	if !absoluteLocal(path) {
		return false
	}
	for {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || isReparse(path, info) {
			return false
		}
		parent := filepath.Dir(path)
		if parent == path {
			return true
		}
		path = parent
	}
}
func readPrivate(path string, limit int64) ([]byte, error) {
	if !absoluteLocal(path) || !realAncestors(filepath.Dir(path)) {
		return nil, ErrInvalid
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || isReparse(path, info) || info.Size() < 0 || info.Size() > limit {
		return nil, ErrInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, ErrInvalid
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !singleLink(f, opened) || !privateFile(path, opened) {
		return nil, ErrInvalid
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, ErrInvalid
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(opened, after) || after.Size() != opened.Size() || !after.ModTime().Equal(opened.ModTime()) {
		return nil, ErrInvalid
	}
	return raw, nil
}
func ReadSource(path string) (Source, error) {
	var source Source
	raw, err := readPrivate(path, MaxDescriptorBytes)
	if err != nil || strictDecode(raw, &source) != nil || !source.Valid() {
		return source, ErrInvalid
	}
	return source, nil
}
func ReadBackupKey(path string) ([]byte, error) {
	raw, err := readPrivate(path, 32)
	if err != nil || len(raw) != 32 {
		return nil, ErrInvalid
	}
	return raw, nil
}
func privateTemp() (string, error) {
	dir, err := os.MkdirTemp("", "kubeorch-recovery-")
	if err != nil {
		return "", ErrInvalid
	}
	if Protect(dir, true) != nil {
		_ = os.Remove(dir)
		return "", ErrInvalid
	}
	return dir, nil
}
func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", ErrInvalid
	}
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}
func absent(path string) bool {
	if !absoluteLocal(path) || !realAncestors(filepath.Dir(path)) {
		return false
	}
	_, err := os.Lstat(path)
	return os.IsNotExist(err)
}
func writeNew(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return ErrTarget
	}
	defer f.Close()
	if Protect(path, false) != nil {
		return ErrInvalid
	}
	if _, err = f.Write(raw); err != nil {
		return ErrInvalid
	}
	return f.Sync()
}
func atomicState(path string, raw []byte) error {
	if !realAncestors(filepath.Dir(path)) {
		return ErrInvalid
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".recovery-state-")
	if err != nil {
		return ErrInvalid
	}
	name := f.Name()
	defer os.Remove(name)
	if Protect(name, false) != nil {
		_ = f.Close()
		return ErrInvalid
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return ErrInvalid
	}
	if info, err := os.Lstat(path); err == nil && (!info.Mode().IsRegular() || isReparse(path, info)) {
		return ErrInvalid
	}
	if os.Rename(name, path) != nil {
		return ErrInvalid
	}
	return nil
}
