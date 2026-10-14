//go:build !windows

package cmd

import "os"

func protectRuntimePath(path string, directory bool) error {
	mode := configFilePerm
	if directory {
		mode = 0700
	}
	return os.Chmod(path, mode)
}
