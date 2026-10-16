package cmd

import (
	"bytes"
	"context"
	"crypto/ed25519"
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

	"github.com/kubeorch/cli/internal/release"
)

func TestReleaseCommandsUseExplicitLocalTrust(t *testing.T) {
	dir := t.TempDir()
	manifestPath, signaturePath := filepath.Join(dir, "candidate.json"), filepath.Join(dir, "candidate.sig")
	privatePath, publicPath, binaryPath := filepath.Join(dir, "key.pem"), filepath.Join(dir, "public.pem"), filepath.Join(dir, "binary")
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
	binary := []byte("local candidate")
	digest := sha256.Sum256(binary)
	manifest := release.Manifest{SchemaVersion: 1, ReleaseVersion: "v0.0.5"}
	for _, name := range []string{"core", "ui", "docs", "agent", "cli", "community", "landing", ".github", "skill"} {
		manifest.Repositories = append(manifest.Repositories, release.Repository{Repository: "KubeOrch/" + name, Commit: strings.Repeat("a", 40), Version: "v0.0.5"})
	}
	manifest.Artifacts = []release.Artifact{{ID: "orchcli_windows_amd64.exe", Repository: "KubeOrch/cli", Version: "v0.0.5", Kind: "file",
		Platform: "windows/amd64", SHA256: hex.EncodeToString(digest[:]), Filename: "orchcli_windows_amd64.exe", Size: int64(len(binary))}}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string][]byte{manifestPath: data, binaryPath: binary,
		privatePath: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER}),
		publicPath:  pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER})} {
		if err := os.WriteFile(path, content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var signature bytes.Buffer
	command := newReleaseCommand()
	command.SetOut(&signature)
	command.SetErr(&bytes.Buffer{})
	command.SetArgs([]string{"sign", "--manifest", manifestPath, "--private-key", privatePath})
	if err := command.ExecuteContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(signaturePath, signature.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	command = newReleaseCommand()
	command.SetOut(&output)
	command.SetErr(&bytes.Buffer{})
	args := []string{"verify", "--manifest", manifestPath, "--signature", signaturePath, "--public-key", publicPath,
		"--expect-release", "v0.0.5", "--artifact", "orchcli_windows_amd64.exe=" + binaryPath}
	command.SetArgs(args)
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	var result release.Result
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.RepositoryPins != 9 || len(result.VerifiedFiles) != 1 {
		t.Fatal("command did not verify the declared local file")
	}
	for name, invalid := range map[string][]string{
		"missing trust":                  {"verify", "--manifest", manifestPath, "--signature", signaturePath},
		"duplicate mapping":              append(append([]string{}, args...), "--artifact", "orchcli_windows_amd64.exe="+binaryPath),
		"malformed mapping":              {"verify", "--manifest", manifestPath, "--signature", signaturePath, "--public-key", publicPath, "--artifact", "bad"},
		"unexpected positional argument": append(append([]string{}, args...), "install"),
		"sign requires explicit key":     {"sign", "--manifest", manifestPath},
	} {
		t.Run(name, func(t *testing.T) {
			command := newReleaseCommand()
			var out bytes.Buffer
			command.SetOut(&out)
			command.SetErr(&bytes.Buffer{})
			command.SetArgs(invalid)
			if err := command.Execute(); err == nil || out.Len() != 0 {
				t.Fatal("invalid invocation did not fail without a success result")
			}
		})
	}
}
