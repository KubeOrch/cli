// Package release authenticates explicitly supplied local compatibility manifests.
package release

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	// MaxManifestBytes bounds the entire untrusted JSON document.
	MaxManifestBytes = 64 << 10
	maxDepth         = 8
	maxArtifacts     = 8
	// MaxArtifactBytes bounds each local binary read.
	MaxArtifactBytes int64 = 512 << 20
	signatureDomain        = "KubeOrch release manifest v1\n"
)

var (
	hexCommit        = regexp.MustCompile(`^[0-9a-f]{40}$`)
	hexDigest        = regexp.MustCompile(`^[0-9a-f]{64}$`)
	componentVersion = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(0|[1-9][0-9]*|[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*)(\.(0|[1-9][0-9]*|[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*))*)?$`)
)

// Manifest v1 pins an explicit release set. Its artifact list is a declared subset,
// not a statement that every component or platform has been published or tested.
type Manifest struct {
	SchemaVersion  int          `json:"schema_version"`
	ReleaseVersion string       `json:"release_version"`
	Repositories   []Repository `json:"repositories"`
	Artifacts      []Artifact   `json:"artifacts"`
}

type Repository struct {
	Repository string `json:"repository"`
	Commit     string `json:"commit"`
	Version    string `json:"version"`
}

type Artifact struct {
	ID         string `json:"id"`
	Repository string `json:"repository"`
	Version    string `json:"version"`
	Kind       string `json:"kind"`
	Platform   string `json:"platform"`
	SHA256     string `json:"sha256"`
	Filename   string `json:"filename,omitempty"`
	Size       int64  `json:"size,omitempty"`
	Reference  string `json:"reference,omitempty"`
}

var repositories = map[string]bool{
	"KubeOrch/core": true, "KubeOrch/ui": true, "KubeOrch/docs": true,
	"KubeOrch/agent": true, "KubeOrch/cli": true, "KubeOrch/community": true,
	"KubeOrch/landing": true, "KubeOrch/.github": true, "KubeOrch/skill": true,
}

type catalogEntry struct{ repository, kind, platform, filename, image string }

var catalog = map[string]catalogEntry{
	"orchcli_darwin_amd64":      {"KubeOrch/cli", "file", "darwin/amd64", "orchcli_darwin_amd64", ""},
	"orchcli_darwin_arm64":      {"KubeOrch/cli", "file", "darwin/arm64", "orchcli_darwin_arm64", ""},
	"orchcli_linux_amd64":       {"KubeOrch/cli", "file", "linux/amd64", "orchcli_linux_amd64", ""},
	"orchcli_linux_arm64":       {"KubeOrch/cli", "file", "linux/arm64", "orchcli_linux_arm64", ""},
	"orchcli_windows_amd64.exe": {"KubeOrch/cli", "file", "windows/amd64", "orchcli_windows_amd64.exe", ""},
	"orchcli_windows_arm64.exe": {"KubeOrch/cli", "file", "windows/arm64", "orchcli_windows_arm64.exe", ""},
	"core_linux_amd64":          {"KubeOrch/core", "image", "linux/amd64", "", "ghcr.io/kubeorch/core"},
	"ui_linux_amd64":            {"KubeOrch/ui", "image", "linux/amd64", "", "ghcr.io/kubeorch/ui"},
}

// Parse rejects ambiguous JSON before decoding any release metadata.
func Parse(data []byte) (*Manifest, error) {
	if len(data) == 0 || len(data) > MaxManifestBytes || !utf8.Valid(data) {
		return nil, errors.New("manifest must be bounded UTF-8 JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	value, err := readValue(d, 0)
	if err != nil {
		return nil, err
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, errors.New("manifest has trailing input")
	}
	root, err := object(value, "schema_version", "release_version", "repositories", "artifacts")
	if err != nil {
		return nil, err
	}
	if root["schema_version"] != json.Number("1") {
		return nil, errors.New("unsupported manifest schema version")
	}
	m := &Manifest{SchemaVersion: 1, ReleaseVersion: str(root["release_version"])}
	if !validVersion(m.ReleaseVersion) {
		return nil, errors.New("invalid release version")
	}
	if err = m.parseRepositories(root["repositories"]); err != nil {
		return nil, err
	}
	if err = m.parseArtifacts(root["artifacts"]); err != nil {
		return nil, err
	}
	return m, nil
}

func readValue(d *json.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errors.New("manifest exceeds JSON depth limit")
	}
	token, err := d.Token()
	if err != nil {
		return nil, errors.New("invalid manifest JSON")
	}
	if token == nil {
		return nil, errors.New("manifest null values are unsupported")
	}
	switch token {
	case json.Delim('{'):
		result := map[string]any{}
		for d.More() {
			keyToken, keyErr := d.Token()
			key, ok := keyToken.(string)
			if keyErr != nil || !ok {
				return nil, errors.New("invalid manifest object key")
			}
			if _, found := result[key]; found {
				return nil, errors.New("duplicate manifest object key")
			}
			value, valueErr := readValue(d, depth+1)
			if valueErr != nil {
				return nil, valueErr
			}
			result[key] = value
		}
		if _, err = d.Token(); err != nil {
			return nil, errors.New("invalid manifest object")
		}
		return result, nil
	case json.Delim('['):
		result := []any{}
		for d.More() {
			value, valueErr := readValue(d, depth+1)
			if valueErr != nil {
				return nil, valueErr
			}
			result = append(result, value)
		}
		if _, err = d.Token(); err != nil {
			return nil, errors.New("invalid manifest array")
		}
		return result, nil
	default:
		return token, nil
	}
}

func object(value any, keys ...string) (map[string]any, error) {
	obj, ok := value.(map[string]any)
	if !ok || len(obj) != len(keys) {
		return nil, errors.New("manifest has missing or unknown fields")
	}
	for _, key := range keys {
		if _, ok = obj[key]; !ok {
			return nil, errors.New("manifest has missing or unknown fields")
		}
	}
	return obj, nil
}

func str(value any) string { result, _ := value.(string); return result }

func validVersion(value string) bool {
	return len(value) <= 64 && componentVersion.MatchString(value)
}

func (m *Manifest) parseRepositories(value any) error {
	items, ok := value.([]any)
	if !ok || len(items) != len(repositories) {
		return errors.New("manifest must pin all nine repositories")
	}
	seen := map[string]bool{}
	for _, item := range items {
		obj, err := object(item, "repository", "commit", "version")
		if err != nil {
			return err
		}
		repo := Repository{str(obj["repository"]), str(obj["commit"]), str(obj["version"])}
		if !repositories[repo.Repository] || seen[repo.Repository] || !hexCommit.MatchString(repo.Commit) ||
			strings.Trim(repo.Commit, "0") == "" || !validVersion(repo.Version) {
			return errors.New("invalid or duplicate repository pin")
		}
		seen[repo.Repository] = true
		m.Repositories = append(m.Repositories, repo)
	}
	sort.Slice(m.Repositories, func(i, j int) bool { return m.Repositories[i].Repository < m.Repositories[j].Repository })
	return nil
}

func (m *Manifest) parseArtifacts(value any) error {
	items, ok := value.([]any)
	if !ok || len(items) < 1 || len(items) > maxArtifacts {
		return errors.New("manifest must declare one to eight catalog artifacts")
	}
	versions := map[string]string{}
	for _, repo := range m.Repositories {
		versions[repo.Repository] = repo.Version
	}
	seen := map[string]bool{}
	for _, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			return errors.New("invalid artifact")
		}
		entry, found := catalog[str(obj["id"])]
		if !found || seen[str(obj["id"])] {
			return errors.New("unsupported or duplicate artifact identity")
		}
		keys := []string{"id", "repository", "version", "kind", "platform", "sha256"}
		if entry.kind == "file" {
			keys = append(keys, "filename", "size")
		} else {
			keys = append(keys, "reference")
		}
		if _, err := object(item, keys...); err != nil {
			return err
		}
		artifact := Artifact{ID: str(obj["id"]), Repository: str(obj["repository"]), Version: str(obj["version"]),
			Kind: str(obj["kind"]), Platform: str(obj["platform"]), SHA256: str(obj["sha256"])}
		if artifact.Repository != entry.repository || artifact.Kind != entry.kind || artifact.Platform != entry.platform ||
			artifact.Version != versions[entry.repository] || !hexDigest.MatchString(artifact.SHA256) || strings.Trim(artifact.SHA256, "0") == "" {
			return errors.New("artifact does not match its pinned catalog repository, version or platform")
		}
		if entry.kind == "file" {
			artifact.Filename = str(obj["filename"])
			number, numberOK := obj["size"].(json.Number)
			if !numberOK {
				return errors.New("artifact size must be a positive integer")
			}
			size, err := number.Int64()
			if err != nil || size < 1 || size > MaxArtifactBytes || artifact.Filename != entry.filename {
				return errors.New("invalid artifact size or filename")
			}
			artifact.Size = size
		} else {
			artifact.Reference = str(obj["reference"])
			if artifact.Reference != fmt.Sprintf("%s:%s@sha256:%s", entry.image, artifact.Version, artifact.SHA256) {
				return errors.New("container image reference must match its version and digest pin")
			}
		}
		seen[artifact.ID] = true
		m.Artifacts = append(m.Artifacts, artifact)
	}
	sort.Slice(m.Artifacts, func(i, j int) bool { return m.Artifacts[i].ID < m.Artifacts[j].ID })
	return nil
}

// Canonical returns the v1 signing bytes for already validated manifest data.
// JSON field order follows the structs, with repository/artifact arrays sorted by
// their exact identities. The domain prefix prevents reuse in other protocols.
func (m *Manifest) Canonical() ([]byte, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return nil, errors.New("cannot canonicalize manifest")
	}
	validated, err := Parse(data)
	if err != nil {
		return nil, err
	}
	data, err = json.Marshal(validated)
	if err != nil {
		return nil, err
	}
	return append([]byte(signatureDomain), data...), nil
}
