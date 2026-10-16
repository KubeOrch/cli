package release

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func candidate(t *testing.T) Manifest {
	t.Helper()
	digest := sha256.Sum256([]byte("local candidate binary"))
	m := Manifest{SchemaVersion: 1, ReleaseVersion: "v1.2.3-beta.1"}
	for repo := range repositories {
		m.Repositories = append(m.Repositories, Repository{repo, strings.Repeat("a", 40), "v0.0.3"})
	}
	m.Artifacts = []Artifact{{ID: "orchcli_linux_amd64", Repository: "KubeOrch/cli", Version: "v0.0.3", Kind: "file",
		Platform: "linux/amd64", SHA256: hex.EncodeToString(digest[:]), Filename: "orchcli_linux_amd64", Size: 22},
		{ID: "core_linux_amd64", Repository: "KubeOrch/core", Version: "v0.0.3", Kind: "image", Platform: "linux/amd64",
			SHA256: strings.Repeat("b", 64), Reference: "ghcr.io/kubeorch/core:v0.0.3@sha256:" + strings.Repeat("b", 64)}}
	return m
}

func encoded(t *testing.T, m Manifest) []byte {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestStrictManifest(t *testing.T) {
	valid := encoded(t, candidate(t))
	if _, err := Parse(valid); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]byte{
		"duplicate root":        bytes.Replace(valid, []byte(`"schema_version":1`), []byte(`"schema_version":1,"schema_version":1`), 1),
		"duplicate escaped key": bytes.Replace(valid, []byte(`"schema_version":1`), []byte(`"schema_version":1,"schema_vers\u0069on":1`), 1),
		"unknown":               bytes.Replace(valid, []byte(`"schema_version":1`), []byte(`"schema_version":1,"key":"x"`), 1),
		"case alias":            bytes.Replace(valid, []byte(`"schema_version"`), []byte(`"Schema_Version"`), 1),
		"null":                  bytes.Replace(valid, []byte(`"schema_version":1`), []byte(`"schema_version":null`), 1),
		"future schema":         bytes.Replace(valid, []byte(`"schema_version":1`), []byte(`"schema_version":2`), 1),
		"noninteger schema":     bytes.Replace(valid, []byte(`"schema_version":1`), []byte(`"schema_version":1.0`), 1),
		"trailing":              append(append([]byte{}, valid...), []byte(` {}`)...),
		"oversize":              bytes.Repeat([]byte(" "), MaxManifestBytes+1),
		"invalid utf8":          append([]byte{0xff}, valid...),
		"deep":                  []byte(strings.Repeat("[", maxDepth+2) + "1" + strings.Repeat("]", maxDepth+2)),
		"nested duplicate":      bytes.Replace(valid, []byte(`"kind":"file"`), []byte(`"kind":"file","kind":"file"`), 1),
		"nested unknown":        bytes.Replace(valid, []byte(`"kind":"file"`), []byte(`"kind":"file","url":"https://invalid.example"`), 1),
		"nested null":           bytes.Replace(valid, []byte(`"filename":"orchcli_linux_amd64"`), []byte(`"filename":null`), 1),
		"fractional size":       bytes.Replace(valid, []byte(`"size":22`), []byte(`"size":22.0`), 1),
		"zero size":             bytes.Replace(valid, []byte(`"size":22`), []byte(`"size":0`), 1),
		"oversize artifact":     bytes.Replace(valid, []byte(`"size":22`), []byte(`"size":536870913`), 1),
		"path traversal":        bytes.Replace(valid, []byte(`"filename":"orchcli_linux_amd64"`), []byte(`"filename":"../orchcli_linux_amd64"`), 1),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(data); err == nil {
				t.Fatal("ambiguous or invalid manifest accepted")
			}
		})
	}
}

