package cmd

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gofrs/flock"
)

const containerCoreEnvironmentFilename = "core.env"

// Persist container credentials in the project, so restarting Core retains the
// signing and encryption keys even when its image has no writable config.yaml.
func ensureContainerCoreEnvironment(projectPath string) error {
	if !realRuntimeAncestors(projectPath) {
		return fmt.Errorf("project path must not contain symbolic links or junctions")
	}
	directory := filepath.Join(projectPath, projectMarkerDir)
	if info, err := os.Lstat(directory); err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return fmt.Errorf("project runtime directory must be a real directory")
	}
	if err := os.MkdirAll(directory, dirPerm); err != nil {
		return fmt.Errorf("create project runtime directory: %w", err)
	}
	if !realRuntimeAncestors(directory) {
		return fmt.Errorf("project runtime directory must not be a symbolic link or junction")
	}
	if err := protectRuntimePath(directory, true); err != nil {
		return fmt.Errorf("protect project runtime directory: %w", err)
	}
	target := filepath.Join(directory, containerCoreEnvironmentFilename)
	if err := ensureRuntimeCredentials(target); err != nil {
		return err
	}
	return protectRuntimePath(target, false)
}

func ensureRuntimeCredentials(target string) error {
	for _, file := range []string{target, target + ".lock"} {
		if info, err := os.Lstat(file); err == nil && !info.Mode().IsRegular() {
			return fmt.Errorf("project Core environment and lock must be regular files")
		}
	}
	lock := flock.New(target + ".lock")
	if err := lock.Lock(); err != nil {
		return fmt.Errorf("lock project Core environment: %w", err)
	}
	defer func() { _ = lock.Unlock() }()

	if info, err := os.Lstat(target); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("project Core environment must be a regular file")
		}
		if info.Size() > 64*1024 {
			return fmt.Errorf("project Core environment exceeds the size limit")
		}
		data, readErr := os.ReadFile(target)
		if readErr != nil {
			return fmt.Errorf("read project Core environment: %w", readErr)
		}
		if !validContainerCoreEnvironment(string(data)) {
			return fmt.Errorf("project Core environment is missing valid JWT or encryption keys; restore .kubeorch/core.env from backup")
		}
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect project Core environment: %w", err)
	}

	var content strings.Builder
	for _, key := range []string{"JWT_SECRET", "ENCRYPTION_KEY", "INVITE_CODE"} {
		bytes := make([]byte, secretKeyBytes)
		if _, err := rand.Read(bytes); err != nil {
			return fmt.Errorf("generate project Core credentials: %w", err)
		}
		fmt.Fprintf(&content, "KUBEORCH_%s=%s\n", key, hex.EncodeToString(bytes))
	}
	content.WriteString("KUBEORCH_REGENERATE_INVITE_AFTER_SIGNUP=false\nKUBEORCH_GIN_MODE=release\n")
	if err := writeFileAtomically(target, []byte(content.String()), configFilePerm); err != nil {
		return fmt.Errorf("save project Core environment: %w", err)
	}
	return nil
}

func validContainerCoreEnvironment(content string) bool {
	values := make(map[string]string)
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			return false
		}
		if _, exists := values[key]; exists {
			return false
		}
		values[key] = value
	}
	for _, key := range []string{"KUBEORCH_JWT_SECRET", "KUBEORCH_ENCRYPTION_KEY", "KUBEORCH_INVITE_CODE"} {
		value := values[key]
		decoded, err := hex.DecodeString(value)
		if err != nil || len(decoded) != secretKeyBytes || strings.Count(value, value[:1]) == len(value) {
			return false
		}
	}
	return values["KUBEORCH_REGENERATE_INVITE_AFTER_SIGNUP"] == "false"
}

func realRuntimeAncestors(path string) bool {
	path, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	for {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		parent := filepath.Dir(path)
		if parent == path {
			return true
		}
		path = parent
	}
}
