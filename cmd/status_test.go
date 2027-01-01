package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

const (
	testCoreURL     = "http://core.test"
	testUIURL       = "http://ui.test"
	testExited      = "exited"
	testPaused      = "paused"
	mongoOKResponse = "{ ok: 1 }"
)

//nolint:govet // Field order keeps each table case readable.
func TestParseComposeServiceStates(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  map[string]string
	}{
		{
			name:  "json array",
			input: `[{"Service":"core","State":"running"},{"Service":"mongodb","State":"exited"}]`,
			want: map[string]string{
				coreHealthServiceName:    composeStateRunning,
				mongodbStatusServiceName: testExited,
			},
		},
		{
			name:  "json lines with lowercase keys",
			input: "{\"service\":\"core\",\"state\":\"running\"}\n{\"service\":\"ui\",\"state\":\"paused\"}\n",
			want: map[string]string{
				coreHealthServiceName: composeStateRunning,
				uiStatusServiceName:   testPaused,
			},
		},
		{
			name:  "status fallback",
			input: `[{"Service":"ui","Status":"Up 5 minutes (healthy)"}]`,
			want:  map[string]string{uiStatusServiceName: composeStateRunning},
		},
		{
			name:  "not json",
			input: "NAME STATUS PORTS\n",
			want:  map[string]string{},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := parseComposeServiceStates([]byte(test.input))
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("parseComposeServiceStates() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestEvaluateStatusHealthy(t *testing.T) {
	report := evaluateStatus(context.Background(), statusCheckFuncs{
		composeStates: map[string]string{
			coreHealthServiceName:    composeStateRunning,
			uiStatusServiceName:      composeStateRunning,
			mongodbStatusServiceName: composeStateRunning,
		},
		coreURL: testCoreURL,
		uiURL:   testUIURL,
		httpStatus: func(context.Context, string) (int, error) {
			return http.StatusOK, nil
		},
		mongodbPing: func(context.Context) (string, error) {
			return mongoOKResponse + "\n", nil
		},
	})

	if report.Overall != statusHealthy {
		t.Fatalf("overall = %q, want %q", report.Overall, statusHealthy)
	}
	if statusExitCode(report) != 0 {
		t.Fatalf("exit code = %d, want 0", statusExitCode(report))
	}
	if err := statusExitErrorFor(report); err != nil {
		t.Fatalf("healthy status returned error: %v", err)
	}
	for _, service := range report.Services {
		if service.State != statusHealthy {
			t.Fatalf("%s state = %q, want healthy", service.Name, service.State)
		}
	}
}

func TestEvaluateStatusUnhealthy(t *testing.T) {
	report := evaluateStatus(context.Background(), statusCheckFuncs{
		composeStates: map[string]string{
			coreHealthServiceName:    composeStateRunning,
			uiStatusServiceName:      composeStateRunning,
			mongodbStatusServiceName: composeStateRunning,
		},
		coreURL: testCoreURL,
		uiURL:   testUIURL,
		httpStatus: func(_ context.Context, url string) (int, error) {
			if strings.Contains(url, coreHealthServiceName) {
				return http.StatusServiceUnavailable, nil
			}
			return http.StatusOK, nil
		},
		mongodbPing: func(context.Context) (string, error) {
			return "{ ok: 0 }", nil
		},
	})

	if report.Overall != statusUnhealthy {
		t.Fatalf("overall = %q, want %q", report.Overall, statusUnhealthy)
	}
	if statusExitCode(report) != 1 {
		t.Fatalf("exit code = %d, want 1", statusExitCode(report))
	}
	err := statusExitErrorFor(report)
	var exitErr interface{ ExitCode() int }
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("error = %v, want exit code 1", err)
	}
	byName := map[string]statusService{}
	for _, service := range report.Services {
		byName[service.Name] = service
	}
	if byName[coreHealthServiceName].State != statusUnhealthy ||
		byName[coreHealthServiceName].HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("core = %+v, want unhealthy HTTP 503", byName[coreHealthServiceName])
	}
	if byName[uiStatusServiceName].State != statusHealthy {
		t.Fatalf("ui = %+v, want healthy", byName[uiStatusServiceName])
	}
	if byName[mongodbStatusServiceName].State != statusUnhealthy {
		t.Fatalf("mongodb = %+v, want unhealthy", byName[mongodbStatusServiceName])
	}
}

