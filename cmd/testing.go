package cmd

import (
	"bytes"
	"io"
	"os"

	"github.com/spf13/cobra"
)

const (
	testDefaultUIRepo   = "KubeOrch/ui"
	testDefaultCoreRepo = "KubeOrch/core"
)

// ExecuteCommandC executes a command and returns the output
func ExecuteCommandC(root *cobra.Command, args ...string) (output string, err error) {
	buf := new(bytes.Buffer)
	root.SetOut(buf)
	root.SetErr(buf)
	root.SetArgs(args)

	// Capture stdout
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	err = root.Execute()

	w.Close()
	os.Stdout = oldStdout

	out, _ := io.ReadAll(r)
	output = buf.String() + string(out)

	return output, err
}

// GetRootCommand returns the root command for testing
func GetRootCommand() *cobra.Command {
	return rootCmd
}

// ResetCommands resets command flags for testing
func ResetCommands() {
	rootCmd.ResetFlags()
	rootCmd.SetIn(nil)
	initCmd.ResetFlags()
	startCmd.ResetFlags()
	stopCmd.ResetFlags()
	cleanCmd.ResetFlags()
	logsCmd.ResetFlags()
	statusCmd.ResetFlags()
	addStatusFlags()
	restartCmd.ResetFlags()
	debugCmd.ResetFlags()
	execCmd.ResetFlags()

	// Re-initialize flags
	initCmd.Flags().StringVar(&forkUI, "fork-ui", "", "Clone UI repository")
	initCmd.Flags().StringVar(&forkCore, "fork-core", "", "Clone Core repository")
	initCmd.Flags().StringVar(&existingUIPath, "ui-path", "", "Use an existing UI checkout")
	initCmd.Flags().StringVar(&existingCorePath, "core-path", "", "Use an existing Core checkout")
	initCmd.Flags().BoolVar(&skipDeps, "skip-deps", false, "Skip dependency installation")
	initCmd.Flags().BoolVar(&autoInstall, "auto-install", true, "Automatically install missing dependencies")

	initCmd.Flags().Lookup("fork-ui").NoOptDefVal = testDefaultUIRepo
	initCmd.Flags().Lookup("fork-core").NoOptDefVal = testDefaultCoreRepo

	startCmd.Flags().BoolVarP(&detach, "detach", "d", false, "run services in background")
	stopCmd.Flags().BoolVarP(&removeVolumes, "volumes", "v", false, "remove volumes when stopping")
	cleanCmd.Flags().BoolVar(&cleanForce, "force", false, "skip the confirmation prompt")

	logsCmd.Flags().BoolVarP(&follow, "follow", "f", false, "follow log output")
	logsCmd.Flags().StringVar(&tailLines, "tail", "100", "number of lines to show from the end of logs")
	logsCmd.Flags().BoolVarP(&timestamps, "timestamps", "t", false, "show timestamps")
	logsCmd.Flags().StringVar(&service, "service", "", "specific service to show logs for")
}

// SetStdinIsTerminalForTest overrides the terminal check used by commands that
// prompt on standard input. Passing nil restores non-interactive behavior. It
// returns a function that restores the previous check.
func SetStdinIsTerminalForTest(isTerminal func() bool) func() {
	previous := stdinIsTerminal
	if isTerminal == nil {
		isTerminal = func() bool { return false }
	}
	stdinIsTerminal = isTerminal
	return func() {
		stdinIsTerminal = previous
	}
}

// ResetStdinIsTerminalForTest restores the default terminal check instead of
// an override installed by SetStdinIsTerminalForTest.
func ResetStdinIsTerminalForTest() {
	stdinIsTerminal = defaultStdinIsTerminal
}
