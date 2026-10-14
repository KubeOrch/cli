package cmd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var (
	detach bool
)

const (
	mongoReadinessTimeout = 30 * time.Second
	mongoAttemptTimeout   = 3 * time.Second
)

var startCmd = &cobra.Command{
	Use:   "start",
	Short: "Start KubeOrch services",
	Long: `Start KubeOrch services based on your initialization:
- If no repos cloned: runs from Docker images
- If UI cloned: runs UI locally with hot reload, Core from image
- If Core cloned: runs Core locally on the host, UI from image
- If both cloned: runs UI and Core locally; UI hot-reloads and Core requires restarts`,
	RunE: runStart,
}

func init() {
	startCmd.Flags().BoolVarP(&detach, "detach", "d", false, "run services in background")
	rootCmd.AddCommand(startCmd)
}

func runStart(cmd *cobra.Command, args []string) error {
	projectConfig, err := getCurrentProjectConfig()
	if err != nil {
		return fmt.Errorf("failed to resolve KubeOrch project: %w", err)
	}

	if err := validateDockerCompose(); err != nil {
		return err
	}

	uiLocal := projectConfig.UIPath != ""
	coreLocal := projectConfig.CorePath != ""

	fmt.Println("🚀 starting kubeorchestra services...")

	var composeFile string

	switch {
	case !uiLocal && !coreLocal:
		fmt.Println("   mode: production (using docker images)")
		composeFile = filepath.Join(projectConfig.Path, "docker", "docker-compose.prod.yml")
	case uiLocal && coreLocal:
		fmt.Println("   mode: development (both local)")
		composeFile = filepath.Join(projectConfig.Path, "docker", "docker-compose.dev.yml")
	case uiLocal:
		fmt.Println("   mode: ui development (ui local, core from image)")
		composeFile = filepath.Join(projectConfig.Path, "docker", "docker-compose.hybrid-ui.yml")
	default:
		fmt.Println("   mode: core development (core local, ui from image)")
		composeFile = filepath.Join(projectConfig.Path, "docker", "docker-compose.hybrid-core.yml")
	}

	if _, err := os.Stat(composeFile); os.IsNotExist(err) {
		return fmt.Errorf("compose file %s not found. please ensure docker-compose files exist in docker/ directory", composeFile)
	}

	cmdArgs := []string{"-f", composeFile, "up"}

	if detach {
		cmdArgs = append(cmdArgs, "-d", "--wait", "--wait-timeout", "120")
	}

	dockerCompose := getDockerComposeCommand()
	allArgs := make([]string, 0, len(dockerCompose)+len(cmdArgs))
	allArgs = append(allArgs, dockerCompose...)
	allArgs = append(allArgs, cmdArgs...)
	composeCmd := exec.CommandContext(cmd.Context(), allArgs[0], allArgs[1:]...)
	composeCmd.Stdout = os.Stdout
	composeCmd.Stderr = os.Stderr
	composeCmd.Stdin = os.Stdin
	composeCmd.Dir = projectConfig.Path

	fmt.Printf("   running: %s %s\n", strings.Join(dockerCompose, " "), joinArgs(cmdArgs))

	if err := composeCmd.Run(); err != nil {
		return fmt.Errorf("failed to start services: %w", err)
	}

	if detach {
		fmt.Println("✅ docker services started in background")
		fmt.Println()

		fmt.Println("⏳ waiting for mongodb to be ready...")
		if err := waitForMongoDB(cmd.Context(), projectConfig.Path, composeFile); err != nil {
			return fmt.Errorf("services were created but database readiness failed; inspect orchcli logs: %w", err)
		} else {
			fmt.Println("✅ mongodb is ready")
		}

		fmt.Println()

		// provide instructions based on what was initialized
		switch {
		case uiLocal && coreLocal:
			fmt.Println("📝 next steps for development:")
			fmt.Printf("   1. start core: cd %s && go run .\n", projectConfig.CorePath)
			fmt.Printf("   2. start ui: cd %s && npm run dev\n", projectConfig.UIPath)
			fmt.Println()
			fmt.Printf("   core API will run on http://localhost:%s/v1/api (set KUBEORCH_PORT for host Core)\n",
				configuredEnvironmentValue("KUBEORCH_CORE_PORT", "3000"))
			fmt.Printf("   ui will run on http://localhost:%s (set the host UI port accordingly)\n",
				configuredEnvironmentValue("KUBEORCH_UI_PORT", "3001"))
			fmt.Printf("   mongodb is at localhost:%s (set host Core Mongo URI accordingly)\n",
				configuredEnvironmentValue("KUBEORCH_MONGO_PORT", "27017"))
		case uiLocal:
			fmt.Println("📝 next steps for ui development:")
			fmt.Printf("   start ui: cd %s && npm run dev\n", projectConfig.UIPath)
			fmt.Println()
			fmt.Printf("   ui will run on http://localhost:%s (set the host UI port accordingly)\n",
				configuredEnvironmentValue("KUBEORCH_UI_PORT", "3001"))
			fmt.Printf("   core api is at http://localhost:%s/v1/api (docker)\n", configuredEnvironmentValue("KUBEORCH_CORE_PORT", "3000"))
			fmt.Printf("   mongodb is at localhost:%s (docker)\n", configuredEnvironmentValue("KUBEORCH_MONGO_PORT", "27017"))
		case coreLocal:
			fmt.Println("📝 next steps for core development:")
			fmt.Printf("   start core: cd %s && go run .\n", projectConfig.CorePath)
			fmt.Println()
			fmt.Printf("   core api: http://localhost:%s/v1/api (host; set KUBEORCH_PORT accordingly)\n",
				configuredEnvironmentValue("KUBEORCH_CORE_PORT", "3000"))
			fmt.Printf("   ui: http://localhost:%s (docker)\n", configuredEnvironmentValue("KUBEORCH_UI_PORT", "3001"))
			fmt.Printf("   mongodb: localhost:%s (docker)\n", configuredEnvironmentValue("KUBEORCH_MONGO_PORT", "27017"))
		default:
			fmt.Println("📊 all services running in docker:")
			fmt.Printf("   ui: http://localhost:%s\n", configuredEnvironmentValue("KUBEORCH_UI_PORT", "3001"))
			fmt.Printf("   api: http://localhost:%s/v1/api\n", configuredEnvironmentValue("KUBEORCH_CORE_PORT", "3000"))
			fmt.Printf("   mongodb: localhost:%s\n", configuredEnvironmentValue("KUBEORCH_MONGO_PORT", "27017"))
		}

		fmt.Println()
		fmt.Println("🛑 stop docker services: orchcli stop")
		fmt.Println("📝 view logs: orchcli logs")
		fmt.Println("📊 check status: orchcli status")
	}

	return nil
}

func waitForMongoDB(ctx context.Context, projectPath, composeFile string) error {
	dockerCompose := getDockerComposeCommand()
	args := append([]string{}, dockerCompose...)
	args = append(args,
		"-f", composeFile,
		"exec", "-T", "mongodb",
		"mongosh", "--eval", "db.adminCommand('ping')",
	)

	readinessCtx, cancelReadiness := context.WithTimeout(ctx, mongoReadinessTimeout)
	defer cancelReadiness()

	for {
		attemptCtx, cancelAttempt := context.WithTimeout(readinessCtx, mongoAttemptTimeout)
		// #nosec G204 -- the executable is selected from hardcoded Docker Compose command names.
		attemptCmd := exec.CommandContext(attemptCtx, args[0], args[1:]...)
		attemptCmd.Dir = projectPath
		err := attemptCmd.Run()
		cancelAttempt()
		if err == nil {
			return nil
		}

		select {
		case <-readinessCtx.Done():
			return fmt.Errorf("mongodb did not become ready within 30 seconds: %w", readinessCtx.Err())
		case <-time.After(time.Second):
		}
	}
}