func TestEvaluateStatusNotRunning(t *testing.T) {
	report := evaluateStatus(context.Background(), statusCheckFuncs{
		composeStates: map[string]string{
			coreHealthServiceName:    testExited,
			uiStatusServiceName:      testExited,
			mongodbStatusServiceName: testExited,
		},
		coreURL: testCoreURL,
		uiURL:   testUIURL,
		httpStatus: func(context.Context, string) (int, error) {
			t.Fatal("http probe should not run for stopped containers")
			return 0, nil
		},
		mongodbPing: func(context.Context) (string, error) {
			t.Fatal("mongodb ping should not run for stopped containers")
			return "", nil
		},
	})

	if report.Overall != statusNotRunning {
		t.Fatalf("overall = %q, want %q", report.Overall, statusNotRunning)
	}
	if statusExitCode(report) != 2 {
		t.Fatalf("exit code = %d, want 2", statusExitCode(report))
	}
	for _, service := range report.Services {
		if service.State != statusNotRunning {
			t.Fatalf("%s state = %q, want not_running", service.Name, service.State)
		}
	}
}

func TestEvaluateStatusRunningButUnreachableIsUnhealthy(t *testing.T) {
	report := evaluateStatus(context.Background(), statusCheckFuncs{
		composeStates: map[string]string{
			coreHealthServiceName:    composeStateRunning,
			uiStatusServiceName:      composeStateRunning,
			mongodbStatusServiceName: composeStateRunning,
		},
		coreURL: testCoreURL,
		uiURL:   testUIURL,
		httpStatus: func(context.Context, string) (int, error) {
			return 0, errors.New("connection refused")
		},
		mongodbPing: func(context.Context) (string, error) {
			return "", errors.New("mongosh failed")
		},
	})

	if report.Overall != statusUnhealthy {
		t.Fatalf("overall = %q, want %q", report.Overall, statusUnhealthy)
	}
	for _, service := range report.Services {
		if service.State != statusUnhealthy {
			t.Fatalf("%s state = %q, want unhealthy", service.Name, service.State)
		}
	}
}

func TestRenderStatusJSONIsMachineReadable(t *testing.T) {
	report := statusReport{
		Overall: statusUnhealthy,
		Services: []statusService{
			{Name: coreHealthServiceName, State: statusUnhealthy, HTTPStatus: 503, Detail: "HTTP 503"},
			{Name: uiStatusServiceName, State: statusHealthy, HTTPStatus: 200},
			{Name: mongodbStatusServiceName, State: statusNotRunning, Detail: "container exited"},
		},
	}
	var output bytes.Buffer
	if err := renderStatusJSON(&output, report); err != nil {
		t.Fatalf("renderStatusJSON: %v", err)
	}
	if strings.Contains(output.String(), "checking") {
		t.Fatalf("JSON output contains human text: %s", output.String())
	}
	var decoded statusReport
	if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
		t.Fatalf("JSON output is invalid: %v\n%s", err, output.String())
	}
	if decoded.Overall != statusUnhealthy || len(decoded.Services) != 3 {
		t.Fatalf("decoded report = %+v", decoded)
	}
}

func TestEvaluateStatusDockerServiceWithoutContainerIsNotRunning(t *testing.T) {
	coreProbed := false
	report := evaluateStatus(context.Background(), statusCheckFuncs{
		composeStates: map[string]string{
			uiStatusServiceName:      composeStateRunning,
			mongodbStatusServiceName: composeStateRunning,
		},
		coreURL: testCoreURL,
		uiURL:   testUIURL,
		httpStatus: func(_ context.Context, probeURL string) (int, error) {
			if probeURL == testCoreURL {
				coreProbed = true
			}
			return http.StatusOK, nil
		},
		mongodbPing: func(context.Context) (string, error) {
			return mongoOKResponse, nil
		},
	})

	if report.Overall != statusNotRunning || statusExitCode(report) != 2 {
		t.Fatalf("overall = %q, exit = %d, want not_running and 2", report.Overall, statusExitCode(report))
	}
	if coreProbed {
		t.Fatal("HTTP probe ran for a missing Docker-managed service")
	}
	byName := map[string]statusService{}
	for _, service := range report.Services {
		byName[service.Name] = service
	}
	if byName[coreHealthServiceName].State != statusNotRunning {
		t.Fatalf("core = %+v, want not_running", byName[coreHealthServiceName])
	}
}

