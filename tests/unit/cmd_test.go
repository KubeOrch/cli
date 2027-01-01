package unit

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kubeorch/cli/cmd"
	"github.com/kubeorch/cli/tests/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
)

type CommandTestSuite struct {
	suite.Suite
	origDir  string
	tempDir  string
	origPATH string
}

func (s *CommandTestSuite) SetupTest() {
	origDir, _ := os.Getwd()
	s.origDir = origDir
	s.origPATH = os.Getenv("PATH")

	s.tempDir = s.T().TempDir()
	os.Chdir(s.tempDir)

	// Clear global config between tests to prevent state leaks
	// (e.g. CurrentProject fallback from a previous test).
	if configPath, err := cmd.GetConfigPath(); err == nil {
		os.Remove(configPath)
	}

	cmd.ResetCommands()
}

func (s *CommandTestSuite) TearDownTest() {
	os.Chdir(s.origDir)
	os.Setenv("PATH", s.origPATH)
}

func (s *CommandTestSuite) TestVersionCommand() {
	rootCmd := cmd.GetRootCommand()
	output, err := cmd.ExecuteCommandC(rootCmd, "--version")

	assert.NoError(s.T(), err)
	assert.Contains(s.T(), output, "OrchCLI")
	assert.Contains(s.T(), output, "License: Apache-2.0")
}

func (s *CommandTestSuite) TestHelpCommand() {
	rootCmd := cmd.GetRootCommand()
	output, err := cmd.ExecuteCommandC(rootCmd, "--help")

	assert.NoError(s.T(), err)
	assert.Contains(s.T(), output, "OrchCLI is a developer tool")
	assert.Contains(s.T(), output, "Available Commands:")
	assert.Contains(s.T(), output, "init")
	assert.Contains(s.T(), output, "start")
	assert.Contains(s.T(), output, "stop")
}

func (s *CommandTestSuite) TestInitProductionMode() {
	// Mock binaries go in a bin/ subdir so they don't conflict with the
	// docker/ directory that orchcli init creates in the project CWD.
	binDir := filepath.Join(s.tempDir, "bin")
	os.MkdirAll(binDir, 0755)
	if runtime.GOOS == "windows" {
		helpers.CreateMockCommand(s.T(), binDir,
			"docker", `echo Docker version 24.0.0`)
		helpers.CreateMockCommand(s.T(), binDir,
			"docker-compose", `echo Docker Compose version v2.20.0`)
	} else {
		os.WriteFile(
			filepath.Join(binDir, "docker-compose"),
			[]byte("#!/bin/sh\necho 'Docker Compose version v2.20.0'\n"), 0755,
		)
		os.WriteFile(
			filepath.Join(binDir, "docker"),
			[]byte("#!/bin/sh\necho 'Docker version 24.0.0'\n"), 0755,
		)
	}

	helpers.MockPATH(binDir)

	rootCmd := cmd.GetRootCommand()
	output, err := cmd.ExecuteCommandC(rootCmd, "init", "--skip-deps")

	assert.NoError(s.T(), err)
	assert.Contains(s.T(), output, "Setting up OrchCLI for production testing")
	assert.Contains(s.T(), output, "Production environment ready")
	assert.Contains(s.T(), output, "Project initialized at:")

	assert.DirExists(s.T(), filepath.Join(s.tempDir, "docker"))
	assert.DirExists(s.T(), filepath.Join(s.tempDir, "scripts"))
	assert.FileExists(s.T(), filepath.Join(s.tempDir, ".kubeorch", "project.json"))

}

func (s *CommandTestSuite) TestInitWithInvalidFork() {
	rootCmd := cmd.GetRootCommand()
	_, err := cmd.ExecuteCommandC(
		rootCmd, "init", "--fork-ui=invalid@repo#name",
	)

	assert.Error(s.T(), err)
}

