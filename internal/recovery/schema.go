package recovery

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const Profile = "cold-standalone-volume-v1"
const MaxBundleBytes int64 = 512 << 20
const MaxConfigBytes int64 = 1 << 20
const MaxConfigTotal int64 = 16 << 20
const MaxDescriptorBytes int64 = 64 << 10

var ErrInvalid = errors.New("recovery input or authenticated snapshot could not be verified")
var ErrDocker = errors.New("the explicit local Docker recovery operation could not be completed")
var ErrTarget = errors.New("recovery requires an absent private target and fresh owned volumes")
var ErrBusy = errors.New("recovery operation is busy or has an unresolved outcome")

var hex64 = regexp.MustCompile(`^[a-f0-9]{64}$`)
var uuidPattern = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
var volumePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
var versionPattern = regexp.MustCompile(`^8\.0\.[0-9]{1,4}$`)

type ConfigFile struct {
	Name string `json:"name"`
	Path string `json:"path"`
}
type Source struct {
	SchemaVersion         string       `json:"schemaVersion"`
	Profile               string       `json:"profile"`
	DockerHost            string       `json:"dockerHost"`
	ContainerID           string       `json:"containerId"`
	MongoImageID          string       `json:"mongoImageId"`
	MongoImageDigest      string       `json:"mongoImageDigest"`
	MongoVersion          string       `json:"mongoVersion"`
	DataVolume            string       `json:"dataVolume"`
	ConfigVolume          string       `json:"configVolume"`
	ArchiveUID            int          `json:"archiveUid"`
	ArchiveGID            int          `json:"archiveGid"`
	CleanShutdownAttested bool         `json:"cleanShutdownAttested"`
	ConfigFiles           []ConfigFile `json:"configFiles"`
}
type Member struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}
type Manifest struct {
	SchemaVersion     string    `json:"schemaVersion"`
	Profile           string    `json:"profile"`
	BackupID          string    `json:"backupId"`
	CreatedAt         time.Time `json:"createdAt"`
	SourceContainerID string    `json:"sourceContainerId"`
	MongoImageID      string    `json:"mongoImageId"`
	MongoImageDigest  string    `json:"mongoImageDigest"`
	MongoVersion      string    `json:"mongoVersion"`
	Platform          string    `json:"platform"`
	DataVolume        string    `json:"dataVolume"`
	ConfigVolume      string    `json:"configVolume"`
	Members           []Member  `json:"members"`
}
type Result struct {
	SchemaVersion   string `json:"schemaVersion"`
	BackupID        string `json:"backupId"`
	Profile         string `json:"profile"`
	MongoImageID    string `json:"mongoImageId"`
	MongoVersion    string `json:"mongoVersion"`
	Platform        string `json:"platform"`
	ConfigFiles     int    `json:"configFiles"`
	BundleSHA256    string `json:"bundleSha256,omitempty"`
	TargetID        string `json:"targetId,omitempty"`
	TargetDirectory string `json:"targetDirectory,omitempty"`
	DataVolume      string `json:"dataVolume,omitempty"`
	ConfigVolume    string `json:"configVolume,omitempty"`
	State           string `json:"state"`
}

