# Verify a local compatibility release set

Source builds provide `orchcli release verify` and `orchcli release sign`. This
does not publish a CLI release, change an installer, or configure release trust.
The schema and canonical signing contract live in the organization's
[release directory](https://github.com/KubeOrch/.github/tree/main/release).

Obtain the Ed25519 public key through a separately authenticated maintainer
channel. A public key supplied beside an untrusted manifest is not automatically
trusted. Keep its expected fingerprint outside the download location. The CLI
requires an explicit SPKI PEM public-key file and never imports trust from the
manifest, environment, certificate store, or network.

After obtaining the manifest, detached signature, and declared binary files:

```sh
orchcli release verify \
  --manifest candidate.json \
  --signature candidate.sig \
  --public-key /trusted/location/release-public.pem \
  --expect-release v0.0.5 \
  --artifact orchcli_linux_amd64=./orchcli_linux_amd64
```

Repeat `--artifact ID=LOCAL_PATH` for every declared file artifact. Exact sizes
and SHA-256 hashes must match. Missing/extra/duplicate mappings, one file reused
under multiple identities (including hardlinks), symbolic links, special files,
and UNC/URL paths fail. Explicit regular-file inputs only are supported. No
download, execution, installation or file write occurs during verification.

The JSON success result identifies the release-set version, domain-separated
signed-payload SHA-256, nine repository pins, verified file identities, and
authenticated container image references. Images are authenticated metadata:
the verifier does not fetch registry manifests/layers or claim that an image
exists, runs, or supports additional platforms. The artifact list is an explicit
subset; omitted artifacts and platforms gain no verification or support claim.
`--expect-release` rejects an otherwise valid manifest for a different release.
Key expiry, revocation, anti-rollback policy and publication remain maintainer
responsibilities; there is no automatic update/trust mechanism.

Each file is limited to 512 MiB. JSON is limited to 64 KiB/depth 8 and rejects
unknown/missing/case-aliased/duplicate fields, null values and trailing input.
Keys are limited to 8 KiB and detached signatures to 128 bytes.

## Explicit local signing

With an existing, authorized, unencrypted Ed25519 PKCS8 PEM key:

```sh
orchcli release sign --manifest candidate.json --private-key /private/release-key.pem > candidate.sig
```

PowerShell must write ASCII text rather than its legacy UTF-16 redirection:

```powershell
orchcli release sign --manifest candidate.json --private-key C:\private\release-key.pem |
  Set-Content -LiteralPath candidate.sig -Encoding ascii
```

Signing validates the manifest and emits a single base64 signature line to
stdout. It does not generate a key, verify local artifact contents, publish a
release, or assert compatibility testing. Verify the result and exact files
after signing. Tests generate disposable keys; no production release key is
provided or trusted by this repository.

The existing GitHub/npm/checksum release workflow and embedded Core/UI v0.0.3
AMD64 image defaults remain independent. Producing and publishing a trusted,
tested compatible release set is still an external release gate. Source and
local-fixture verification alone do not close it or establish physical ARM64
acceptance.
