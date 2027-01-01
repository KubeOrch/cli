package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
)

type runtimeError struct {
	err error
}

func (e *runtimeError) Error() string {
	return e.err.Error()
}

func (e *runtimeError) Unwrap() error {
	return e.err
}

type usageError struct {
	err error
}

func (e *usageError) Error() string {
	return e.err.Error()
}

func (e *usageError) Unwrap() error {
	return e.err
}

func usageErrorf(format string, args ...any) error {
	return &usageError{err: fmt.Errorf(format, args...)}
}

var wrappedRunEs = map[*cobra.Command]bool{}

type silentExitCoder interface {
	ExitCode() int
	silentExit()
}

func silentExitCode(err error) (int, bool) {
	var exitCoder silentExitCoder
	if errors.As(err, &exitCoder) {
		return exitCoder.ExitCode(), true
	}
	return 0, false
}

var (
	version   = "dev"
	commit    = "none"
	buildDate = "unknown"
)

var rootCmd = &cobra.Command{
	Use:   "orchcli",
	Short: "OrchCLI - KubeOrch Developer CLI",
	Long: `OrchCLI is a developer tool for the KubeOrch platform.

It helps developers:
- Clone and setup UI/Core repositories for development  
- Run UI with hot reload and Core directly on the host
- Handle fork-based contributions for external developers
- Quick production environment setup with pinned images`,
	Version: fmt.Sprintf("%s (commit: %s, built: %s)", version, commit, buildDate),
}

func wrapRunEs(command *cobra.Command) {
	for _, child := range command.Commands() {
		wrapRunEs(child)
	}
	if wrappedRunEs[command] || command.RunE == nil {
		return
	}
	runE := command.RunE
	command.RunE = func(cmd *cobra.Command, args []string) error {
		err := runE(cmd, args)
		if err == nil {
			return nil
		}
		var invalidInput *usageError
		if errors.As(err, &invalidInput) {
			return err
		}
		if _, ok := silentExitCode(err); ok {
			return err
		}
		return &runtimeError{err: err}
	}
	wrappedRunEs[command] = true
}

func execute(args []string, stdout, stderr io.Writer) int {
	rootCmd.SetArgs(args)
	rootCmd.SetOut(stdout)
	rootCmd.SetErr(stderr)
	wrapRunEs(rootCmd)

	executed, err := rootCmd.ExecuteC()
	if err == nil {
		return 0
	}
	if code, ok := silentExitCode(err); ok {
		return code
	}

	fmt.Fprintln(stderr, err)

	var runErr *runtimeError
	if errors.As(err, &runErr) {
		return 1
	}
	if executed == nil || executed == rootCmd {
		fmt.Fprintf(stderr, "Run '%s --help' for usage.\n", rootCmd.CommandPath())
		return 1
	}
	if !executed.SilenceUsage {
		fmt.Fprint(stderr, executed.UsageString())
	}
	return 1
}

func Execute() {
	os.Exit(execute(os.Args[1:], os.Stdout, os.Stderr))
}

func init() {
	rootCmd.SilenceErrors = true
	rootCmd.SilenceUsage = true
	rootCmd.SetVersionTemplate(`OrchCLI {{.Version}}
{{printf "License: Apache-2.0"}}
{{printf "Repository: https://github.com/KubeOrch/cli"}}
`)
}
