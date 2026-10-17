# Fixed local operating probes

`orchcli ops probe` performs three finite, unauthenticated checks against exact
operator-selected Core/UI origins. It records local operating evidence and alert
transitions. It installs no daemon, OS task, webhook, email or external delivery.
Use a separately authorized operator scheduler to invoke the one-shot command.
This source feature does not establish hosted monitoring, error-tracker custody,
staffed on-call support, customer health or production alert delivery.

Keep the plan, state and optional metrics textfile private. Files must be regular,
single-link, absolute local paths with owner-only access (Windows current account
and SYSTEM). Symbolic links, junctions, UNC/URL file inputs and special files fail.
Use a new state directory for a changed plan. No project, Docker, database, token,
browser session, existing user configuration or endpoint is auto-discovered.

The plan is closed JSON; every field is required:

```json
{
  "schemaVersion": "kubeorch.ops-probe.v1",
  "planId": "11111111-2222-4333-8444-555555555555",
  "profile": "local-loopback-v1",
  "releaseVersion": "v0.0.1-local",
  "signedPayloadSHA256": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "hostedContractSHA256": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
  "coreOrigin": "http://localhost:3000",
  "uiOrigin": "http://localhost:3001",
  "trust": {"caFile": ""},
  "intervalSeconds": 60,
  "timeoutMs": 2000,
  "failureThreshold": 2,
  "recoveryThreshold": 2
}
```

Use actual externally verified release/hosted-contract identities, not the example
hashes. The probe retains these operator-provided pins; it does not authenticate a
release manifest or establish which artifact is serving an endpoint. The offline
Cloud operator report independently verifies the release set and binds this report
to its expected plan hash. Obtain that hash through `ops probe validate`; it is
SHA256 of the complete validated plan encoded as compact canonical struct JSON.

`https-v1` requires canonical HTTPS origins. Normal system certificate trust applies
when `trust.caFile` is empty; an explicit private CA PEM file supplies the complete
custom trust pool. Certificate/hostname verification cannot be disabled. The
`local-loopback-v1` exception accepts HTTP only for literal loopback or localhost
and requires an empty CA setting. Origins must have no paths, credentials, query,
fragment, whitespace, default-port spelling or noncanonical casing. Core and UI
must be distinct. No arbitrary path, headers, credentials, provider or command
override exists. Proxies and redirects are disabled, including environment proxies.

```sh
orchcli ops probe validate --plan /private/probe.json
orchcli ops probe --plan /private/probe.json --state /private/new-probe-state
orchcli ops probe --plan /private/probe.json --state /private/new-probe-state \
  --metrics-file /private/new-probe-state/metrics.prom
```

The exact checks are GET `CORE/v1/`, GET `CORE/v1/ready` and GET
`UI/runtime-config.js`, each with a250..5000ms deadline and4KiB body cap. Core
liveness must return its closed success JSON; readiness must return
`{"status":"ready"}`. The UI script must be exactly the supported runtime-config
wrapper containing only `apiUrl:CORE/v1/api`; it is parsed without JavaScript
evaluation. Unknown/duplicate/null/case-aliased/trailing JSON or wrong URLs fail.
Response bodies, transport errors, URLs, tokens and customer identities are never
copied into status/error output. A dependency outage remains unavailable even if
process liveness stays available.

The result `kubeorch.ops-status.v1` has exactly these fields:

```text
schemaVersion, planId, planSHA256, releaseVersion, signedPayloadSHA256,
hostedContractSHA256, generatedAt, slot, overall, checks, alerts
```

`generatedAt` is UTC RFC3339Nano; `slot=floor(UnixSeconds/intervalSeconds)` with an
interval60..3600s. `checks` contains exactly `core_liveness`, `core_readiness` and
`ui_runtime`, in that order. Each has only `component`, `status`, `code` and
`latencyBucket`. Status is available/unavailable/unknown. Codes are OK,
HTTP_REJECTED, UNREACHABLE, TIMEOUT, TLS_REJECTED, INVALID_RESPONSE or INTERRUPTED.
Available requires OK; unknown requires INTERRUPTED and latency not_measured.
Other checks use measured lt10ms/lt100ms/lt1s/lt5s/gte5s buckets. Overall is unknown
if any check is unknown; available if all three are available; unavailable if Core
liveness or UI runtime is unavailable; otherwise degraded for readiness failure.

An exclusive private lock and durable running/completed slot receipt prevent
concurrent or duplicate work. A repeated completed slot returns its original
timestamped report, not a new health claim. An interrupted same slot refuses a
new attempt. Later explicit slots can issue safe GETs again; interruption clears
consecutive thresholds and cannot resolve an existing alert. Missing/corrupt state,
changed plans, clock rollback and untrusted file replacements fail closed.

Thresholds1..10 count consecutive unavailable/available samples per component.
`alerts` contains at most three **new local transitions** for the current run,
not a list of every active alert. Each has only component, state firing/resolved,
fixed code and occurredAt equal to generatedAt. Private state retains a bounded
256-transition ring and current counters. There is no outside notification send.

The optional metrics file is exactly `STATE/metrics.prom`. It reports fixed
`kubeorch_ops_probe_available{component=...}` and
`kubeorch_ops_probe_timestamp_seconds` gauges. Consumers must enforce freshness
from the timestamp; a stale1 value is not current health. The tool replaces only
its own recorded file hash and refuses arbitrary/modified/hardlinked files.
State and metrics are independent atomic writes; a failed metrics/state commit
is an error, and the tool never silently adopts changed bytes.

Core's operating HTTP metrics use nine known methods plus OTHER, registered route
templates plus unknown, bounded statuses and fixed duration buckets. Its new
request records contain fixed event/method/route/status/outcome, a server UUID and
duration bucket; raw paths/query/header/body/customer IDs are excluded. The safe
recovery helper discards raw Gin request/panic diagnostics while preserving500
accounting and in-flight cleanup. Separate security/audit and legacy provider logs
retain their own contract; this feature makes no blanket claim that every existing
log producer is sanitized or that an external error tracker has been deployed.
