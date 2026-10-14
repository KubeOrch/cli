package cmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsCoreEnvironmentACLIsProtected(t *testing.T) {
	project := t.TempDir()
	if err := ensureContainerCoreEnvironment(project); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{projectMarkerDir, filepath.Join(projectMarkerDir, containerCoreEnvironmentFilename)} {
		descriptor, readErr := windows.GetNamedSecurityInfo(filepath.Join(project, name), windows.SE_FILE_OBJECT,
			windows.DACL_SECURITY_INFORMATION)
		if readErr != nil {
			t.Fatal(readErr)
		}
		control, _, controlErr := descriptor.Control()
		if controlErr != nil || control&windows.SE_DACL_PROTECTED == 0 {
			t.Fatal("runtime credentials inherited a broad DACL")
		}
		acl := descriptor.String()
		if strings.Count(acl, "(A;") != 2 || !strings.Contains(acl, user.User.Sid.String()) || !strings.Contains(acl, ";;;SY)") {
			t.Fatalf("expected only current-user and SYSTEM ACL entries, got %s", acl)
		}
	}
}

func TestWindowsCoreEnvironmentRejectsJunction(t *testing.T) {
	project := t.TempDir()
	target := t.TempDir()
	junction := filepath.Join(project, projectMarkerDir)
	command := exec.CommandContext(context.Background(), "cmd", "/c", "mklink", "/J", junction, target)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("create disposable junction: %v: %s", err, output)
	}
	t.Cleanup(func() {
		// Remove only the junction itself; never recursively delete its target.
		if err := os.Remove(junction); err != nil {
			t.Error(err)
		}
	})
	if err := ensureContainerCoreEnvironment(project); err == nil {
		t.Fatal("junction runtime directory must be refused")
	}
	if _, err := os.Stat(filepath.Join(target, containerCoreEnvironmentFilename)); !os.IsNotExist(err) {
		t.Fatal("credentials escaped into the junction target")
	}
}
