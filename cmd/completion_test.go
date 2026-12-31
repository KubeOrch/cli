package cmd

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestCompletionCommandGeneratesScriptsForAllShells(t *testing.T) {
	t.Chdir(t.TempDir())
	var output bytes.Buffer
	rootCmd.SetOut(&output)
	rootCmd.SetErr(&output)
	t.Cleanup(func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		rootCmd.SetArgs(nil)
	})

	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		t.Run(shell, func(t *testing.T) {
			output.Reset()
			rootCmd.SetArgs([]string{"completion", shell})
			if err := rootCmd.Execute(); err != nil {
				t.Fatalf("expected completion %s to succeed, got %v", shell, err)
			}
			script := output.String()
			if strings.TrimSpace(script) == "" {
				t.Fatalf("expected completion %s to print a script", shell)
			}
			if !strings.Contains(script, "orchcli") {
				t.Fatalf("expected completion %s script to reference orchcli, got %q", shell, script)
			}
		})
	}
}

func TestRootHelpListsCompletionCommand(t *testing.T) {
	output, err := ExecuteCommandC(rootCmd, "--help")
	if err != nil {
		t.Fatalf("expected help to succeed, got %v", err)
	}
	if !strings.Contains(output, "completion") {
		t.Fatalf("expected help to list completion command, got %q", output)
	}
}

func TestServiceArgumentCompletion(t *testing.T) {
	tests := []struct {
		name       string
		command    *cobra.Command
		args       []string
		toComplete string
		want       []string
	}{
		{name: "logs all services", command: logsCmd, want: []string{coreHealthServiceName, mongodbServiceName, uiServiceName}},
		{name: "logs prefix", command: logsCmd, toComplete: "m", want: []string{mongodbServiceName}},
		{name: "logs after service", command: logsCmd, args: []string{coreHealthServiceName}},
		{name: "restart all services", command: restartCmd, want: []string{coreHealthServiceName, mongodbServiceName, uiServiceName}},
		{name: "restart prefix", command: restartCmd, toComplete: "u", want: []string{uiServiceName}},
		{name: "restart after service", command: restartCmd, args: []string{uiServiceName}},
		{name: "exec all services", command: execCmd, want: []string{coreHealthServiceName, mongodbServiceName, uiServiceName}},
		{name: "exec after service", command: execCmd, args: []string{mongodbServiceName}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, directive := test.command.ValidArgsFunction(test.command, test.args, test.toComplete)
			if directive != cobra.ShellCompDirectiveNoFileComp {
				t.Fatalf("expected no file completion directive, got %v", directive)
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("expected completions %v, got %v", test.want, got)
			}
		})
	}
}

func TestLogsServiceFlagCompletion(t *testing.T) {
	complete, ok := logsCmd.GetFlagCompletionFunc("service")
	if !ok {
		t.Fatal("expected logs --service flag to register a completion function")
	}

	got, directive := complete(logsCmd, nil, "")
	if directive != cobra.ShellCompDirectiveNoFileComp {
		t.Fatalf("expected no file completion directive, got %v", directive)
	}
	if want := []string{coreHealthServiceName, mongodbServiceName, uiServiceName}; !slices.Equal(got, want) {
		t.Fatalf("expected completions %v, got %v", want, got)
	}
}
