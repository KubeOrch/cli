package cmd

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestContainerCoreCredentialsPersistAndArePrivate(t *testing.T) {
	project := t.TempDir()
	if refreshErr := ensureContainerCoreEnvironment(project); refreshErr != nil {
		t.Fatal(refreshErr)
	}
	file := filepath.Join(project, projectMarkerDir, containerCoreEnvironmentFilename)
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !validContainerCoreEnvironment(string(before)) || !strings.Contains(string(before), "KUBEORCH_INVITE_CODE=") {
		t.Fatal("expected generated credentials, without printing their contents")
	}
	if ensureErr := ensureContainerCoreEnvironment(project); ensureErr != nil {
		t.Fatal(ensureErr)
	}
	after, err := os.ReadFile(file)
	if err != nil || string(before) != string(after) {
		t.Fatal("refresh replaced project credentials")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != configFilePerm {
			t.Fatal("project credentials must be owner-readable only")
		}
	}
}

func TestContainerCoreCredentialsDoNotOverwriteBrokenFile(t *testing.T) {
	project := t.TempDir()
	directory := filepath.Join(project, projectMarkerDir)
	if err := os.Mkdir(directory, dirPerm); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(directory, containerCoreEnvironmentFilename)
	original := []byte("KUBEORCH_JWT_SECRET=short\n")
	if err := os.WriteFile(file, original, configFilePerm); err != nil {
		t.Fatal(err)
	}
	if err := ensureContainerCoreEnvironment(project); err == nil {
		t.Fatal("broken credentials must block refresh instead of rotating keys")
	}
	actual, err := os.ReadFile(file)
	if err != nil || string(actual) != string(original) {
		t.Fatal("broken credentials were replaced")
	}
}

func TestContainerCoreCredentialsRejectDuplicateKeys(t *testing.T) {
	value := strings.Repeat("a1", secretKeyBytes)
	valid := "KUBEORCH_JWT_SECRET=" + value + "\nKUBEORCH_ENCRYPTION_KEY=" + value +
		"\nKUBEORCH_INVITE_CODE=" + value + "\nKUBEORCH_REGENERATE_INVITE_AFTER_SIGNUP=false\n"
	if !validContainerCoreEnvironment(valid) || validContainerCoreEnvironment(valid+"KUBEORCH_JWT_SECRET="+value+"\n") {
		t.Fatal("duplicate key validation failed")
	}
}