func TestEvaluateStatusHostServiceTimeoutIsUnhealthy(t *testing.T) {
	report := evaluateStatus(context.Background(), statusCheckFuncs{
		composeStates: map[string]string{
			uiStatusServiceName:      composeStateRunning,
			mongodbStatusServiceName: composeStateRunning,
		},
		coreLocal: true,
		coreURL:   testCoreURL,
		uiURL:     testUIURL,
		httpStatus: func(_ context.Context, probeURL string) (int, error) {
			if probeURL == testCoreURL {
				return 0, &url.Error{Op: http.MethodGet, URL: probeURL, Err: context.DeadlineExceeded}
			}
			return http.StatusOK, nil
		},
		mongodbPing: func(context.Context) (string, error) {
			return mongoOKResponse, nil
		},
	})

	if report.Overall != statusUnhealthy || statusExitCode(report) != 1 {
		t.Fatalf("overall = %q, exit = %d, want unhealthy and 1", report.Overall, statusExitCode(report))
	}
	byName := map[string]statusService{}
	for _, service := range report.Services {
		byName[service.Name] = service
	}
	if byName[coreHealthServiceName].State != statusUnhealthy {
		t.Fatalf("core = %+v, want unhealthy", byName[coreHealthServiceName])
	}
}

func TestEvaluateStatusHostServiceConnectionRefusedIsNotRunning(t *testing.T) {
	report := evaluateStatus(context.Background(), statusCheckFuncs{
		composeStates: map[string]string{
			uiStatusServiceName:      composeStateRunning,
			mongodbStatusServiceName: composeStateRunning,
		},
		coreLocal: true,
		coreURL:   testCoreURL,
		uiURL:     testUIURL,
		httpStatus: func(_ context.Context, probeURL string) (int, error) {
			if probeURL == testCoreURL {
				return 0, &url.Error{Op: "Get", URL: probeURL, Err: syscall.ECONNREFUSED}
			}
			return http.StatusOK, nil
		},
		mongodbPing: func(context.Context) (string, error) {
			return mongoOKResponse, nil
		},
	})

	if report.Overall != statusNotRunning || statusExitCode(report) != 2 {
		t.Fatalf("overall = %q, exit = %d, want not_running and 2", report.Overall, statusExitCode(report))
	}
	byName := map[string]statusService{}
	for _, service := range report.Services {
		byName[service.Name] = service
	}
	if byName[coreHealthServiceName].State != statusNotRunning {
		t.Fatalf("core = %+v, want not_running", byName[coreHealthServiceName])
	}
}

func TestIsServiceNotListeningWindowsConnectionRefused(t *testing.T) {
	err := fmt.Errorf("dial tcp 127.0.0.1:3000: %w", syscall.Errno(10061))
	if !isServiceNotListening(err) {
		t.Fatalf("isServiceNotListening(%v) = false, want true", err)
	}
	timeout := &url.Error{Op: "Get", URL: testCoreURL, Err: context.DeadlineExceeded}
	if isServiceNotListening(timeout) {
		t.Fatalf("isServiceNotListening(%v) = true, want false", timeout)
	}
}

func TestComposeInspectionFailureReport(t *testing.T) {
	inspectionErr := errors.New("compose ps exited 7")
	report := composeInspectionFailureReport(inspectionErr)
	if report.Overall != statusUnhealthy || statusExitCode(report) != 1 {
		t.Fatalf("overall = %q, exit = %d, want unhealthy and 1", report.Overall, statusExitCode(report))
	}
	for _, service := range report.Services {
		if service.State != statusUnhealthy {
			t.Fatalf("%s state = %q, want unhealthy", service.Name, service.State)
		}
		if !strings.Contains(service.Detail, "compose ps exited 7") {
			t.Fatalf("%s detail = %q, missing inspection error", service.Name, service.Detail)
		}
	}
}

func TestSilentExitOnlyMatchesCommandStatus(t *testing.T) {
	wrappedExecErr := fmt.Errorf("failed to check service status: %w", &exec.ExitError{})
	if code, ok := silentExitCode(wrappedExecErr); ok {
		t.Fatalf("wrapped exec.ExitError treated as silent status exit with code %d", code)
	}
	if code, ok := silentExitCode(&statusExitError{state: statusNotRunning, code: 2}); !ok || code != 2 {
		t.Fatalf("statusExitError = (%d, %v), want (2, true)", code, ok)
	}
}
