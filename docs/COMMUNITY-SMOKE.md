# Community runtime evidence

The CLI smoke gate exercises a compatibility set through actual `init`, `start`,
`status`, fresh administrator HTTP registration, browser password login, service
health, and `stop --volumes`. The browser must use the configured `/v1/api` base.

## Source candidates and releases

Pull requests validate this CLI's Go tests, npm installer tests, shell installer
fixtures, and script syntax. Runtime validation is an explicit workflow dispatch:

- `candidate`: provide full, remotely reachable Core and UI commit SHAs. The
  workflow builds their images and this CLI on native Linux AMD64 and ARM64 runners.
- `published`: provide a published CLI version and expected digest-pinned Core/UI
  images. The script clears candidate image overrides, so the released CLI must
  embed those exact image defaults. Both image indexes must contain AMD64 and ARM64.

These workflows are reviewable release gates; adding them does not mean a remote
run or release has happened. Local source builds, cross-compilation, and emulation
are recorded separately from published installation and physical ARM64 evidence.

## Local candidate smoke

Build the checked-out source with Go 1.25 or newer. Build Core and UI images from
matching reviewed checkouts, then run from an OS temporary directory outside any
existing OrchCLI project:

```bash
export KUBEORCH_CORE_IMAGE=kubeorch-core:candidate
export KUBEORCH_UI_IMAGE=kubeorch-ui:candidate
export KUBEORCH_SMOKE_MODE=candidate
bash .github/scripts/community-smoke.sh /absolute/path/to/orchcli amd64
```

The smoke script creates its own temporary project and chooses isolated ports,
container names, network, and volumes. Evidence includes image references,
architecture, duration, CLI status, browser URL/status records, and a dashboard
screenshot. Generated administrator credentials stay inside the disposable
fixture and are removed during cleanup. The script stops only its own stack.

## Persistent local installation

`orchcli init` writes `.kubeorch/core.env` once. It holds generated JWT/encryption
keys and a stable invite code for container Core; `init` preserves existing valid
values, and invalid or missing keys in an existing file fail without rotating
credentials. Back up this file with the database. Do not commit or share it.

On Unix, the directory is mode 0700 and the file is 0600. On Windows, the CLI sets
a protected ACL granting access to the current user and SYSTEM. Symbolic links
and junctions in the runtime path are rejected. A nested `init` refuses to rewrite
an ancestor project; change explicitly to that project root to refresh it.

Default ports bind to loopback. Production and hybrid Compose support
`KUBEORCH_CORE_PORT`, `KUBEORCH_UI_PORT`, `KUBEORCH_MONGO_PORT`, image overrides,
container/network/volume name overrides, `KUBEORCH_BROWSER_API_URL`, and
`KUBEORCH_CORS_ALLOWED_ORIGINS`. The default browser base and Core CORS origin
follow the configured ports. Host development servers still need matching
`KUBEORCH_PORT`, `KUBEORCH_MONGO_URI`, `KUBEORCH_CORS_ALLOWED_ORIGINS`,
`NEXT_PUBLIC_API_URL`, and a matching UI command-line port when defaults change.
Detached startup requires Docker Compose v2 with `up --wait --wait-timeout` support
and waits up to 120 seconds for container health before reporting success.

`orchcli stop` preserves database volumes and project credentials.
`orchcli stop --volumes` deletes the project's database volumes. Use the latter
only for disposable smoke data or an intentional database reset.

## Installer validation

The shell installer requires curl 8.4.0+ for HTTPS, response-size and total-transfer
limits; it validates one exact checksum per supported release asset and stages
on the destination filesystem before replacing a previous binary. Its fixture
checks corrupted downloads, malformed/duplicate checksums, path names, failed
transfers, and invalid versions without contacting a published release.

The npm installer validates HTTPS destinations, bounded redirects/deadlines/
metadata/binaries, selected checksums, and safe replacement. Its actual local TLS
fixture proves correct downloads and preserves an existing binary on corrupt,
redirected, oversized, stalled, or interrupted responses. Test TLS keys are
fixture-only and excluded from the npm package.

Physical Apple Silicon Docker runtime and published native/npm installation
remain release evidence gates. An emulated Linux ARM64 runtime does not close
those gates.
