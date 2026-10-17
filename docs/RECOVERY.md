# Local cold Mongo/config recovery

The `cold-standalone-volume-v1` profile creates an authenticated private snapshot
of an explicitly selected, clean-stopped official Community Mongo 8.0 instance.
It never stops or starts a service. Replica sets, sharding, managed databases,
Enterprise encrypted storage, online backups and database upgrades are outside
this profile. Copying files requires stopped writes; see the [MongoDB backup
guidance](https://www.mongodb.com/docs/v8.0/core/backups/).

Keep every descriptor, key, configuration file, bundle and target private to the
operator. Unix files require owner-only permissions. Windows files require an
ACL allowing only the current account and SYSTEM. Symbolic links, junctions,
UNC/URL paths, special files and hardlinks are rejected. Use explicit absolute
paths; no current-project/default database or Docker configuration is discovered.

Create a separate cryptographically random **raw 32-byte** backup key in your
protected secret system. It must differ from the Core encryption key. The CLI
does not generate, print, import or rotate keys. Protect this key separately from
the bundle and keep the matching Core JWT/encryption/invite inputs intact.

The source descriptor is strict JSON (placeholder identities below):

```json
{
  "schemaVersion": "kubeorch.recovery-source.v1",
  "profile": "cold-standalone-volume-v1",
  "dockerHost": "unix:///var/run/docker.sock",
  "containerId": "FULL_LOWERCASE_64_HEX_CONTAINER_ID",
  "mongoImageId": "sha256:FULL_LOWERCASE_64_HEX_IMAGE_ID",
  "mongoImageDigest": "sha256:FULL_LOWERCASE_64_HEX_OFFICIAL_MONGO_REPO_DIGEST",
  "mongoVersion": "8.0.29",
  "dataVolume": "explicit-dedicated-data-volume",
  "configVolume": "explicit-dedicated-config-volume",
  "archiveUid": 999,
  "archiveGid": 999,
  "cleanShutdownAttested": true,
  "configFiles": [
    {"name": "core.env", "path": "/private/project/.kubeorch/core.env"},
    {"name": "core-config.yaml", "path": "/private/core/config.yaml"}
  ]
}
```

On Windows select the explicit local endpoint, for example
`npipe:////./pipe/dockerDesktopLinuxEngine`. Obtain actual container/image/volume
identities from your local Docker inspection. The official image digest, image
ID, version and platform must agree. The source must have exited cleanly, use
the default standalone `mongod` command and entrypoint, and mount exactly the
two declared dedicated local volumes at `/data/db` and `/data/configdb`. Shared
mounts, authentication/bootstrap overrides and uncertain shutdowns refuse capture.
`archiveUid`/`archiveGid` must be able to read every source file with all Linux
capabilities dropped. The stock official image normally uses Mongo UID/GID999.

List **all** protected runtime inputs explicitly: Core environment/config,
operator/provider configuration and any TLS/key files needed by your selected
runtime. Files preserve their exact bytes. `core.env` is mandatory and must
contain valid persistent `KUBEORCH_JWT_SECRET`, `KUBEORCH_ENCRYPTION_KEY` and
`KUBEORCH_INVITE_CODE`, with `KUBEORCH_REGENERATE_INVITE_AFTER_SIGNUP=false`.
No secret is inferred from a live process or printed during verification.

```sh
orchcli backup create --source /private/source.json \
  --key-file /private/backup.key --output /private/snapshot.kob
orchcli backup verify --input /private/snapshot.kob --key-file /private/backup.key
```

Helpers use the exact locally available source image with `--pull never`, no
network, a read-only root filesystem, dropped capabilities and uniquely owned
labels. Source mounts are read-only. Source container/config identities are
checked again after capture. A changed source never publishes a bundle.

The bounded512-MiB plaintext payload contains `manifest.json`,
`config/core.env`, explicit `config/NAME` files and `mongo/data.tar.gz` plus
`mongo/config.tar.gz`. The strict `kubeorch.recovery-bundle.v1` manifest binds
backup UUID/time/profile, source container/volumes, exact image digest/ID,
Mongo version/platform and every member's size/SHA256. AES-256-GCM uses an
independently salted HMAC-derived key and authenticated ordered1-MiB chunks,
including an authenticated terminal marker. Truncation, reorder, append,
wrong-key and member tampering fail. Configuration is bounded to32 files,
1MiB per file/16MiB total. Volume archives accept regular files/directories only,
reject unsafe paths/links/devices/set-id modes, and cap expanded data at8GiB.

Prepare a clean target explicitly:

```sh
orchcli restore prepare --input /private/snapshot.kob --key-file /private/backup.key \
  --target /private/new-preview --target-id NEW_NONZERO_CANONICAL_UUID \
  --expect-mongo-image sha256:EXACT_SOURCE_IMAGE_ID \
  --docker-host unix:///var/run/docker.sock
```

All bundle authentication and archive validation completes before target writes.
The target directory must be absent and the generated target volumes must be
fresh. The operation creates labelled volumes, `config/NAME` files and a
protected `recovery-state.json`. It never overwrites a volume, drops a database,
rewrites a Mongo URI or starts a service. A failed preparation retains its state
and owned partial outputs for explicit operator inspection; it never erases them
or silently retries into that target. Safe JSON output identifies the exact new
volume names and target directory, with `servicesStarted:false` in the record.
Every invocation creates a fresh random creation claim. Both volume labels must
match that invocation immediately after creation and again before extraction;
concurrent attempts using the same target ID cannot adopt each other's volumes.

Start the restored runtime separately with explicit isolated endpoints, the same
Mongo image, matching Core/UI artifacts and recovered keys. Prove password login,
current membership/namespace restrictions, credential decryptability, canonical
IDs, audit/history, permanent replay receipts and restart persistence before
using the target. Preserve ambiguous operational claims; copying a backup does
not authorize resuming an unknown outbound action. A signed release manifest
authenticates its declared artifact metadata; it does not prove database format
or key compatibility, successful recovery, production trust or an upgrade path.

Restored volumes use files created by the capability-free root archive helper.
Start the stock official Mongo entrypoint normally so its usual volume ownership
initialization runs before it drops to the Mongo service user. Do not replace it
with a direct unprivileged `mongod` invocation against freshly prepared volumes.

## Explicit one-shot scheduling

An external operator scheduler may invoke `backup schedule run-once`; the CLI
installs no OS task or daemon. The protected schedule file is strict JSON:

```json
{
  "schemaVersion": "kubeorch.backup-schedule.v1",
  "scheduleId": "11111111-2222-4333-8444-555555555555",
  "enabled": false,
  "sourceFile": "/private/source.json",
  "keyFile": "/private/backup.key",
  "outputDirectory": "/private/backups",
  "intervalMinutes": 1440,
  "retainCopies": 7
}
```

```sh
orchcli backup schedule validate --schedule /private/schedule.json
orchcli backup schedule run-once --schedule /private/schedule.json
```

Disabled schedules do no backup work. An explicitly enabled plan uses UTC slots
(60..10080 minutes), an exclusive lock, durable running/completed receipts and
1..32 retained copies. A completed slot never executes twice. An unknown result
blocks later slots until the operator resolves it; time passing never permits
resending. Retention verifies the authenticated backup identity/hash and exact
schedule-owned filename before removing an old bundle. Foreign, modified,
linked or unverified files remain untouched. Source shutdown, deployed scheduling,
off-site retention, monitoring and hosted recovery acceptance remain operator gates.
