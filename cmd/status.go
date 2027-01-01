package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

const (
	coreHealthServiceName     = "core"
	uiStatusServiceName       = "ui"
	mongodbStatusServiceName  = "mongodb"
	composeStateRunning       = "running"
	composeFileNotFoundDetail = "compose file not found"
	statusOutputText          = "text"
	statusOutputJSON          = "json"
	statusExitUnhealthy       = 1
	statusExitNotRunning      = 2
	windowsConnectionRefused  = syscall.Errno(10061)
	runtimeStatusTimeout      = 10 * time.Second
)

type statusState string

const (
	statusHealthy    statusState = "healthy"
	statusUnhealthy  statusState = "unhealthy"
	statusNotRunning statusState = "not_running"
)

//nolint:govet // Field order keeps the JSON object grouped for readers.
type statusService struct {
	Name       string      `json:"name"`
	State      statusState `json:"state"`
	HTTPStatus int         `json:"http_status,omitempty"`
	Detail     string      `json:"detail,omitempty"`
}

type statusReport struct {
	Overall  statusState     `json:"overall"`
	Services []statusService `json:"services"`
}

type statusExitError struct {
	state statusState
	code  int
}

func (e *statusExitError) Error() string {
	return fmt.Sprintf("status check: %s", e.state)
}

func (e *statusExitError) ExitCode() int {
	return e.code
}

func (*statusExitError) silentExit() {}

var statusOutput string

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Check status of KubeOrch services",
	Long:  `Check the status and health of running KubeOrch services`,
	Args:  cobra.NoArgs,
	RunE:  runStatus,
}

func addStatusFlags() {
	statusOutput = statusOutputText
	statusCmd.Flags().StringVar(&statusOutput, "output", statusOutputText, "output format (text or json)")
}

func init() {
	addStatusFlags()
	rootCmd.AddCommand(statusCmd)
}

func runStatus(cmd *cobra.Command, _ []string) error {
	format := strings.ToLower(strings.TrimSpace(statusOutput))
	if format != statusOutputText && format != statusOutputJSON {
		return fmt.Errorf("unsupported output format %q: use text or json", statusOutput)
	}

	projectConfig, err := getCurrentProjectConfig()
	if err != nil {
		return fmt.Errorf("failed to resolve KubeOrch project: %w", err)
	}

	if format == statusOutputText {
		if validationErr := validateDockerCompose(); validationErr != nil {
			return validationErr
		}
	}

	commandContext, cancelStatus := context.WithTimeout(cmd.Context(), runtimeStatusTimeout)
	defer cancelStatus()

	uiLocal := projectConfig.UIPath != ""
	coreLocal := projectConfig.CorePath != ""
	out := cmd.OutOrStdout()

	composeFile := getComposeFile(uiLocal, coreLocal)
	composeFile = filepath.Join(projectConfig.Path, composeFile)

	if _, statErr := os.Stat(composeFile); os.IsNotExist(statErr) {
		report := statusReport{
			Overall: statusNotRunning,
			Services: []statusService{
				{Name: coreHealthServiceName, State: statusNotRunning, Detail: composeFileNotFoundDetail},
				{Name: uiStatusServiceName, State: statusNotRunning, Detail: composeFileNotFoundDetail},
				{Name: mongodbStatusServiceName, State: statusNotRunning, Detail: composeFileNotFoundDetail},
			},
		}
		if format == statusOutputJSON {
			if renderErr := renderStatusJSON(out, report); renderErr != nil {
				return renderErr
			}
		} else {
			fmt.Fprintln(out, "⚠️  no services are running")
		}
		return statusExitErrorFor(report)
	}

	dockerCompose := getDockerComposeCommand()
	states, statesErr := composeServiceStates(commandContext, dockerCompose, composeFile, projectConfig.Path)

	var psOutput string
	if format == statusOutputText {
		fmt.Fprintln(out, "🔍 checking kubeorchestra services...")
		fmt.Fprintln(out)
		psOutput, err = composePSOutput(commandContext, dockerCompose, composeFile, projectConfig.Path)
		if err != nil {
			return fmt.Errorf("failed to check service status: %w", err)
		}
	}

	corePort := configuredEnvironmentValue("KUBEORCH_CORE_PORT", "3000")
	uiPort := configuredEnvironmentValue("KUBEORCH_UI_PORT", "3001")
	mongoPort := configuredEnvironmentValue("KUBEORCH_MONGO_PORT", "27017")

	var report statusReport
	if statesErr != nil {
		report = composeInspectionFailureReport(statesErr)
	} else {
		report = evaluateStatus(commandContext, statusCheckFuncs{
			composeStates: states,
			coreLocal:     coreLocal,
			uiLocal:       uiLocal,
			coreURL:       "http://localhost:" + corePort + "/v1",
			uiURL:         "http://localhost:" + uiPort + "/",
			httpStatus:    checkHTTPStatus,
			mongodbPing: func(ctx context.Context) (string, error) {
				return runMongoPing(ctx, dockerCompose, composeFile, projectConfig.Path)
			},
		})
	}

	if format == statusOutputJSON {
		if renderErr := renderStatusJSON(out, report); renderErr != nil {
			return renderErr
		}
	} else {
		renderStatusText(out, report, psOutput, corePort, uiPort, mongoPort)
	}
	return statusExitErrorFor(report)
}

