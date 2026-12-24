package cmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"unsafe"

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
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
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
		dacl, _, daclErr := descriptor.DACL()
		if daclErr != nil {
			t.Fatal(daclErr)
		}
		// Compare SIDs, not SDDL text: SDDL abbreviates well-known accounts,
		// such as LA for the built-in Administrator.
		allowed := map[string]bool{}
		for i := uint32(0); i < uint32(dacl.AceCount); i++ {
			var ace *windows.ACCESS_ALLOWED_ACE
			if aceErr := windows.GetAce(dacl, i, &ace); aceErr != nil {
				t.Fatal(aceErr)
			}
			if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
				t.Fatalf("unexpected ACL entry type in %s", descriptor)
			}
			allowed[(*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()] = true
		}
		if dacl.AceCount != 2 || !allowed[user.User.Sid.String()] || !allowed[system.String()] {
			t.Fatalf("expected only current-user and SYSTEM ACL entries, got %s", descriptor)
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
