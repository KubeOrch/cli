package opsprobe

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/kubeorch/cli/internal/recovery"
	"io"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var ErrInput = errors.New("the explicit private monitoring plan or state could not be verified")
var ErrBusy = errors.New("this monitoring slot is busy or already interrupted")

const MaxInput = 64 << 10
const ReportSchema = "kubeorch.ops-status.v1"

var idPattern = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
var hashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var versionPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)

type Trust struct {
	CAFile string `json:"caFile"`
}
type Plan struct {
	SchemaVersion        string `json:"schemaVersion"`
	PlanID               string `json:"planId"`
	Profile              string `json:"profile"`
	ReleaseVersion       string `json:"releaseVersion"`
	SignedPayloadSHA256  string `json:"signedPayloadSHA256"`
	HostedContractSHA256 string `json:"hostedContractSHA256"`
	CoreOrigin           string `json:"coreOrigin"`
	UIOrigin             string `json:"uiOrigin"`
	Trust                Trust  `json:"trust"`
	IntervalSeconds      int    `json:"intervalSeconds"`
	TimeoutMs            int    `json:"timeoutMs"`
	FailureThreshold     int    `json:"failureThreshold"`
	RecoveryThreshold    int    `json:"recoveryThreshold"`
}
type Check struct {
	Component     string `json:"component"`
	Status        string `json:"status"`
	Code          string `json:"code"`
	LatencyBucket string `json:"latencyBucket"`
}
type Alert struct {
	Component  string    `json:"component"`
	State      string    `json:"state"`
	Code       string    `json:"code"`
	OccurredAt time.Time `json:"occurredAt"`
}
type Report struct {
	SchemaVersion        string    `json:"schemaVersion"`
	PlanID               string    `json:"planId"`
	PlanSHA256           string    `json:"planSHA256"`
	ReleaseVersion       string    `json:"releaseVersion"`
	SignedPayloadSHA256  string    `json:"signedPayloadSHA256"`
	HostedContractSHA256 string    `json:"hostedContractSHA256"`
	GeneratedAt          time.Time `json:"generatedAt"`
	Slot                 int64     `json:"slot"`
	Overall              string    `json:"overall"`
	Checks               []Check   `json:"checks"`
	Alerts               []Alert   `json:"alerts"`
}
type Validation struct {
	SchemaVersion string `json:"schemaVersion"`
	PlanID        string `json:"planId"`
	PlanSHA256    string `json:"planSHA256"`
	Valid         bool   `json:"valid"`
}

var components = []string{"core_liveness", "core_readiness", "ui_runtime"}

func hash(raw []byte) string    { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }
func planHash(plan Plan) string { raw, _ := json.Marshal(plan); return hash(raw) }
func canonicalOrigin(raw, profile string) bool {
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, "?#%\\\r\n\t ") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Hostname() == "" || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host != u.Hostname() {
		return false
	}
	scheme := "https"
	if profile == "local-loopback-v1" {
		scheme = "http"
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return false
		}
	}
	if u.Scheme != scheme {
		return false
	}
	port := u.Port()
	authority := host
	if strings.Contains(host, ":") {
		authority = "[" + host + "]"
	}
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return false
		}
		if scheme == "http" && n != 80 || scheme == "https" && n != 443 {
			authority += ":" + port
		}
	}
	return raw == scheme+"://"+authority
}
func (p Plan) valid() bool {
	return p.SchemaVersion == "kubeorch.ops-probe.v1" && idPattern.MatchString(p.PlanID) && p.PlanID != "00000000-0000-0000-0000-000000000000" && (p.Profile == "local-loopback-v1" || p.Profile == "https-v1") && len(p.ReleaseVersion) <= 64 && versionPattern.MatchString(p.ReleaseVersion) && hashPattern.MatchString(p.SignedPayloadSHA256) && hashPattern.MatchString(p.HostedContractSHA256) && p.SignedPayloadSHA256 != strings.Repeat("0", 64) && p.HostedContractSHA256 != strings.Repeat("0", 64) && canonicalOrigin(p.CoreOrigin, p.Profile) && canonicalOrigin(p.UIOrigin, p.Profile) && p.CoreOrigin != p.UIOrigin && p.IntervalSeconds >= 60 && p.IntervalSeconds <= 3600 && p.TimeoutMs >= 250 && p.TimeoutMs <= 5000 && p.FailureThreshold >= 1 && p.FailureThreshold <= 10 && p.RecoveryThreshold >= 1 && p.RecoveryThreshold <= 10 && (p.Profile != "local-loopback-v1" || p.Trust.CAFile == "")
}
func Load(path string) (Plan, error) {
	var p Plan
	raw, err := recovery.ReadProtectedLocal(path, MaxInput)
	if err != nil || decode(raw, &p) != nil || !p.valid() {
		return p, ErrInput
	}
	if _, err = newHTTPClient(p); err != nil {
		return p, ErrInput
	}
	return p, nil
}
func Validate(path string) (Validation, error) {
	p, err := Load(path)
	if err != nil {
		return Validation{}, err
	}
	return Validation{SchemaVersion: "kubeorch.ops-probe-validation.v1", PlanID: p.PlanID, PlanSHA256: planHash(p), Valid: true}, nil
}
func decode(raw []byte, out any) error {
	if len(raw) == 0 || len(raw) > MaxInput || !utf8.Valid(raw) {
		return ErrInput
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if !value(d, 0) {
		return ErrInput
	}
	if _, err := d.Token(); err != io.EOF {
		return ErrInput
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		return ErrInput
	}
	canonical, err := json.Marshal(out)
	if err != nil {
		return ErrInput
	}
	var a, b any
	if json.Unmarshal(raw, &a) != nil || json.Unmarshal(canonical, &b) != nil || !keys(a, b) {
		return ErrInput
	}
	return nil
}
func value(d *json.Decoder, depth int) bool {
	if depth > 12 {
		return false
	}
	t, e := d.Token()
	if e != nil || t == nil {
		return false
	}
	v, ok := t.(json.Delim)
	if !ok {
		return true
	}
	if v == '{' {
		seen := map[string]bool{}
		for d.More() {
			k, e := d.Token()
			s, ok := k.(string)
			if e != nil || !ok || seen[s] {
				return false
			}
			seen[s] = true
			if !value(d, depth+1) {
				return false
			}
		}
		end, e := d.Token()
		return e == nil && end == json.Delim('}')
	}
	if v == '[' {
		for d.More() {
			if !value(d, depth+1) {
				return false
			}
		}
		end, e := d.Token()
		return e == nil && end == json.Delim(']')
	}
	return false
}
func keys(a, b any) bool {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, ok := y[k]
			if !ok || !keys(v, w) {
				return false
			}
		}
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i, v := range x {
			if !keys(v, y[i]) {
				return false
			}
		}
	}
	return true
}
