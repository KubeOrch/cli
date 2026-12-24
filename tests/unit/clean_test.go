package unit

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/kubeorch/cli/cmd"
	"github.com/kubeorch/cli/tests/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

const windowsOS = "windows"

type CleanCommandTestSuite struct {
	suite.Suite
	origDir  string
	origPATH string
	tempDir  string
	binDir   string
	logFile  string
}

func (s *CleanCommandTestSuite) SetupTest() {
	origDir, _ := os.Getwd()
	s.origDir = origDir
	s.origPATH = os.Getenv("PATH")

	s.tempDir = s.T().TempDir()
	require.NoError(s.T(), os.Chdir(s.tempDir))

	s.logFile = filepath.Join(s.tempDir, "docker.log")
	s.binDir = filepath.Join(s.tempDir, "bin")
	require.NoError(s.T(), os.MkdirAll(s.binDir, 0755))

	cmd.ResetCommands()
	restore := cmd.SetStdinIsTerminalForTest(nil)

	s.T().Cleanup(func() {
		restore()
		cmd.ResetCommands()
		_ = os.Chdir(s.origDir)
		_ = os.Setenv("PATH", s.origPATH)
	})
}

// setupProductionProject writes a production project marker and compose file
// in the temporary project directory.
func (s *CleanCommandTestSuite) setupProductionProject() {
	s.writeMarker(`{"mode":"production","version":1}`)
	composePath := filepath.Join(s.tempDir, "docker", "docker-compose.prod.yml")
	require.NoError(s.T(), os.MkdirAll(filepath.Dir(composePath), 0755))
	require.NoError(s.T(), os.WriteFile(composePath, []byte("services:\n  core:\n"), 0644))
}

func (s *CleanCommandTestSuite) writeMarker(content string) {
	markerPath := filepath.Join(s.tempDir, ".kubeorch", "project.json")
	require.NoError(s.T(), os.MkdirAll(filepath.Dir(markerPath), 0750))
	require.NoError(s.T(), os.WriteFile(markerPath, []byte(content), 0600))
}

// setupMockDocker puts a fake docker binary first on PATH. It appends every
// invocation to docker.log and exits with the given status.
func (s *CleanCommandTestSuite) setupMockDocker(exitCode int) {
	if runtime.GOOS == windowsOS {
		script := `echo %*>> "` + s.logFile + `"` + "\r\nexit /b " + strconv.Itoa(exitCode)
		helpers.CreateMockCommand(s.T(), s.binDir, "docker", script)
	} else {
		script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + s.logFile + "'\nexit " + strconv.Itoa(exitCode) + "\n"
		require.NoError(
			s.T(),
			os.WriteFile(filepath.Join(s.binDir, "docker"), []byte(script), 0755),
		)
	}
	helpers.MockPATH(s.binDir)
}

func (s *CleanCommandTestSuite) dockerCalls() []string {
	data, err := os.ReadFile(s.logFile)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(s.T(), err)
	var calls []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			calls = append(calls, strings.TrimSpace(line))
		}
	}
	return calls
}

func (s *CleanCommandTestSuite) downCalls() []string {
	var calls []string
	for _, call := range s.dockerCalls() {
		if strings.Contains(call, " down ") {
			calls = append(calls, call)
		}
	}
	return calls
}

func (s *CleanCommandTestSuite) useInteractiveStdin(input string) {
	cmd.SetStdinIsTerminalForTest(func() bool { return true })
	cmd.GetRootCommand().SetIn(strings.NewReader(input))
}

func (s *CleanCommandTestSuite) TestCleanForceRemovesOnlyProjectResources() {
	s.setupProductionProject()
	s.setupMockDocker(0)

	localCheckout := filepath.Join(s.tempDir, "ui", "src", "main.ts")
	require.NoError(s.T(), os.MkdirAll(filepath.Dir(localCheckout), 0755))
	require.NoError(s.T(), os.WriteFile(localCheckout, []byte("export {};\n"), 0644))

	output, err := cmd.ExecuteCommandC(cmd.GetRootCommand(), "clean", "--force")

	require.NoError(s.T(), err)
	assert.Contains(s.T(), output, "cleaning KubeOrch project resources")
	assert.Contains(s.T(), output, "local source checkouts, Docker images and build caches are not touched")
	assert.Contains(s.T(), output, "✅ removed KubeOrch containers, networks and volumes for this project")

	// Local checkouts and the project marker are never deleted.
	assert.FileExists(s.T(), localCheckout)
	assert.FileExists(s.T(), filepath.Join(s.tempDir, ".kubeorch", "project.json"))

	down := s.downCalls()
	require.Len(s.T(), down, 1)
	assert.Contains(s.T(), down[0], "-f ")
	assert.Contains(s.T(), down[0], filepath.Join("docker", "docker-compose.prod.yml"))
	assert.True(s.T(), strings.HasSuffix(down[0], "down -v --remove-orphans"), down[0])
	assert.NotContains(s.T(), down[0], "rmi")
	assert.NotContains(s.T(), down[0], "prune")
}

func (s *CleanCommandTestSuite) TestCleanInteractiveConfirm() {
	s.setupProductionProject()
	s.setupMockDocker(0)
	s.useInteractiveStdin("y\n")

	output, err := cmd.ExecuteCommandC(cmd.GetRootCommand(), "clean")

	require.NoError(s.T(), err)
	assert.Contains(s.T(), output, "Remove these KubeOrch resources? [y/N]:")
	assert.Contains(s.T(), output, "✅ removed KubeOrch containers, networks and volumes for this project")
	require.Len(s.T(), s.downCalls(), 1)
}