//nolint:govet // Field order groups the endpoint settings together.
type statusCheckFuncs struct {
	composeStates map[string]string
	coreLocal     bool
	uiLocal       bool
	coreURL       string
	uiURL         string
	httpStatus    func(context.Context, string) (int, error)
	mongodbPing   func(context.Context) (string, error)
}

func composeInspectionFailureReport(err error) statusReport {
	detail := fmt.Sprintf("failed to inspect compose services: %v", err)
	services := []statusService{
		{Name: coreHealthServiceName, State: statusUnhealthy, Detail: detail},
		{Name: uiStatusServiceName, State: statusUnhealthy, Detail: detail},
		{Name: mongodbStatusServiceName, State: statusUnhealthy, Detail: detail},
	}
	return statusReport{Overall: statusUnhealthy, Services: services}
}

func evaluateStatus(ctx context.Context, checks statusCheckFuncs) statusReport {
	services := []statusService{
		evaluateHTTPService(ctx, coreHealthServiceName, checks.coreURL, checks, !checks.coreLocal),
		evaluateHTTPService(ctx, uiStatusServiceName, checks.uiURL, checks, !checks.uiLocal),
		evaluateMongoDB(ctx, checks),
	}
	return statusReport{Overall: overallStatus(services), Services: services}
}

func isServiceNotListening(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, windowsConnectionRefused) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "connection refused")
}

func evaluateHTTPService(
	ctx context.Context,
	name string,
	url string,
	checks statusCheckFuncs,
	dockerManaged bool,
) statusService {
	if dockerManaged {
		containerState, tracked := checks.composeStates[name]
		if !tracked {
			return statusService{
				Name:   name,
				State:  statusNotRunning,
				Detail: "container not found",
			}
		}
		if containerState != composeStateRunning {
			return statusService{
				Name:   name,
				State:  statusNotRunning,
				Detail: fmt.Sprintf("container %s", containerState),
			}
		}
	}

	statusCode, err := checks.httpStatus(ctx, url)
	switch {
	case err != nil:
		if dockerManaged || !isServiceNotListening(err) {
			return statusService{Name: name, State: statusUnhealthy, Detail: err.Error()}
		}
		return statusService{Name: name, State: statusNotRunning, Detail: err.Error()}
	case statusCode >= http.StatusOK && statusCode < http.StatusBadRequest:
		return statusService{Name: name, State: statusHealthy, HTTPStatus: statusCode}
	default:
		return statusService{
			Name:       name,
			State:      statusUnhealthy,
			HTTPStatus: statusCode,
			Detail:     fmt.Sprintf("HTTP %d", statusCode),
		}
	}
}

