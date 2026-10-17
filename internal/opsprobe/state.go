package opsprobe

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/kubeorch/cli/internal/recovery"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type counter struct {
	Component string `json:"component"`
	Failures  int    `json:"failures"`
	Successes int    `json:"successes"`
	Firing    bool   `json:"firing"`
}
type state struct {
	SchemaVersion string    `json:"schemaVersion"`
	PlanID        string    `json:"planId"`
	PlanSHA256    string    `json:"planSHA256"`
	Slot          int64     `json:"slot"`
	Phase         string    `json:"phase"`
	Counters      []counter `json:"counters"`
	LastReport    Report    `json:"lastReport"`
	History       []Alert   `json:"history"`
	MetricsSHA256 string    `json:"metricsSHA256"`
}

func (r Report) valid(p Plan) bool {
	if r.SchemaVersion != ReportSchema || r.PlanID != p.PlanID || r.PlanSHA256 != planHash(p) || r.ReleaseVersion != p.ReleaseVersion || r.SignedPayloadSHA256 != p.SignedPayloadSHA256 || r.HostedContractSHA256 != p.HostedContractSHA256 || r.GeneratedAt.IsZero() || r.GeneratedAt.After(time.Now().Add(5*time.Second)) || r.Slot < 0 || r.GeneratedAt.Unix()/int64(p.IntervalSeconds) != r.Slot || len(r.Checks) != 3 || r.Alerts == nil || len(r.Alerts) > 3 || r.Overall != overall(r.Checks) {
		return false
	}
	for i, check := range r.Checks {
		if check.Component != components[i] || !oneOf(check.Status, "available", "unavailable", "unknown") || !oneOf(check.Code, "OK", "HTTP_REJECTED", "UNREACHABLE", "TIMEOUT", "TLS_REJECTED", "INVALID_RESPONSE", "INTERRUPTED") || !oneOf(check.LatencyBucket, "lt10ms", "lt100ms", "lt1s", "lt5s", "gte5s", "not_measured") || check.Status == "available" && check.Code != "OK" || check.Status != "available" && check.Code == "OK" || (check.Status == "unknown") != (check.Code == "INTERRUPTED") || (check.Status == "unknown") != (check.LatencyBucket == "not_measured") {
			return false
		}
	}
	seen := map[string]bool{}
	for _, alert := range r.Alerts {
		if !validAlert(alert) || !alert.OccurredAt.Equal(r.GeneratedAt) || seen[alert.Component] {
			return false
		}
		seen[alert.Component] = true
		for _, check := range r.Checks {
			if check.Component == alert.Component && (check.Status == "unknown" || check.Code != alert.Code || (alert.State == "resolved") != (check.Status == "available")) {
				return false
			}
		}
	}
	return true
}
func oneOf(v string, values ...string) bool {
	for _, value := range values {
		if value == v {
			return true
		}
	}
	return false
}
func validAlert(a Alert) bool {
	return oneOf(a.Component, components...) && oneOf(a.State, "firing", "resolved") && oneOf(a.Code, "OK", "HTTP_REJECTED", "UNREACHABLE", "TIMEOUT", "TLS_REJECTED", "INVALID_RESPONSE") && !a.OccurredAt.IsZero() && a.State == "resolved" == (a.Code == "OK")
}
func validState(s state, p Plan) bool {
	if s.SchemaVersion != "kubeorch.ops-probe-state.v1" || s.PlanID != p.PlanID || s.PlanSHA256 != planHash(p) || s.Slot < 0 || !oneOf(s.Phase, "running", "complete") || len(s.Counters) != 3 || s.History == nil || len(s.History) > 256 || !s.LastReport.valid(p) || s.LastReport.Slot != s.Slot || s.MetricsSHA256 != "" && !hashPattern.MatchString(s.MetricsSHA256) {
		return false
	}
	for i, c := range s.Counters {
		if c.Component != components[i] || c.Failures < 0 || c.Failures > p.FailureThreshold || c.Successes < 0 || c.Successes > p.RecoveryThreshold || c.Failures > 0 && c.Successes > 0 {
			return false
		}
	}
	for _, a := range s.History {
		if !validAlert(a) || a.OccurredAt.After(s.LastReport.GeneratedAt) {
			return false
		}
	}
	return true
}
func Run(ctx context.Context, planPath, directory, metricsFile string) (Report, error) {
	return run(ctx, planPath, directory, metricsFile, time.Now)
}
func run(ctx context.Context, planPath, directory, metricsFile string, clock func() time.Time) (Report, error) {
	p, err := Load(planPath)
	if err != nil {
		return Report{}, err
	}
	now := clock().UTC()
	slot := now.Unix() / int64(p.IntervalSeconds)
	if slot < 0 {
		return Report{}, ErrInput
	}
	if metricsFile != "" && filepath.Clean(metricsFile) != filepath.Join(directory, "metrics.prom") {
		return Report{}, ErrInput
	}
	if _, err = os.Lstat(directory); os.IsNotExist(err) {
		if recovery.CreateProtectedDirectory(directory) != nil {
			return Report{}, ErrInput
		}
	}
	if !recovery.ProtectedDirectory(directory) {
		return Report{}, ErrInput
	}
	unlock, err := recovery.LockProtected(filepath.Join(directory, "probe"))
	if err != nil {
		return Report{}, ErrBusy
	}
	defer unlock()
	path := filepath.Join(directory, "state.json")
	s := state{SchemaVersion: "kubeorch.ops-probe-state.v1", PlanID: p.PlanID, PlanSHA256: planHash(p), Slot: slot, Phase: "running", LastReport: interrupted(p, slot, now), Counters: []counter{}, History: []Alert{}}
	for _, component := range components {
		s.Counters = append(s.Counters, counter{Component: component})
	}
	if _, err = os.Lstat(path); err == nil {
		raw, readErr := recovery.ReadProtectedLocal(path, MaxInput)
		if readErr != nil || decode(raw, &s) != nil || !validState(s, p) || slot < s.Slot {
			return Report{}, ErrInput
		}
		if slot == s.Slot {
			if s.Phase == "complete" {
				if metricsFile != "" {
					if err = writeMetrics(metricsFile, path, &s); err != nil {
						return Report{}, err
					}
				}
				return s.LastReport, nil
			}
			return s.LastReport, ErrBusy
		}
		if s.Phase == "running" {
			for i := range s.Counters {
				s.Counters[i].Failures = 0
				s.Counters[i].Successes = 0
			}
		}
	} else if !os.IsNotExist(err) {
		return Report{}, ErrInput
	}
	save := func() error {
		raw, _ := json.Marshal(s)
		if len(raw) > MaxInput || recovery.WriteProtectedAtomic(path, append(raw, '\n')) != nil {
			return ErrInput
		}
		return nil
	}
	s.Slot = slot
	s.Phase = "running"
	s.LastReport = interrupted(p, slot, now)
	if save() != nil {
		return Report{}, ErrInput
	}
	client, err := newHTTPClient(p)
	if err != nil {
		return Report{}, ErrInput
	}
	checks := []Check{}
	for _, component := range components {
		checks = append(checks, probe(ctx, client, p, component))
	}
	report := reportFor(p, slot, clock(), checks)
	if report.GeneratedAt.Unix()/int64(p.IntervalSeconds) != slot {
		report = interrupted(p, slot, now)
	}
	for i, check := range report.Checks {
		c := &s.Counters[i]
		switch check.Status {
		case "available":
			c.Failures = 0
			if c.Successes < p.RecoveryThreshold {
				c.Successes++
			}
			if c.Firing && c.Successes >= p.RecoveryThreshold {
				c.Firing = false
				report.Alerts = append(report.Alerts, Alert{check.Component, "resolved", "OK", report.GeneratedAt})
			}
		case "unavailable":
			c.Successes = 0
			if c.Failures < p.FailureThreshold {
				c.Failures++
			}
			if !c.Firing && c.Failures >= p.FailureThreshold {
				c.Firing = true
				report.Alerts = append(report.Alerts, Alert{check.Component, "firing", check.Code, report.GeneratedAt})
			}
		default:
			c.Failures = 0
			c.Successes = 0
		}
	}
	s.History = append(s.History, report.Alerts...)
	if len(s.History) > 256 {
		s.History = append([]Alert{}, s.History[len(s.History)-256:]...)
	}
	s.LastReport = report
	s.Phase = "complete"
	if !validState(s, p) || save() != nil {
		return Report{}, ErrInput
	}
	if metricsFile != "" {
		if err = writeMetrics(metricsFile, path, &s); err != nil {
			return Report{}, err
		}
	}
	return report, nil
}
func writeMetrics(path, statePath string, s *state) error {
	if _, err := os.Lstat(path); err == nil {
		raw, err := recovery.ReadProtectedLocal(path, 4096)
		if err != nil || s.MetricsSHA256 == "" || hash(raw) != s.MetricsSHA256 {
			return ErrInput
		}
	} else if !os.IsNotExist(err) || s.MetricsSHA256 != "" {
		return ErrInput
	}
	report := s.LastReport
	var out strings.Builder
	out.WriteString("# HELP kubeorch_ops_probe_available Last completed fixed probe result; consult timestamp for freshness.\n# TYPE kubeorch_ops_probe_available gauge\n")
	for _, check := range report.Checks {
		available := 0
		if check.Status == "available" {
			available = 1
		}
		fmt.Fprintf(&out, "kubeorch_ops_probe_available{component=%q} %d\n", check.Component, available)
	}
	fmt.Fprintf(&out, "kubeorch_ops_probe_timestamp_seconds %d\n", report.GeneratedAt.Unix())
	raw := []byte(out.String())
	if recovery.WriteProtectedAtomic(path, raw) != nil {
		return ErrInput
	}
	s.MetricsSHA256 = hash(raw)
	stateRaw, _ := json.Marshal(s)
	if recovery.WriteProtectedAtomic(statePath, append(stateRaw, '\n')) != nil {
		return ErrInput
	}
	return nil
}