func (s *CleanCommandTestSuite) TestCleanInteractiveConfirmAcceptsYes() {
	s.setupProductionProject()
	s.setupMockDocker(0)
	s.useInteractiveStdin("  YES \n")

	_, err := cmd.ExecuteCommandC(cmd.GetRootCommand(), "clean")

	require.NoError(s.T(), err)
	require.Len(s.T(), s.downCalls(), 1)
}

func (s *CleanCommandTestSuite) TestCleanInteractiveDecline() {
	s.setupProductionProject()
	s.setupMockDocker(0)
	s.useInteractiveStdin("n\n")

	output, err := cmd.ExecuteCommandC(cmd.GetRootCommand(), "clean")

	require.NoError(s.T(), err)
	assert.Contains(s.T(), output, "aborted: nothing was removed")
	assert.Empty(s.T(), s.downCalls())
	assert.FileExists(s.T(), filepath.Join(s.tempDir, ".kubeorch", "project.json"))
}

func (s *CleanCommandTestSuite) TestCleanDeclineOnEmptyInput() {
	s.setupProductionProject()
	s.setupMockDocker(0)
	s.useInteractiveStdin("")

	output, err := cmd.ExecuteCommandC(cmd.GetRootCommand(), "clean")

	require.NoError(s.T(), err)
	assert.Contains(s.T(), output, "aborted: nothing was removed")
	assert.Empty(s.T(), s.downCalls())
}

func (s *CleanCommandTestSuite) TestCleanNonInteractiveWithoutForce() {
	s.setupProductionProject()
	s.setupMockDocker(0)

	output, err := cmd.ExecuteCommandC(cmd.GetRootCommand(), "clean")

	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "--force")
	assert.NotContains(s.T(), output, "Remove these KubeOrch resources?")
	assert.Empty(s.T(), s.downCalls())
	assert.FileExists(s.T(), filepath.Join(s.tempDir, ".kubeorch", "project.json"))
}

func (s *CleanCommandTestSuite) TestCleanRejectsDevNullStdinWithoutForce() {
	s.setupProductionProject()
	s.setupMockDocker(0)

	// Use the real terminal check. /dev/null is a character device but not an
	// interactive terminal, so clean must refuse without --force.
	cmd.ResetStdinIsTerminalForTest()
	devNull, err := os.Open(os.DevNull)
	require.NoError(s.T(), err)
	origStdin := os.Stdin
	os.Stdin = devNull
	s.T().Cleanup(func() {
		os.Stdin = origStdin
		_ = devNull.Close()
	})

	output, err := cmd.ExecuteCommandC(cmd.GetRootCommand(), "clean")

	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "--force")
	assert.NotContains(s.T(), output, "aborted: nothing was removed")
	assert.Empty(s.T(), s.downCalls())
}

func (s *CleanCommandTestSuite) TestCleanWithoutInit() {
	s.setupMockDocker(0)

	_, err := cmd.ExecuteCommandC(cmd.GetRootCommand(), "clean", "--force")

	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "failed to resolve KubeOrch project")
	assert.Empty(s.T(), s.dockerCalls())
}

func (s *CleanCommandTestSuite) TestCleanDockerUnavailable() {
	s.setupProductionProject()
	s.setupMockDocker(1)

	_, err := cmd.ExecuteCommandC(cmd.GetRootCommand(), "clean", "--force")

	require.Error(s.T(), err)
	assert.Contains(s.T(), err.Error(), "docker is not available")
	assert.Empty(s.T(), s.downCalls())
}

func (s *CleanCommandTestSuite) TestCleanComposeFileMissing() {
	s.writeMarker(`{"mode":"production","version":1}`)
	s.setupMockDocker(0)

	output, err := cmd.ExecuteCommandC(cmd.GetRootCommand(), "clean", "--force")

	require.NoError(s.T(), err)
	assert.Contains(s.T(), output, "nothing to clean")
	assert.Empty(s.T(), s.dockerCalls())
}

func (s *CleanCommandTestSuite) TestCleanUsesComposeFileForProjectMode() {
	s.writeMarker(`{"mode":"development","version":1,"ui_path":"ui","core_path":"core"}`)
	require.NoError(s.T(), os.MkdirAll(filepath.Join(s.tempDir, "ui"), 0755))
	require.NoError(s.T(), os.MkdirAll(filepath.Join(s.tempDir, "core"), 0755))
	composePath := filepath.Join(s.tempDir, "docker", "docker-compose.dev.yml")
	require.NoError(s.T(), os.MkdirAll(filepath.Dir(composePath), 0755))
	require.NoError(s.T(), os.WriteFile(composePath, []byte("services:\n  core:\n"), 0644))
	s.setupMockDocker(0)

	_, err := cmd.ExecuteCommandC(cmd.GetRootCommand(), "clean", "--force")

	require.NoError(s.T(), err)
	down := s.downCalls()
	require.Len(s.T(), down, 1)
	assert.Contains(s.T(), down[0], filepath.Join("docker", "docker-compose.dev.yml"))
	assert.DirExists(s.T(), filepath.Join(s.tempDir, "ui"))
	assert.DirExists(s.T(), filepath.Join(s.tempDir, "core"))
}

func TestCleanCommandTestSuite(t *testing.T) {
	suite.Run(t, new(CleanCommandTestSuite))
}