func (s *CommandTestSuite) TestStartWithMissingComposeFile() {
	rootCmd := cmd.GetRootCommand()
	_, err := cmd.ExecuteCommandC(rootCmd, "start")

	assert.Error(s.T(), err)
	errMsg := err.Error()
	assert.True(s.T(),
		strings.Contains(errMsg, "project marker not found") ||
			strings.Contains(errMsg, "compose file") ||
			strings.Contains(errMsg, "docker"),
		"unexpected error: %s", errMsg)
}

func (s *CommandTestSuite) TestDebugCommand() {
	config := &cmd.OrchConfig{
		Projects: map[string]*cmd.ProjectConfig{
			s.tempDir: {Path: s.tempDir, Mode: "production"},
		},
	}
	assert.NoError(s.T(), cmd.SaveConfig(config))

	if runtime.GOOS == "windows" {
		helpers.CreateMockCommand(s.T(), s.tempDir, "docker",
			`echo NETWORK ID     NAME                DRIVER    SCOPE`)
	} else {
		mockScript := `#!/bin/sh
case "$1" in
	network)
		echo "NETWORK ID     NAME                DRIVER    SCOPE"
		echo "abc123         kubeorchestra-net   bridge    local"
		;;
	ps)
		if [ "$2" = "--format" ]; then
			echo "NAMES                 STATUS       PORTS"
			echo "kubeorchestra-core    Up 5 min     3000/tcp"
		fi
		;;
	exec)
		echo "postgres:5432 - accepting connections"
		;;
esac
`
		os.WriteFile(
			filepath.Join(s.tempDir, "docker"),
			[]byte(mockScript), 0755,
		)
	}

	helpers.MockPATH(s.tempDir)

	rootCmd := cmd.GetRootCommand()
	output, err := cmd.ExecuteCommandC(rootCmd, "debug")

	assert.NoError(s.T(), err)
	assert.Contains(s.T(), output, "debugging service connectivity")
	assert.Contains(s.T(), output, "docker networks")
}

func (s *CommandTestSuite) TestStatusCommand() {
	config := &cmd.OrchConfig{
		CurrentProject: s.tempDir,
		Projects: map[string]*cmd.ProjectConfig{
			s.tempDir: {
				Path: s.tempDir,
				Mode: "production",
			},
		},
	}
	err := cmd.SaveConfig(config)
	assert.NoError(s.T(), err)

	os.MkdirAll(filepath.Join(s.tempDir, "docker"), 0755)
	composeContent := `version: '3.8'
services:
  postgres:
    image: postgres:14`
	os.WriteFile(
		filepath.Join(s.tempDir, "docker/docker-compose.prod.yml"),
		[]byte(composeContent), 0644,
	)

	binDir := filepath.Join(s.tempDir, "bin")
	os.MkdirAll(binDir, 0755)
	if runtime.GOOS == "windows" {
		helpers.CreateMockCommand(s.T(), binDir, "docker",
			`echo NAME                  STATUS    PORTS`)
	} else {
		mockScript := `#!/bin/sh
if [ "$1" = "compose" ] && [ "$2" = "version" ]; then
	echo "Docker Compose version v2.20.0"
elif [ "$1" = "compose" ] && [ "$4" = "ps" ] && [ "$5" = "--all" ]; then
	echo '[{"Service":"mongodb","State":"running"}]'
elif [ "$1" = "compose" ] && [ "$4" = "ps" ]; then
	echo "NAME                  STATUS    PORTS"
	echo "kubeorchestra-postgres  running   5432/tcp"
elif [ "$1" = "compose" ] && [ "$4" = "exec" ]; then
	echo "{ ok: 1 }"
fi
`
		os.WriteFile(
			filepath.Join(binDir, "docker"),
			[]byte(mockScript), 0755,
		)
	}

	helpers.MockPATH(binDir)

	rootCmd := cmd.GetRootCommand()
	output, err := cmd.ExecuteCommandC(rootCmd, "status")

	assert.Error(s.T(), err)
	exitErr, ok := err.(interface{ ExitCode() int })
	assert.True(s.T(), ok)
	if ok {
		assert.Equal(s.T(), 2, exitErr.ExitCode())
	}
	assert.Contains(s.T(), output, "checking kubeorchestra services")
	if runtime.GOOS != "windows" {
		assert.Contains(s.T(), output, "mongodb is healthy and accepting connections")
		assert.Contains(s.T(), output, "core is not running")
	}
}

