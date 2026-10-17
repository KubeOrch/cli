package opsprobe

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"github.com/kubeorch/cli/internal/recovery"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

func newHTTPClient(p Plan) (*http.Client, error) {
	var roots *x509.CertPool
	if p.Trust.CAFile != "" {
		raw, err := recovery.ReadProtectedLocal(p.Trust.CAFile, 64<<10)
		if err != nil {
			return nil, ErrInput
		}
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM(raw) {
			return nil, ErrInput
		}
	}
	timeout := time.Duration(p.TimeoutMs) * time.Millisecond
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, ErrInput
		}
		if p.Profile == "local-loopback-v1" && strings.EqualFold(host, "localhost") {
			address = net.JoinHostPort("127.0.0.1", port)
		}
		return (&net.Dialer{Timeout: timeout}).DialContext(ctx, network, address)
	}
	return &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }, Transport: &http.Transport{Proxy: nil, DialContext: dial, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}, TLSHandshakeTimeout: timeout, ResponseHeaderTimeout: timeout, DisableKeepAlives: true, MaxResponseHeaderBytes: 16 << 10}}, nil
}
func latency(d time.Duration) string {
	switch {
	case d < 10*time.Millisecond:
		return "lt10ms"
	case d < 100*time.Millisecond:
		return "lt100ms"
	case d < time.Second:
		return "lt1s"
	case d < 5*time.Second:
		return "lt5s"
	default:
		return "gte5s"
	}
}
func transportCode(err error) string {
	var unknown x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var tlsError *tls.CertificateVerificationError
	if errors.As(err, &unknown) || errors.As(err, &hostname) || errors.As(err, &invalid) || errors.As(err, &tlsError) {
		return "TLS_REJECTED"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "TIMEOUT"
	}
	var network net.Error
	if errors.As(err, &network) && network.Timeout() {
		return "TIMEOUT"
	}
	return "UNREACHABLE"
}
func probe(ctx context.Context, client *http.Client, p Plan, component string) (result Check) {
	result = Check{Component: component, Status: "unavailable", Code: "UNREACHABLE", LatencyBucket: "not_measured"}
	start := time.Now()
	defer func() {
		if ctx.Err() != nil {
			result.Status = "unknown"
			result.Code = "INTERRUPTED"
			result.LatencyBucket = "not_measured"
		} else {
			result.LatencyBucket = latency(time.Since(start))
		}
	}()
	target := p.CoreOrigin + "/v1"
	if component == "core_readiness" {
		target = p.CoreOrigin + "/v1/ready"
	}
	if component == "ui_runtime" {
		target = p.UIOrigin + "/runtime-config.js"
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return result
	}
	request.Header.Set("Accept", "application/json, application/javascript")
	request.Header.Set("Cache-Control", "no-store")
	response, err := client.Do(request)
	if err != nil {
		result.Code = transportCode(err)
		return result
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		result.Code = "HTTP_REJECTED"
		return result
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	if err != nil {
		result.Code = transportCode(err)
		return result
	}
	if len(raw) > 4096 || !validResponse(raw, p, component) {
		result.Code = "INVALID_RESPONSE"
		return result
	}
	result.Status = "available"
	result.Code = "OK"
	return result
}
func validResponse(raw []byte, p Plan, component string) bool {
	if component == "ui_runtime" {
		prefix := []byte("window.__KUBEORCH_RUNTIME_CONFIG__=Object.freeze(")
		suffix := []byte(");")
		if !bytes.HasPrefix(raw, prefix) || !bytes.HasSuffix(raw, suffix) {
			return false
		}
		raw = raw[len(prefix) : len(raw)-len(suffix)]
		var config struct {
			APIURL string `json:"apiUrl"`
		}
		return decode(raw, &config) == nil && config.APIURL == p.CoreOrigin+"/v1/api"
	}
	if component == "core_liveness" {
		var body struct {
			Message string `json:"message"`
			Status  string `json:"status"`
		}
		return decode(raw, &body) == nil && body.Message == "Hello KubeOrchestra!" && body.Status == "success"
	}
	var body struct {
		Status string `json:"status"`
	}
	return decode(raw, &body) == nil && body.Status == "ready"
}
func overall(checks []Check) string {
	all := true
	for _, check := range checks {
		if check.Status == "unknown" {
			return "unknown"
		}
		if check.Status != "available" {
			all = false
		}
	}
	if all {
		return "available"
	}
	for _, check := range checks {
		if (check.Component == "core_liveness" || check.Component == "ui_runtime") && check.Status == "unavailable" {
			return "unavailable"
		}
	}
	return "degraded"
}
func reportFor(p Plan, slot int64, now time.Time, checks []Check) Report {
	return Report{SchemaVersion: ReportSchema, PlanID: p.PlanID, PlanSHA256: planHash(p), ReleaseVersion: p.ReleaseVersion, SignedPayloadSHA256: p.SignedPayloadSHA256, HostedContractSHA256: p.HostedContractSHA256, GeneratedAt: now.UTC(), Slot: slot, Overall: overall(checks), Checks: checks, Alerts: []Alert{}}
}
func interrupted(p Plan, slot int64, now time.Time) Report {
	checks := []Check{}
	for _, component := range components {
		checks = append(checks, Check{component, "unknown", "INTERRUPTED", "not_measured"})
	}
	return reportFor(p, slot, now, checks)
}