func evaluateMongoDB(ctx context.Context, checks statusCheckFuncs) statusService {
	containerState, tracked := checks.composeStates[mongodbStatusServiceName]
	if !tracked {
		return statusService{
			Name:   mongodbStatusServiceName,
			State:  statusNotRunning,
			Detail: "container not found",
		}
	}
	if containerState != composeStateRunning {
		return statusService{
			Name:   mongodbStatusServiceName,
			State:  statusNotRunning,
			Detail: fmt.Sprintf("container %s", containerState),
		}
	}

	output, err := checks.mongodbPing(ctx)
	if err != nil {
		return statusService{Name: mongodbStatusServiceName, State: statusUnhealthy, Detail: err.Error()}
	}
	trimmed := strings.TrimSpace(output)
	if strings.Contains(trimmed, "{ ok: 1 }") {
		return statusService{Name: mongodbStatusServiceName, State: statusHealthy}
	}
	if trimmed == "" {
		trimmed = "ping did not return ok: 1"
	}
	return statusService{Name: mongodbStatusServiceName, State: statusUnhealthy, Detail: trimmed}
}

func overallStatus(services []statusService) statusState {
	overall := statusHealthy
	for _, service := range services {
		if service.State == statusUnhealthy {
			return statusUnhealthy
		}
		if service.State == statusNotRunning {
			overall = statusNotRunning
		}
	}
	return overall
}

func statusExitCode(report statusReport) int {
	switch report.Overall {
	case statusHealthy:
		return 0
	case statusUnhealthy:
		return statusExitUnhealthy
	case statusNotRunning:
		return statusExitNotRunning
	default:
		return statusExitUnhealthy
	}
}

func statusExitErrorFor(report statusReport) error {
	if report.Overall == statusHealthy {
		return nil
	}
	return &statusExitError{state: report.Overall, code: statusExitCode(report)}
}

func renderStatusJSON(w io.Writer, report statusReport) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(report)
}

func renderStatusText(
	w io.Writer,
	report statusReport,
	psOutput string,
	corePort string,
	uiPort string,
	mongoPort string,
) {
	byName := make(map[string]statusService, len(report.Services))
	for _, service := range report.Services {
		byName[service.Name] = service
	}

	fmt.Fprintln(w, "📊 service status:")
	if trimmed := strings.TrimRight(psOutput, "\n"); trimmed != "" {
		fmt.Fprintln(w, trimmed)
	} else {
		fmt.Fprintln(w, "   no running services")
	}
	fmt.Fprintln(w)

	fmt.Fprintln(w, "💾 database status:")
	fmt.Fprintln(w, "  "+statusTextLine(byName[mongodbStatusServiceName], false))
	fmt.Fprintln(w)

	fmt.Fprintln(w, "🩺 application status:")
	fmt.Fprintln(w, "  "+statusTextLine(byName[coreHealthServiceName], true))
	fmt.Fprintln(w, "  "+statusTextLine(byName[uiStatusServiceName], true))
	fmt.Fprintln(w)

	fmt.Fprintln(w, "🌐 service endpoints:")
	fmt.Fprintf(w, "   ui:      http://localhost:%s\n", uiPort)
	fmt.Fprintf(w, "   api:     http://localhost:%s/v1/api\n", corePort)
	fmt.Fprintf(w, "   mongodb: localhost:%s\n", mongoPort)
	fmt.Fprintln(w)

	fmt.Fprintln(w, "💡 tips:")
	fmt.Fprintln(w, "   view logs:    orchcli logs")
	fmt.Fprintln(w, "   stop services: orchcli stop")
	fmt.Fprintln(w, "   restart:      orchcli restart")
}

