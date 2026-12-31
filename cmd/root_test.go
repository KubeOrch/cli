package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/pflag"
)

func TestExecutePrintsRuntimeErrorOnceOnStderrWithoutUsage(t *testing.T) {
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer

	code := execute([]string{"status"}, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("expected exit code 1, got %d", code)
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected no stdout, got %q", stdout.String())
	}
	if got := strings.Count(stderr.String(), "project marker not found"); got != 1 {
		t.Fatalf("expected error once on stderr, got %d in %q", got, stderr.String())
	}
	if strings.Contains(stderr.String(), "Usage:") {
		t.Fatalf("expected no usage for a runtime error, got %q", stderr.String())
	}
	if strings.Contains(stderr.String(), "Error:") {
		t.Fatalf("expected no duplicated prefixed error, got %q", stderr.String())
	}
}

func TestExecutePrintsUsageForInvalidFlag(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := execute([]string{"status", "--bogus"}, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("expected exit code 1, got %d", code)
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected no stdout, got %q", stdout.String())
	}
	if got := strings.Count(stderr.String(), "unknown flag: --bogus"); got != 1 {
		t.Fatalf("expected error once on stderr, got %d in %q", got, stderr.String())
	}
	if !strings.Contains(stderr.String(), "Usage:") {
		t.Fatalf("expected usage for an invalid flag, got %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "orchcli status [flags]") {
		t.Fatalf("expected usage for status, got %q", stderr.String())
	}
	if strings.Index(stderr.String(), "unknown flag: --bogus") > strings.Index(stderr.String(), "Usage:") {
		t.Fatalf("expected error before usage, got %q", stderr.String())
	}
}

func TestExecutePrintsUsageForConflictingFlags(t *testing.T) {
	t.Cleanup(func() {
		initCmd.Flags().VisitAll(func(flag *pflag.Flag) { flag.Changed = false })
		forkUI, existingUIPath = "", ""
	})
	var stdout, stderr bytes.Buffer

	code := execute([]string{"init", "--fork-ui=myuser/ui", "--ui-path=./ui"}, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("expected exit code 1, got %d", code)
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected no stdout, got %q", stdout.String())
	}
	if got := strings.Count(stderr.String(), "--fork-ui and --ui-path cannot be used together"); got != 1 {
		t.Fatalf("expected error once on stderr, got %d in %q", got, stderr.String())
	}
	if !strings.Contains(stderr.String(), "Usage:") || !strings.Contains(stderr.String(), "orchcli init [flags]") {
		t.Fatalf("expected usage for conflicting flags, got %q", stderr.String())
	}
	if strings.Index(stderr.String(), "cannot be used together") > strings.Index(stderr.String(), "Usage:") {
		t.Fatalf("expected error before usage, got %q", stderr.String())
	}
}

func TestExecutePrintsUnknownCommandOnce(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := execute([]string{"bogus"}, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("expected exit code 1, got %d", code)
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected no stdout, got %q", stdout.String())
	}
	if got := strings.Count(stderr.String(), `unknown command "bogus" for "orchcli"`); got != 1 {
		t.Fatalf("expected error once on stderr, got %d in %q", got, stderr.String())
	}
	if !strings.Contains(stderr.String(), "Run 'orchcli --help' for usage.") {
		t.Fatalf("expected help hint for an unknown command, got %q", stderr.String())
	}
	if strings.Contains(stderr.String(), "Error:") {
		t.Fatalf("expected no duplicated prefixed error, got %q", stderr.String())
	}
}