func (s *CommandTestSuite) TestStatusCommandJSON() {
	config := &cmd.OrchConfig{
		CurrentProject: s.tempDir,
		Projects: map[string]*cmd.ProjectConfig{
			s.tempDir: {
				Path: s.tempDir,
				Mode: "production",
			},
		},
	}
	err := cmd.SaveConfig(config)
	assert.NoError(s.T(), err)

	os.MkdirAll(filepath.Join(s.tempDir, ".kubeorch"), 0755)
	os.WriteFile(
		filepath.Join(s.tempDir, ".kubeorch/project.json"),
		[]byte(`{"version":1,"mode":"production"}`),
		0644,
	)
	os.MkdirAll(filepath.Join(s.tempDir, "docker"), 0755)
	os.WriteFile(
		filepath.Join(s.tempDir, "docker/docker-compose.prod.yml"),
		[]byte("services:\n  core:\n    image: ghcr.io/kubeorch/core:latest\n"),
		0644,
	)

	binDir := filepath.Join(s.tempDir, "bin")
	os.MkdirAll(binDir, 0755)
	if runtime.GOOS == "windows" {
		helpers.CreateMockCommand(s.T(), binDir, "docker",
			`echo [{"Service":"mongodb","State":"running"}]`)
	} else {
		mockScript := `#!/bin/sh
if [ "$1" = "compose" ] && [ "$4" = "ps" ] && [ "$5" = "--all" ]; then
	echo '[{"Service":"mongodb","State":"running"}]'
elif [ "$1" = "compose" ] && [ "$4" = "exec" ]; then
	echo "{ ok: 1 }"
fi
`
		os.WriteFile(filepath.Join(binDir, "docker"), []byte(mockScript), 0755)
	}

	helpers.MockPATH(binDir)

	rootCmd := cmd.GetRootCommand()
	output, err := cmd.ExecuteCommandC(rootCmd, "status", "--output", "json")

	assert.Error(s.T(), err)
	exitErr, ok := err.(interface{ ExitCode() int })
	assert.True(s.T(), ok)
	if ok {
		assert.Equal(s.T(), 2, exitErr.ExitCode())
	}

	var report map[string]any
	decoder := json.NewDecoder(strings.NewReader(output))
	assert.NoError(s.T(), decoder.Decode(&report))
	assert.Equal(s.T(), "not_running", report["overall"])
	services, ok := report["services"].([]any)
	assert.True(s.T(), ok)
	assert.Len(s.T(), services, 3)
	var trailing any
	assert.Equal(s.T(), io.EOF, decoder.Decode(&trailing))
}

func (s *CommandTestSuite) TestExecWithInvalidService() {
	rootCmd := cmd.GetRootCommand()
	_, err := cmd.ExecuteCommandC(rootCmd, "exec", "invalid-service")

	assert.Error(s.T(), err)
}

// setupProductionProject creates a production project config and
// compose file in the temp directory, with docker mocked.
func (s *CommandTestSuite) setupProductionProject() {
	config := &cmd.OrchConfig{
		CurrentProject: s.tempDir,
		Projects: map[string]*cmd.ProjectConfig{
			s.tempDir: {
				Path: s.tempDir,
				Mode: "production",
			},
		},
	}
	err := cmd.SaveConfig(config)
	assert.NoError(s.T(), err)

	os.MkdirAll(filepath.Join(s.tempDir, "docker"), 0755)
	composeContent := "services:\n  core:\n" +
		"    image: ghcr.io/kubeorch/core:latest\n"
	os.WriteFile(
		filepath.Join(s.tempDir, "docker/docker-compose.prod.yml"),
		[]byte(composeContent), 0644,
	)

	// Mock binaries in bin/ subdir to avoid conflicting with docker/ project dir.
	binDir := filepath.Join(s.tempDir, "bin")
	os.MkdirAll(binDir, 0755)

	if runtime.GOOS == "windows" {
		helpers.CreateMockCommand(s.T(), binDir, "docker",
			"echo mock-docker-output")
		helpers.CreateMockCommand(s.T(), binDir, "docker-compose",
			"echo mock-compose-output")
	} else {
		os.WriteFile(filepath.Join(binDir, "docker"),
			[]byte("#!/bin/sh\necho mock-docker-output\n"), 0755)
		os.WriteFile(filepath.Join(binDir, "docker-compose"),
			[]byte("#!/bin/sh\necho mock-compose-output\n"), 0755)
	}
	helpers.MockPATH(binDir)
}