func validUUID(v string) bool {
	return uuidPattern.MatchString(v) && v != "00000000-0000-0000-0000-000000000000"
}
func validImage(v string) bool {
	return strings.HasPrefix(v, "sha256:") && hex64.MatchString(strings.TrimPrefix(v, "sha256:")) && strings.TrimPrefix(v, "sha256:") != strings.Repeat("0", 64)
}
func digest(v []byte) string { sum := sha256.Sum256(v); return hex.EncodeToString(sum[:]) }
func (s Source) Valid() bool {
	if s.SchemaVersion != "kubeorch.recovery-source.v1" || s.Profile != Profile || !validDockerHost(s.DockerHost) || !hex64.MatchString(s.ContainerID) || !validImage(s.MongoImageID) || !validImage(s.MongoImageDigest) || !versionPattern.MatchString(s.MongoVersion) || !volumePattern.MatchString(s.DataVolume) || !volumePattern.MatchString(s.ConfigVolume) || s.DataVolume == s.ConfigVolume || s.ArchiveUID < 0 || s.ArchiveUID > 65535 || s.ArchiveGID < 0 || s.ArchiveGID > 65535 || !s.CleanShutdownAttested || len(s.ConfigFiles) < 1 || len(s.ConfigFiles) > 32 {
		return false
	}
	seen := map[string]bool{}
	core := false
	for _, f := range s.ConfigFiles {
		if !namePattern.MatchString(f.Name) || seen[strings.ToLower(f.Name)] || f.Name == "manifest.json" || strings.Contains(f.Name, "..") || !absoluteLocal(f.Path) {
			return false
		}
		seen[strings.ToLower(f.Name)] = true
		core = core || f.Name == "core.env"
	}
	return core
}
func (m Manifest) Valid() bool {
	if m.SchemaVersion != "kubeorch.recovery-bundle.v1" || m.Profile != Profile || !validUUID(m.BackupID) || m.CreatedAt.IsZero() || m.CreatedAt.After(time.Now().Add(time.Minute)) || !hex64.MatchString(m.SourceContainerID) || !validImage(m.MongoImageID) || !validImage(m.MongoImageDigest) || !versionPattern.MatchString(m.MongoVersion) || (m.Platform != "linux/amd64" && m.Platform != "linux/arm64") || !volumePattern.MatchString(m.DataVolume) || !volumePattern.MatchString(m.ConfigVolume) || m.DataVolume == m.ConfigVolume || len(m.Members) < 3 || len(m.Members) > 34 {
		return false
	}
	seen := map[string]bool{}
	var total int64
	var configTotal int64
	for _, f := range m.Members {
		if seen[f.Name] || f.Bytes < 0 || f.Bytes > MaxBundleBytes || !hex64.MatchString(f.SHA256) {
			return false
		}
		seen[f.Name] = true
		total += f.Bytes
		if total > MaxBundleBytes {
			return false
		}
		if f.Name != "mongo/data.tar.gz" && f.Name != "mongo/config.tar.gz" {
			configTotal += f.Bytes
			if configTotal > MaxConfigTotal {
				return false
			}
			if !strings.HasPrefix(f.Name, "config/") || !namePattern.MatchString(strings.TrimPrefix(f.Name, "config/")) || strings.Contains(f.Name, "..") || f.Bytes > MaxConfigBytes {
				return false
			}
		}
	}
	return seen["config/core.env"] && seen["mongo/data.tar.gz"] && seen["mongo/config.tar.gz"]
}
func strictDecode(raw []byte, out any) error {
	if len(raw) == 0 || int64(len(raw)) > MaxDescriptorBytes || !utf8.Valid(raw) {
		return ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if !jsonValue(d, 0) {
		return ErrInvalid
	}
	if _, err := d.Token(); err != io.EOF {
		return ErrInvalid
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		return ErrInvalid
	}
	canonical, err := json.Marshal(out)
	if err != nil {
		return ErrInvalid
	}
	var supplied, expected any
	if json.Unmarshal(raw, &supplied) != nil || json.Unmarshal(canonical, &expected) != nil || !sameKeys(supplied, expected) {
		return ErrInvalid
	}
	return nil
}
func sameKeys(a, b any) bool {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, ok := y[k]
			if !ok || !sameKeys(v, w) {
				return false
			}
		}
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i, v := range x {
			if !sameKeys(v, y[i]) {
				return false
			}
		}
	}
	return true
}
func jsonValue(d *json.Decoder, depth int) bool {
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
			if !jsonValue(d, depth+1) {
				return false
			}
		}
		end, e := d.Token()
		return e == nil && end == json.Delim('}')
	}
	if v == '[' {
		for d.More() {
			if !jsonValue(d, depth+1) {
				return false
			}
		}
		end, e := d.Token()
		return e == nil && end == json.Delim(']')
	}
	return false
}
func coreEnvironment(content []byte) (map[string]string, bool) {
	if len(content) > 64<<10 || !utf8.Valid(content) {
		return nil, false
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			return nil, false
		}
		if _, found := values[key]; found {
			return nil, false
		}
		values[key] = value
	}
	for _, key := range []string{"KUBEORCH_JWT_SECRET", "KUBEORCH_ENCRYPTION_KEY", "KUBEORCH_INVITE_CODE"} {
		value := values[key]
		decoded, err := hex.DecodeString(value)
		if err != nil || len(decoded) != 32 || strings.Count(value, value[:1]) == len(value) {
			return nil, false
		}
	}
	return values, values["KUBEORCH_REGENERATE_INVITE_AFTER_SIGNUP"] == "false"
}
func ValidCoreEnvironment(content string) bool { _, ok := coreEnvironment([]byte(content)); return ok }