func statusTextLine(service statusService, application bool) string {
	switch service.State {
	case statusHealthy:
		if application {
			return fmt.Sprintf("✅ %s is healthy (HTTP %d)", service.Name, service.HTTPStatus)
		}
		return "✅ mongodb is healthy and accepting connections"
	case statusUnhealthy:
		if service.HTTPStatus != 0 {
			return fmt.Sprintf("⚠️  %s returned HTTP %d", service.Name, service.HTTPStatus)
		}
		if service.Detail != "" {
			if application {
				return fmt.Sprintf("❌ %s is not reachable: %s", service.Name, service.Detail)
			}
			return fmt.Sprintf("⚠️  %s status: %s", service.Name, service.Detail)
		}
		return fmt.Sprintf("❌ %s is not healthy", service.Name)
	case statusNotRunning:
		if service.Detail != "" {
			return fmt.Sprintf("❌ %s is not running: %s", service.Name, service.Detail)
		}
		return fmt.Sprintf("❌ %s is not running", service.Name)
	default:
		return fmt.Sprintf("❌ %s is not running", service.Name)
	}
}

func composePSOutput(
	ctx context.Context,
	dockerCompose []string,
	composeFile string,
	projectPath string,
) (string, error) {
	args := append([]string{}, dockerCompose...)
	args = append(args, "-f", composeFile, "ps")
	// #nosec G204 -- executable and compose path come from fixed local commands.
	command := exec.CommandContext(ctx, args[0], args[1:]...)
	command.Dir = projectPath
	output, err := command.Output()
	if err != nil {
		return "", err
	}
	return string(output), nil
}

func composeServiceStates(
	ctx context.Context,
	dockerCompose []string,
	composeFile string,
	projectPath string,
) (map[string]string, error) {
	args := append([]string{}, dockerCompose...)
	args = append(args, "-f", composeFile, "ps", "--all", "--format", "json")
	// #nosec G204 -- executable and compose path come from fixed local commands.
	command := exec.CommandContext(ctx, args[0], args[1:]...)
	command.Dir = projectPath
	output, err := command.Output()
	if err != nil {
		return nil, withCommandStderr(err)
	}
	return parseComposeServiceStates(output), nil
}

func parseComposeServiceStates(output []byte) map[string]string {
	states := make(map[string]string)
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 {
		return states
	}

	var entries []map[string]any
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &entries); err != nil {
			return states
		}
	} else {
		for _, line := range bytes.Split(trimmed, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			var entry map[string]any
			if err := json.Unmarshal(line, &entry); err == nil {
				entries = append(entries, entry)
			}
		}
	}

	for _, entry := range entries {
		serviceName := stringField(entry, "Service")
		if serviceName == "" {
			continue
		}
		state := strings.ToLower(strings.TrimSpace(stringField(entry, "State")))
		if state == "" {
			state = stateFromStatus(stringField(entry, "Status"))
		}
		if state == "up" {
			state = composeStateRunning
		}
		states[serviceName] = state
	}
	return states
}

func stateFromStatus(status string) string {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(status)))
	if len(fields) == 0 {
		return "unknown"
	}
	if fields[0] == "up" {
		return composeStateRunning
	}
	return fields[0]
}

func stringField(entry map[string]any, name string) string {
	for key, value := range entry {
		if strings.EqualFold(key, name) {
			if text, ok := value.(string); ok {
				return text
			}
		}
	}
	return ""
}

func checkHTTPStatus(ctx context.Context, url string) (int, error) {
	client := &http.Client{Timeout: 2 * time.Second}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	return response.StatusCode, nil
}

func runMongoPing(
	ctx context.Context,
	dockerCompose []string,
	composeFile string,
	projectPath string,
) (string, error) {
	args := append([]string{}, dockerCompose...)
	args = append(args,
		"-f", composeFile,
		"exec", "-T", mongodbStatusServiceName,
		"mongosh", "--eval", "db.adminCommand('ping')",
	)
	// #nosec G204 -- executable and compose path come from fixed local commands.
	command := exec.CommandContext(ctx, args[0], args[1:]...)
	command.Dir = projectPath
	output, err := command.Output()
	return string(output), withCommandStderr(err)
}

func withCommandStderr(err error) error {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if text := strings.TrimSpace(string(exitErr.Stderr)); text != "" {
			return fmt.Errorf("%w: %s", err, text)
		}
	}
	return err
}
