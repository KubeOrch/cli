package cmd

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

var cleanForce bool

var cleanCmd = &cobra.Command{
	Use:   "clean",
	Short: "Remove all KubeOrch resources for the current project",
	Long: `Remove the containers, networks, and volumes created by the current
KubeOrch Compose project. Local source checkouts, Docker images, and build
caches are not touched.

In an interactive terminal the command asks for confirmation first. Use
--force to skip the prompt. Without --force the command refuses to run when
standard input is not a terminal.`,
	Args: cobra.NoArgs,
	RunE: runClean,
}

func init() {
	cleanCmd.Flags().BoolVar(&cleanForce, "force", false, "skip the confirmation prompt")
	rootCmd.AddCommand(cleanCmd)
}

// defaultStdinIsTerminal reports whether standard input is attached to an
// interactive terminal. Unlike a character-device check, it rejects devices
// such as /dev/null that are not terminals.
func defaultStdinIsTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd()))
}

// stdinIsTerminal is a variable so tests can simulate both terminal and
// non-terminal runs.
var stdinIsTerminal = defaultStdinIsTerminal

func runClean(cmd *cobra.Command, _ []string) error {
	projectConfig, err := getCurrentProjectConfig()
	if err != nil {
		return fmt.Errorf("failed to resolve KubeOrch project: %w", err)
	}

	uiLocal := projectConfig.UIPath != ""
	coreLocal := projectConfig.CorePath != ""
	composeFile := filepath.Join(projectConfig.Path, getComposeFile(uiLocal, coreLocal))

	if _, statErr := os.Stat(composeFile); os.IsNotExist(statErr) {
		fmt.Println("⚠️  nothing to clean: no KubeOrch Compose project found for this directory")
		return nil
	}

	if dockerErr := checkDockerAvailable(); dockerErr != nil {
		return dockerErr
	}

	printCleanSummary(projectConfig.Path, composeFile)

	confirmed, err := confirmClean(cmd)
	if err != nil {
		return err
	}
	if !confirmed {
		fmt.Println("aborted: nothing was removed")
		return nil
	}

	if err := removeProjectResources(cmd, projectConfig.Path, composeFile); err != nil {
		return err
	}

	fmt.Println("✅ removed KubeOrch containers, networks and volumes for this project")
	fmt.Println("   local source checkouts, Docker images and build caches were not touched")
	return nil
}

// checkDockerAvailable verifies that Docker and Docker Compose can be used
// without installing or starting anything.
func checkDockerAvailable() error {
	if err := checkCommand("docker", "--version"); err != nil {
		return errors.New("docker is not available: install Docker and make sure it is on your PATH")
	}
	if err := checkCommand("docker", "info"); err != nil {
		return errors.New("docker daemon is not running: start Docker and try again")
	}
	if err := checkCommand("docker", "compose", "version"); err != nil {
		if composeErr := checkCommand("docker-compose", "--version"); composeErr != nil {
			return errors.New("docker compose is not available: install the Docker Compose plugin and try again")
		}
	}
	return nil
}

func printCleanSummary(projectPath, composeFile string) {
	fmt.Println("🧹 cleaning KubeOrch project resources...")
	fmt.Printf("   project directory: %s\n", projectPath)
	fmt.Printf("   compose file:      %s\n", composeFile)
	fmt.Println("   this removes the project's containers, networks and volumes, including database data")
	fmt.Println("   local source checkouts, Docker images and build caches are not touched")
}

// confirmClean returns true when the removal may proceed. It never prompts in
// a non-interactive terminal: --force is required there.
func confirmClean(cmd *cobra.Command) (bool, error) {
	if cleanForce {
		return true, nil
	}
	if !stdinIsTerminal() {
		return false, errors.New(
			"refusing to run without confirmation in a non-interactive terminal; pass --force to remove KubeOrch resources",
		)
	}

	fmt.Print("Remove these KubeOrch resources? [y/N]: ")
	answer, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("failed to read confirmation: %w", err)
	}

	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

func removeProjectResources(cmd *cobra.Command, projectPath, composeFile string) error {
	dockerCompose := getDockerComposeCommand()
	cmdArgs := []string{"-f", composeFile, "down", "-v", "--remove-orphans"}
	allArgs := make([]string, 0, len(dockerCompose)+len(cmdArgs))
	allArgs = append(allArgs, dockerCompose...)
	allArgs = append(allArgs, cmdArgs...)

	// #nosec G204 -- dockerCompose comes from a fixed set of command names and cmdArgs are controlled
	composeCmd := exec.CommandContext(cmd.Context(), allArgs[0], allArgs[1:]...)
	composeCmd.Stdout = os.Stdout
	composeCmd.Stderr = os.Stderr
	composeCmd.Dir = projectPath

	if err := composeCmd.Run(); err != nil {
		return fmt.Errorf("failed to clean KubeOrch resources: %w", err)
	}
	return nil
}