func (s *CommandTestSuite) TestStopCommand() {
	s.setupProductionProject()

	rootCmd := cmd.GetRootCommand()
	output, err := cmd.ExecuteCommandC(rootCmd, "stop")

	assert.NoError(s.T(), err)
	assert.Contains(s.T(), output, "stopping")
}

func (s *CommandTestSuite) TestStopWithVolumes() {
	s.setupProductionProject()

	rootCmd := cmd.GetRootCommand()
	output, err := cmd.ExecuteCommandC(rootCmd, "stop", "-v")

	assert.NoError(s.T(), err)
	assert.Contains(s.T(), output, "stopping")
}

func (s *CommandTestSuite) TestRestartCommand() {
	s.setupProductionProject()

	rootCmd := cmd.GetRootCommand()
	output, err := cmd.ExecuteCommandC(rootCmd, "restart")

	assert.NoError(s.T(), err)
	assert.Contains(s.T(), output, "restarting")
}

func (s *CommandTestSuite) TestRestartSpecificService() {
	s.setupProductionProject()

	rootCmd := cmd.GetRootCommand()
	output, err := cmd.ExecuteCommandC(rootCmd, "restart", "core")

	assert.NoError(s.T(), err)
	assert.Contains(s.T(), output, "restarting")
}

func (s *CommandTestSuite) TestLogsCommand() {
	s.setupProductionProject()

	rootCmd := cmd.GetRootCommand()
	_, err := cmd.ExecuteCommandC(rootCmd, "logs")

	assert.NoError(s.T(), err)
}

func (s *CommandTestSuite) TestLogsWithService() {
	s.setupProductionProject()

	rootCmd := cmd.GetRootCommand()
	_, err := cmd.ExecuteCommandC(
		rootCmd, "logs", "--service", "core",
	)

	assert.NoError(s.T(), err)
}

func (s *CommandTestSuite) TestExecWithValidService() {
	s.setupProductionProject()

	rootCmd := cmd.GetRootCommand()
	// mongodb is a valid service name per the allowlist in exec.go
	_, err := cmd.ExecuteCommandC(rootCmd, "exec", "mongodb", "ls")

	// May error because container isn't running, but should not
	// error with "invalid service"
	if err != nil {
		assert.NotContains(s.T(), err.Error(), "invalid service")
	}
}

func (s *CommandTestSuite) TestStartWithDetach() {
	s.setupProductionProject()

	rootCmd := cmd.GetRootCommand()
	output, err := cmd.ExecuteCommandC(rootCmd, "start", "-d")

	assert.NoError(s.T(), err)
	assert.Contains(s.T(), output, "starting")
}

func (s *CommandTestSuite) TestStopWithoutInit() {
	// No project initialized — should error
	rootCmd := cmd.GetRootCommand()
	_, err := cmd.ExecuteCommandC(rootCmd, "stop")

	assert.Error(s.T(), err)
}

func (s *CommandTestSuite) TestLogsWithoutInit() {
	rootCmd := cmd.GetRootCommand()
	_, err := cmd.ExecuteCommandC(rootCmd, "logs")

	assert.Error(s.T(), err)
}

func (s *CommandTestSuite) TestRestartWithoutInit() {
	rootCmd := cmd.GetRootCommand()
	_, err := cmd.ExecuteCommandC(rootCmd, "restart")

	assert.Error(s.T(), err)
}

func TestCommandTestSuite(t *testing.T) {
	suite.Run(t, new(CommandTestSuite))
}
