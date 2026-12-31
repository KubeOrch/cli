package cmd

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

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

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		if code, ok := silentExitCode(err); ok {
			os.Exit(code)
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func init() {
	rootCmd.SetVersionTemplate(`OrchCLI {{.Version}}
{{printf "License: Apache-2.0"}}
{{printf "Repository: https://github.com/KubeOrch/cli"}}
`)

	rootCmd.CompletionOptions.DisableDefaultCmd = true
}