func TestCatalogAndIdentityChecks(t *testing.T) {
	cases := map[string]func(*Manifest){
		"missing repository":          func(m *Manifest) { m.Repositories = m.Repositories[1:] },
		"duplicate repository":        func(m *Manifest) { m.Repositories[0] = m.Repositories[1] },
		"unknown repository":          func(m *Manifest) { m.Repositories[0].Repository = "KubeOrch/foreign" },
		"repo case alias":             func(m *Manifest) { m.Repositories[0].Repository = "kubeorch/core" },
		"short commit":                func(m *Manifest) { m.Repositories[0].Commit = "abcdef" },
		"nil commit":                  func(m *Manifest) { m.Repositories[0].Commit = strings.Repeat("0", 40) },
		"uppercase commit":            func(m *Manifest) { m.Repositories[0].Commit = strings.Repeat("A", 40) },
		"unpinned version":            func(m *Manifest) { m.Repositories[0].Version = "latest" },
		"numeric prerelease zeros":    func(m *Manifest) { m.ReleaseVersion = "v1.0.0-01" },
		"no artifacts":                func(m *Manifest) { m.Artifacts = nil },
		"duplicate artifact":          func(m *Manifest) { m.Artifacts = append(m.Artifacts, m.Artifacts[0]) },
		"foreign artifact repo":       func(m *Manifest) { m.Artifacts[0].Repository = "KubeOrch/core" },
		"mismatched artifact version": func(m *Manifest) { m.Artifacts[0].Version = "v0.0.4" },
		"unsupported platform":        func(m *Manifest) { m.Artifacts[1].Platform = "linux/arm64" },
		"unsupported identity":        func(m *Manifest) { m.Artifacts[0].ID = "agent_linux_arm64" },
		"provider kind":               func(m *Manifest) { m.Artifacts[0].Kind = "download" },
		"nil digest":                  func(m *Manifest) { m.Artifacts[0].SHA256 = strings.Repeat("0", 64) },
		"uppercase digest":            func(m *Manifest) { m.Artifacts[0].SHA256 = strings.Repeat("A", 64) },
		"tag only image":              func(m *Manifest) { m.Artifacts[1].Reference = "ghcr.io/kubeorch/core:v0.0.3" },
		"foreign image": func(m *Manifest) {
			m.Artifacts[1].Reference = "ghcr.io/foreign/core:v0.0.3@sha256:" + strings.Repeat("b", 64)
		},
		"inconsistent image digest": func(m *Manifest) {
			m.Artifacts[1].Reference = "ghcr.io/kubeorch/core:v0.0.3@sha256:" + strings.Repeat("c", 64)
		},
		"file as image": func(m *Manifest) { m.Artifacts[0].Reference = "ghcr.io/kubeorch/core" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			m := candidate(t)
			mutate(&m)
			if _, err := Parse(encoded(t, m)); err == nil {
				t.Fatal("invalid catalog or identity accepted")
			}
		})
	}
	for id, entry := range catalog {
		t.Run(id, func(t *testing.T) {
			m := candidate(t)
			artifact := m.Artifacts[0]
			artifact.ID, artifact.Repository, artifact.Platform, artifact.Kind = id, entry.repository, entry.platform, entry.kind
			artifact.Filename = entry.filename
			if entry.kind == "image" {
				artifact.Size = 0
				artifact.Reference = entry.image + ":v0.0.3@sha256:" + artifact.SHA256
			}
			m.Artifacts = []Artifact{artifact}
			if _, err := Parse(encoded(t, m)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCanonicalBytesIgnoreFormattingAndIdentityOrder(t *testing.T) {
	m := candidate(t)
	first, err := m.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	m.Repositories[0], m.Repositories[8] = m.Repositories[8], m.Repositories[0]
	m.Artifacts[0], m.Artifacts[1] = m.Artifacts[1], m.Artifacts[0]
	pretty, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(pretty)
	if err != nil {
		t.Fatal(err)
	}
	second, err := parsed.Canonical()
	if err != nil || !bytes.Equal(first, second) {
		t.Fatal("canonical bytes depend on formatting or identity order")
	}
	if !bytes.HasPrefix(first, []byte(signatureDomain+`{"schema_version":1,`)) {
		t.Fatal("signature domain missing")
	}
	digest := sha256.Sum256(first)
	if hex.EncodeToString(digest[:]) != "6bf8fc3221a3e3100063d3f9621ba4f8e5ce142b91eb5d1f83b6e56339ea4ced" {
		t.Fatal("canonical signing bytes changed from the independently encoded v1 conformance vector")
	}
	m.Repositories[0].Commit = strings.Repeat("c", 40)
	changed, err := m.Canonical()
	if err != nil || bytes.Equal(first, changed) {
		t.Fatal("canonical signature does not bind the complete repository set")
	}
}

type fixture struct {
	dir, manifest, key, public, signature, binary string
	options                                       VerifyOptions
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func signedFixture(t *testing.T) fixture {
	t.Helper()
	f := fixture{dir: t.TempDir()}
	f.manifest, f.key, f.public = filepath.Join(f.dir, "manifest.json"), filepath.Join(f.dir, "private.pem"), filepath.Join(f.dir, "public.pem")
	f.signature, f.binary = filepath.Join(f.dir, "manifest.sig"), filepath.Join(f.dir, "candidate")
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	publicDER, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	write(t, f.key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER}))
	write(t, f.public, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))
	write(t, f.manifest, encoded(t, candidate(t)))
	write(t, f.binary, []byte("local candidate binary"))
	signature, err := Sign(f.manifest, f.key)
	if err != nil {
		t.Fatal(err)
	}
	write(t, f.signature, signature)
	f.options = VerifyOptions{ManifestPath: f.manifest, SignaturePath: f.signature, PublicKeyPath: f.public,
		ExpectedRelease: "v1.2.3-beta.1", Artifacts: map[string]string{"orchcli_linux_amd64": f.binary}}
	return f
}

func TestLocalSignVerify(t *testing.T) {
	f := signedFixture(t)
	result, err := Verify(context.Background(), f.options)
	if err != nil {
		t.Fatal(err)
	}
	if result.RepositoryPins != 9 || len(result.VerifiedFiles) != 1 || len(result.AuthenticatedImageReferences) != 1 {
		t.Fatalf("unexpected positive result: %+v", result)
	}
	if len(result.SignedPayloadSHA256) != 64 {
		t.Fatal("missing signed-payload digest")
	}
}

func TestVerificationFailsClosed(t *testing.T) {
	cases := map[string]func(*testing.T, *fixture){
		"tampered manifest": func(t *testing.T, f *fixture) {
			m := candidate(t)
			m.Repositories[0].Commit = strings.Repeat("c", 40)
			write(t, f.manifest, encoded(t, m))
		},
		"tampered artifact": func(t *testing.T, f *fixture) { write(t, f.binary, []byte("LOCAL candidate binary")) },
		"wrong trusted key": func(t *testing.T, f *fixture) { other := signedFixture(t); f.options.PublicKeyPath = other.public },
		"bad signature":     func(t *testing.T, f *fixture) { write(t, f.signature, []byte(strings.Repeat("A", 86)+"==\n")) },
		"multiline signature": func(t *testing.T, f *fixture) {
			data, _ := os.ReadFile(f.signature)
			write(t, f.signature, append(data, '\n'))
		},
		"wrong expected release": func(t *testing.T, f *fixture) { f.options.ExpectedRelease = "v1.2.4" },
		"missing mapping":        func(t *testing.T, f *fixture) { f.options.Artifacts = nil },
		"extra mapping":          func(t *testing.T, f *fixture) { f.options.Artifacts["extra"] = f.binary },
		"wrong mapping identity": func(t *testing.T, f *fixture) {
			f.options.Artifacts = map[string]string{"orchcli_darwin_amd64": f.binary}
		},
		"nonregular artifact": func(t *testing.T, f *fixture) { f.options.Artifacts["orchcli_linux_amd64"] = f.dir },
		"nonregular manifest": func(t *testing.T, f *fixture) { f.options.ManifestPath = f.dir },
		"oversize key":        func(t *testing.T, f *fixture) { write(t, f.public, bytes.Repeat([]byte("x"), maxKeyBytes+1)) },
		"key contains appended trust": func(t *testing.T, f *fixture) {
			data, _ := os.ReadFile(f.public)
			write(t, f.public, append(data, data...))
		},
		"key prefix ignored": func(t *testing.T, f *fixture) {
			data, _ := os.ReadFile(f.public)
			write(t, f.public, append([]byte("untrusted prefix\n"), data...))
		},
		"private key as public": func(t *testing.T, f *fixture) { f.options.PublicKeyPath = f.key },
	}
	for name, modify := range cases {
		t.Run(name, func(t *testing.T) {
			f := signedFixture(t)
			modify(t, &f)
			if _, err := Verify(context.Background(), f.options); err == nil {
				t.Fatal("unsafe verification succeeded")
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := signedFixture(t)
	if _, err := Verify(ctx, f.options); err == nil {
		t.Fatal("canceled verification succeeded")
	}
}

func TestDistinctIdentitiesCannotReuseLocalFile(t *testing.T) {
	f := signedFixture(t)
	m := candidate(t)
	second := m.Artifacts[0]
	second.ID, second.Filename, second.Platform = "orchcli_darwin_amd64", "orchcli_darwin_amd64", "darwin/amd64"
	m.Artifacts = append(m.Artifacts, second)
	write(t, f.manifest, encoded(t, m))
	signature, err := Sign(f.manifest, f.key)
	if err != nil {
		t.Fatal(err)
	}
	write(t, f.signature, signature)
	f.options.Artifacts[second.ID] = f.binary
	if _, err := Verify(context.Background(), f.options); err == nil {
		t.Fatal("one local binary accepted as two platform artifacts")
	}
	alias := filepath.Join(f.dir, "hardlink")
	if err := os.Link(f.binary, alias); err != nil {
		t.Skip("hardlinks unavailable")
	}
	f.options.Artifacts[second.ID] = alias
	if _, err := Verify(context.Background(), f.options); err == nil {
		t.Fatal("hardlink alias accepted as a distinct artifact")
	}
}

func TestSignRejectsInvalidKeysAndDoesNotWriteFiles(t *testing.T) {
	f := signedFixture(t)
	before, err := os.ReadDir(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Sign(f.manifest, f.public); err == nil {
		t.Fatal("public key accepted for signing")
	}
	write(t, f.key, []byte("invalid private key"))
	if _, err := Sign(f.manifest, f.key); err == nil {
		t.Fatal("invalid private key accepted")
	}
	after, err := os.ReadDir(f.dir)
	if err != nil || len(before) != len(after) {
		t.Fatal("signing modified the local directory")
	}
}

func TestKeyAlgorithmsAndSignatureEncoding(t *testing.T) {
	f := signedFixture(t)
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicDER, err := x509.MarshalPKIXPublicKey(&private.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	write(t, f.public, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))
	write(t, f.key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER}))
	if _, err := Verify(context.Background(), f.options); err == nil {
		t.Fatal("non-Ed25519 trust key accepted")
	}
	if _, err := Sign(f.manifest, f.key); err == nil {
		t.Fatal("non-Ed25519 signing key accepted")
	}
	signature, err := os.ReadFile(f.signature)
	if err != nil {
		t.Fatal(err)
	}
	line := bytes.TrimSuffix(signature, []byte("\n"))
	for name, data := range map[string][]byte{
		"LF":         append(append([]byte{}, line...), '\n'),
		"CRLF":       append(append([]byte{}, line...), '\r', '\n'),
		"no newline": line,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseSignature(data); err != nil {
				t.Fatal(err)
			}
		})
	}
	if _, err := parseSignature(append(append([]byte{}, line...), '\r')); err == nil {
		t.Fatal("bare CR accepted")
	}
	for _, path := range []string{`\\server\share\file`, "//server/share/file", "https://example.invalid/candidate"} {
		if _, err := ReadLocal(path, MaxManifestBytes); err == nil {
			t.Fatal("non-local file path accepted")
		}
	}
	link := filepath.Join(f.dir, "symlink")
	if err := os.Symlink(f.binary, link); err != nil {
		t.Skip("symbolic links unavailable")
	}
	if _, err := ReadLocal(link, MaxManifestBytes); err == nil {
		t.Fatal("symbolic link accepted")
	}
}
