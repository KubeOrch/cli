package recovery

import (
	"os"
	"path/filepath"
)

// ReadProtectedLocal reads an explicit bounded private regular local file.
func ReadProtectedLocal(path string, limit int64) ([]byte, error) { return readPrivate(path, limit) }

// ProtectedDirectory validates a real, owner-private local directory and all ancestors.
func ProtectedDirectory(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && realAncestors(path) && privateFile(path, info)
}

// CreateProtectedDirectory reserves an absent local target without traversing links.
func CreateProtectedDirectory(path string) error {
	if !absent(path) || os.Mkdir(path, 0700) != nil {
		return ErrTarget
	}
	return Protect(path, true)
}

// WriteProtectedAtomic replaces only a protected single-link regular file.
func WriteProtectedAtomic(path string, raw []byte) error {
	if !ProtectedDirectory(filepath.Dir(path)) {
		return ErrInvalid
	}
	if _, err := os.Lstat(path); err == nil {
		if _, err = readPrivate(path, 1<<20); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return ErrInvalid
	}
	return atomicState(path, raw)
}

// LockProtected reserves an exclusive private local operation lock.
func LockProtected(path string) (func(), error) {
	if !ProtectedDirectory(filepath.Dir(path)) {
		return nil, ErrInvalid
	}
	lock, err := sourceLock(path)
	if err != nil {
		return nil, err
	}
	return func() { _ = lock.Unlock() }, nil
}
