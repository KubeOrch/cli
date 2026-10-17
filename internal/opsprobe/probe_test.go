package opsprobe

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"github.com/kubeorch/cli/internal/recovery"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func protected(t *testing.T, file string, raw []byte) {
	t.Helper()
	require.NoError(t, os.WriteFile(file, raw, 0600))
	require.NoError(t, recovery.Protect(file, false))
}
func testPlan(t *testing.T) (Plan, string, string, *atomic.Bool, *atomic.Int64) {
	t.Helper()
	var failed atomic.Bool
	var calls atomic.Int64
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		require.Equal(t, "", r.Header.Get("Authorization"))
		require.Equal(t, "GET", r.Method)
		switch r.URL.Path {
		case "/v1":
			_, _ = w.Write([]byte(`{"status":"success","message":"Hello KubeOrchestra!"}`))
		case "/v1/":
			// Match Gin's real route boundary: the probe must use /v1 directly.
			http.Redirect(w, r, "/v1", http.StatusMovedPermanently)
		case "/v1/ready":
			if failed.Load() {
				w.WriteHeader(503)
				_, _ = w.Write([]byte(`{"detail":"PRIVATE_DATABASE_TOKEN"}`))
			} else {
				_, _ = w.Write([]byte(`{"status":"ready"}`))
			}
		default:
			t.Error("unexpected route")
		}
	}))
	t.Cleanup(core.Close)
	ui := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		require.Equal(t, "/runtime-config.js", r.URL.Path)
		_, _ = w.Write([]byte(`window.__KUBEORCH_RUNTIME_CONFIG__=Object.freeze({"apiUrl":"` + core.URL + `/v1/api"});`))
	}))
	t.Cleanup(ui.Close)
	p := Plan{SchemaVersion: "kubeorch.ops-probe.v1", PlanID: "11111111-2222-4333-8444-555555555555", Profile: "local-loopback-v1", ReleaseVersion: "v0.0.1-local", SignedPayloadSHA256: strings.Repeat("a", 64), HostedContractSHA256: strings.Repeat("b", 64), CoreOrigin: core.URL, UIOrigin: ui.URL, Trust: Trust{CAFile: ""}, IntervalSeconds: 60, TimeoutMs: 250, FailureThreshold: 2, RecoveryThreshold: 2}
	dir := t.TempDir()
	require.NoError(t, recovery.Protect(dir, true))
	path := filepath.Join(dir, "plan.json")
	raw, _ := json.Marshal(p)
	protected(t, path, raw)
	return p, path, filepath.Join(dir, "state"), &failed, &calls
}
func TestFixedProbeReportsCurrentStateTransitionsAndSlotDeduplication(t *testing.T) {
	p, path, dir, failed, calls := testPlan(t)
	now := time.Now().Add(-10 * time.Minute).Truncate(time.Minute).Add(10 * time.Second)
	clock := func() time.Time { return now }
	report, err := run(t.Context(), path, dir, "", clock)
	require.NoError(t, err)
	require.Equal(t, "available", report.Overall)
	require.Empty(t, report.Alerts)
	require.True(t, report.valid(p))
	count := calls.Load()
	again, err := run(t.Context(), path, dir, "", clock)
	require.NoError(t, err)
	require.Equal(t, report, again)
	require.Equal(t, count, calls.Load())
	failed.Store(true)
	now = now.Add(time.Minute)
	report, err = run(t.Context(), path, dir, "", clock)
	require.NoError(t, err)
	require.Equal(t, "degraded", report.Overall)
	require.Empty(t, report.Alerts)
	now = now.Add(time.Minute)
	report, err = run(t.Context(), path, dir, "", clock)
	require.NoError(t, err)
	require.Equal(t, []Alert{{Component: "core_readiness", State: "firing", Code: "HTTP_REJECTED", OccurredAt: report.GeneratedAt}}, report.Alerts)
	failed.Store(false)
	now = now.Add(time.Minute)
	report, err = run(t.Context(), path, dir, "", clock)
	require.NoError(t, err)
	require.Empty(t, report.Alerts)
	now = now.Add(time.Minute)
	report, err = run(t.Context(), path, dir, "", clock)
	require.NoError(t, err)
	require.Equal(t, "resolved", report.Alerts[0].State)
	raw, _ := json.Marshal(report)
	require.NotContains(t, string(raw), "PRIVATE_")
	require.NotContains(t, string(raw), p.CoreOrigin)
	require.NotContains(t, string(raw), p.UIOrigin)
}
func TestMonitoringPlanRejectsAmbiguityUnsafeOriginsAndOverrides(t *testing.T) {
	p, path, _, _, _ := testPlan(t)
	for _, mutation := range []func(*Plan){func(p *Plan) { p.CoreOrigin += "?" }, func(p *Plan) { p.UIOrigin += "#" }, func(p *Plan) { p.CoreOrigin = "http://example.com" }, func(p *Plan) { p.CoreOrigin = "http://localhost:080" }, func(p *Plan) { p.Profile = "https-v1" }, func(p *Plan) { p.IntervalSeconds = 0 }, func(p *Plan) { p.TimeoutMs = 5001 }, func(p *Plan) { p.FailureThreshold = 11 }, func(p *Plan) { p.PlanID = "00000000-0000-0000-0000-000000000000" }} {
		copy := p
		mutation(&copy)
		raw, _ := json.Marshal(copy)
		protected(t, path, raw)
		_, err := Validate(path)
		require.Error(t, err)
	}
	raw, _ := json.Marshal(p)
	for _, bad := range []string{strings.Replace(string(raw), `"profile":`, `"profile":"local-loopback-v1","profile":`, 1), strings.Replace(string(raw), `"planId":`, `"PlanId":`, 1), strings.TrimSuffix(string(raw), "}") + `,"token":"PRIVATE_TOKEN"}`, strings.Replace(string(raw), `"caFile":""`, `"caFile":null`, 1), string(raw) + ` {}`} {
		protected(t, path, []byte(bad))
		_, err := Validate(path)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "PRIVATE_")
	}
}
func TestStrictHTTPResponseAndRedirectBoundaries(t *testing.T) {
	p, _, _, _, _ := testPlan(t)
	var escaped atomic.Int64
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { escaped.Add(1) }))
	defer destination.Close()
	for _, body := range []string{`{"status":"ready","status":"ready"}`, `{"status":"ready","error":"PRIVATE_TOKEN"}`, strings.Repeat("x", 4097), `{"Status":"ready"}`, `{"status":null}`, `{"status":"ready"} {}`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
		p.CoreOrigin = server.URL
		client, err := newHTTPClient(p)
		require.NoError(t, err)
		result := probe(t.Context(), client, p, "core_readiness")
		server.Close()
		require.Equal(t, "INVALID_RESPONSE", result.Code)
		raw, _ := json.Marshal(result)
		require.NotContains(t, string(raw), "PRIVATE_")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, destination.URL, 302) }))
	defer server.Close()
	p.CoreOrigin = server.URL
	client, err := newHTTPClient(p)
	require.NoError(t, err)
	require.Equal(t, "unavailable", probe(t.Context(), client, p, "core_readiness").Status)
	require.Zero(t, escaped.Load())
	require.False(t, validResponse([]byte(`window.__KUBEORCH_RUNTIME_CONFIG__=Object.freeze({"apiUrl":"https://evil.example/v1/api"});`), p, "ui_runtime"))
	require.False(t, validResponse([]byte(`eval("PRIVATE_TOKEN")`), p, "ui_runtime"))
}
func TestExplicitCertificateTrustAndNoProxy(t *testing.T) {
	p, _, _, _, _ := testPlan(t)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"status":"ready"}`)) }))
	defer server.Close()
	p.Profile = "https-v1"
	p.CoreOrigin = server.URL
	client, err := newHTTPClient(p)
	require.NoError(t, err)
	require.Equal(t, "TLS_REJECTED", probe(t.Context(), client, p, "core_readiness").Code)
	dir := t.TempDir()
	require.NoError(t, recovery.Protect(dir, true))
	file := filepath.Join(dir, "ca.pem")
	protected(t, file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	p.Trust.CAFile = file
	client, err = newHTTPClient(p)
	require.NoError(t, err)
	require.Equal(t, "OK", probe(t.Context(), client, p, "core_readiness").Code)
	require.Nil(t, client.Transport.(*http.Transport).Proxy)
	require.False(t, client.Transport.(*http.Transport).TLSClientConfig.InsecureSkipVerify)
}
func TestCancellationAndInterruptedSlotCannotResolveOldFailures(t *testing.T) {
	_, path, dir, failed, _ := testPlan(t)
	now := time.Now().Add(-10 * time.Minute).Truncate(time.Minute).Add(10 * time.Second)
	clock := func() time.Time { return now }
	failed.Store(true)
	_, err := run(t.Context(), path, dir, "", clock)
	require.NoError(t, err)
	now = now.Add(time.Minute)
	report, err := run(t.Context(), path, dir, "", clock)
	require.NoError(t, err)
	require.Equal(t, "firing", report.Alerts[0].State)
	failed.Store(false)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	now = now.Add(time.Minute)
	report, err = run(ctx, path, dir, "", clock)
	require.NoError(t, err)
	require.Equal(t, "unknown", report.Overall)
	require.Empty(t, report.Alerts)
	for _, check := range report.Checks {
		require.Equal(t, "INTERRUPTED", check.Code)
		require.Equal(t, "not_measured", check.LatencyBucket)
	}
	now = now.Add(time.Minute)
	report, err = run(t.Context(), path, dir, "", clock)
	require.NoError(t, err)
	require.Empty(t, report.Alerts, "one success after unknown cannot resolve a two-success threshold")
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type cancelOnBodyRead struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelOnBodyRead) Read(p []byte) (int, error) {
	b.cancel()
	return b.ReadCloser.Read(p)
}

func TestSlowBodyCancellationIsUnknownAndTimeoutMeasuresWholeProbe(t *testing.T) {
	p, _, _, _, _ := testPlan(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	p.CoreOrigin = server.URL
	client, err := newHTTPClient(p)
	require.NoError(t, err)
	result := probe(t.Context(), client, p, "core_readiness")
	require.Equal(t, "unavailable", result.Status)
	require.Equal(t, "TIMEOUT", result.Code)
	require.Equal(t, "lt1s", result.LatencyBucket, "the 250ms body timeout must count toward latency")

	client, err = newHTTPClient(p)
	require.NoError(t, err)
	base := client.Transport
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		response, err := base.RoundTrip(r)
		if err == nil {
			response.Body = cancelOnBodyRead{ReadCloser: response.Body, cancel: cancel}
		}
		return response, err
	})
	result = probe(ctx, client, p, "core_readiness")
	require.Equal(t, Check{Component: "core_readiness", Status: "unknown", Code: "INTERRUPTED", LatencyBucket: "not_measured"}, result)
}

func TestStateCorruptionPlanChangeAndHardlinksFailWithoutHTTP(t *testing.T) {
	p, path, dir, _, calls := testPlan(t)
	now := time.Now().Add(-time.Minute)
	clock := func() time.Time { return now }
	_, err := run(t.Context(), path, dir, "", clock)
	require.NoError(t, err)
	count := calls.Load()
	file := filepath.Join(dir, "state.json")
	original, err := os.ReadFile(file)
	require.NoError(t, err)
	protected(t, file, append(original, []byte(` {}`)...))
	_, err = run(t.Context(), path, dir, "", clock)
	require.Error(t, err)
	require.Equal(t, count, calls.Load())
	for _, alerts := range [][]Alert{
		{{Component: "core_liveness", State: "firing", Code: "HTTP_REJECTED"}},
		{{Component: "core_liveness", State: "resolved", Code: "OK"}, {Component: "core_liveness", State: "resolved", Code: "OK"}},
	} {
		var corrupt state
		require.NoError(t, json.Unmarshal(original, &corrupt))
		for i := range alerts {
			alerts[i].OccurredAt = corrupt.LastReport.GeneratedAt
		}
		corrupt.LastReport.Alerts = alerts
		raw, _ := json.Marshal(corrupt)
		protected(t, file, raw)
		_, err = run(t.Context(), path, dir, "", clock)
		require.Error(t, err, "contradictory or duplicate stored alerts must reject")
		require.Equal(t, count, calls.Load())
	}
	protected(t, file, original)
	p.FailureThreshold++
	raw, _ := json.Marshal(p)
	protected(t, path, raw)
	_, err = run(t.Context(), path, dir, "", clock)
	require.Error(t, err)
	require.Equal(t, count, calls.Load())
	p.FailureThreshold--
	raw, _ = json.Marshal(p)
	protected(t, path, raw)
	link := filepath.Join(filepath.Dir(dir), "linked-state")
	require.NoError(t, os.Link(file, link))
	_, err = run(t.Context(), path, dir, "", clock)
	require.Error(t, err)
	require.Equal(t, count, calls.Load())
}
func TestPrivateSlotLockRejectsConcurrentProbe(t *testing.T) {
	_, path, dir, _, _ := testPlan(t)
	require.NoError(t, recovery.CreateProtectedDirectory(dir))
	unlock, err := recovery.LockProtected(filepath.Join(dir, "probe"))
	require.NoError(t, err)
	defer unlock()
	_, err = Run(t.Context(), path, dir, "")
	require.ErrorIs(t, err, ErrBusy)
}

func TestMetricsTextfileOnlyReplacesRecordedOwnedBytes(t *testing.T) {
	_, path, dir, _, _ := testPlan(t)
	require.NoError(t, recovery.CreateProtectedDirectory(dir))
	metrics := filepath.Join(dir, "metrics.prom")
	protected(t, metrics, []byte("PRIVATE_UNRELATED_FILE"))
	_, err := Run(t.Context(), path, dir, metrics)
	require.Error(t, err)
	raw, err := os.ReadFile(metrics)
	require.NoError(t, err)
	require.Equal(t, "PRIVATE_UNRELATED_FILE", string(raw))
	require.NoError(t, os.Remove(metrics))
	report, err := Run(t.Context(), path, dir, metrics)
	require.NoError(t, err)
	raw, err = os.ReadFile(metrics)
	require.NoError(t, err)
	require.Contains(t, string(raw), `component="core_readiness"`)
	require.NotContains(t, string(raw), "PRIVATE_")
	again, err := Run(t.Context(), path, dir, metrics)
	require.NoError(t, err)
	require.Equal(t, report, again)
	protected(t, metrics, []byte("PRIVATE_REPLACEMENT"))
	_, err = Run(t.Context(), path, dir, metrics)
	require.Error(t, err)
}
