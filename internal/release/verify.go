package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	maxKeyBytes       = 8 << 10
	maxSignatureBytes = 128
)

type VerifyOptions struct {
	ManifestPath    string
	SignaturePath   string
	PublicKeyPath   string
	ExpectedRelease string
	Artifacts       map[string]string
}

type Result struct {
	SchemaVersion                int      `json:"schema_version"`
	ReleaseVersion               string   `json:"release_version"`
	SignedPayloadSHA256          string   `json:"signed_payload_sha256"`
	RepositoryPins               int      `json:"repository_pins"`
	VerifiedFiles                []string `json:"verified_files"`
	AuthenticatedImageReferences []string `json:"authenticated_image_references"`
}

// ReadLocal reads only an explicitly supplied regular file within a fixed bound.
func ReadLocal(path string, limit int64) ([]byte, error) {
	file, err := openLocal(path)
	if err != nil {
		return nil, errors.New("cannot open required local file")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > limit {
		return nil, errors.New("local input must be a nonempty bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("cannot read bounded local file")
	}
	return data, nil
}

func openLocal(path string) (*os.File, error) {
	if path == "" || strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, "//") || strings.Contains(path, "://") {
		return nil, errors.New("an explicit local regular-file path is required")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("local inputs must be regular files; symbolic links and special files are unsupported")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open required local file")
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		_ = file.Close()
		return nil, errors.New("local file changed while opening")
	}
	return file, nil
}

func parsePublicKey(data []byte) (ed25519.PublicKey, error) {
	block, rest := pem.Decode(data)
	if !bytes.HasPrefix(data, []byte("-----BEGIN PUBLIC KEY-----")) || block == nil || block.Type != "PUBLIC KEY" ||
		len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("trusted public key must be one Ed25519 SPKI PEM block")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, errors.New("invalid trusted Ed25519 public key")
	}
	key, ok := parsed.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("trusted public key must use Ed25519")
	}
	return key, nil
}

func parseSignature(data []byte) ([]byte, error) {
	line := data
	if bytes.HasSuffix(line, []byte("\r\n")) {
		line = bytes.TrimSuffix(line, []byte("\r\n"))
	} else if bytes.HasSuffix(line, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\n"))
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(string(line))
	if err != nil || len(decoded) != ed25519.SignatureSize || base64.StdEncoding.EncodeToString(decoded) != string(line) {
		return nil, errors.New("signature must be one canonical base64 Ed25519 signature")
	}
	return decoded, nil
}

// Sign authenticates metadata using an explicit existing PKCS8 Ed25519 private
// key. It neither generates keys nor reads, publishes or executes artifacts.
func Sign(manifestPath, privateKeyPath string) ([]byte, error) {
	data, err := ReadLocal(manifestPath, MaxManifestBytes)
	if err != nil {
		return nil, err
	}
	m, err := Parse(data)
	if err != nil {
		return nil, err
	}
	message, err := m.Canonical()
	if err != nil {
		return nil, err
	}
	keyData, err := ReadLocal(privateKeyPath, maxKeyBytes)
	if err != nil {
		return nil, err
	}
	block, rest := pem.Decode(keyData)
	if !bytes.HasPrefix(keyData, []byte("-----BEGIN PRIVATE KEY-----")) || block == nil || block.Type != "PRIVATE KEY" ||
		len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("private key must be one unencrypted Ed25519 PKCS8 PEM block")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("invalid Ed25519 private key")
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("private key must use Ed25519")
	}
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, message)) + "\n"), nil
}

// Verify authenticates the complete manifest before reading any artifact. Trust
// comes only from PublicKeyPath, never from the manifest or signature themselves.
func Verify(ctx context.Context, options VerifyOptions) (*Result, error) {
	data, err := ReadLocal(options.ManifestPath, MaxManifestBytes)
	if err != nil {
		return nil, err
	}
	m, err := Parse(data)
	if err != nil {
		return nil, err
	}
	if options.ExpectedRelease != "" && options.ExpectedRelease != m.ReleaseVersion {
		return nil, errors.New("manifest does not match the expected release")
	}
	message, err := m.Canonical()
	if err != nil {
		return nil, err
	}
	keyData, err := ReadLocal(options.PublicKeyPath, maxKeyBytes)
	if err != nil {
		return nil, err
	}
	key, err := parsePublicKey(keyData)
	if err != nil {
		return nil, err
	}
	signatureData, err := ReadLocal(options.SignaturePath, maxSignatureBytes)
	if err != nil {
		return nil, err
	}
	signature, err := parseSignature(signatureData)
	if err != nil {
		return nil, err
	}
	if !ed25519.Verify(key, message, signature) {
		return nil, errors.New("manifest signature does not match the trusted public key")
	}
	result := &Result{SchemaVersion: m.SchemaVersion, ReleaseVersion: m.ReleaseVersion,
		RepositoryPins: len(m.Repositories), VerifiedFiles: []string{}, AuthenticatedImageReferences: []string{}}
	digest := sha256.Sum256(message)
	result.SignedPayloadSHA256 = hex.EncodeToString(digest[:])
	if err = verifyArtifacts(ctx, m, options.Artifacts, result); err != nil {
		return nil, err
	}
	return result, nil
}

func verifyArtifacts(ctx context.Context, m *Manifest, paths map[string]string, result *Result) error {
	fileCount := 0
	for _, artifact := range m.Artifacts {
		if artifact.Kind == "file" {
			fileCount++
		}
	}
	if len(paths) != fileCount {
		return errors.New("provide exactly one explicit local path for every declared file artifact")
	}
	seen := []os.FileInfo{}
	for _, artifact := range m.Artifacts {
		if err := ctx.Err(); err != nil {
			return errors.New("release verification canceled")
		}
		if artifact.Kind == "image" {
			result.AuthenticatedImageReferences = append(result.AuthenticatedImageReferences, artifact.Reference)
			continue
		}
		path, found := paths[artifact.ID]
		if !found || path == "" {
			return errors.New("missing declared local file artifact")
		}
		info, err := verifyFile(ctx, path, artifact, seen)
		if err != nil {
			return fmt.Errorf("artifact %s: %w", artifact.ID, err)
		}
		seen = append(seen, info)
		result.VerifiedFiles = append(result.VerifiedFiles, artifact.ID)
	}
	return nil
}

func verifyFile(ctx context.Context, path string, artifact Artifact, seen []os.FileInfo) (os.FileInfo, error) {
	file, err := openLocal(path)
	if err != nil {
		return nil, errors.New("cannot open explicit local artifact")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != artifact.Size {
		return nil, errors.New("artifact must be a regular file of the declared size")
	}
	for _, previous := range seen {
		if os.SameFile(info, previous) {
			return nil, errors.New("distinct artifact identities cannot share the same local file")
		}
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(contextReader{ctx, file}, artifact.Size+1))
	if err != nil || n != artifact.Size || hex.EncodeToString(hash.Sum(nil)) != artifact.SHA256 {
		return nil, errors.New("local artifact checksum or size does not match the signed manifest")
	}
	return info, nil
}

type contextReader struct {
	ctx    context.Context
	source io.Reader
}

func (reader contextReader) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.source.Read(buffer)
}
