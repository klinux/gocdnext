---
title: Environment variables
description: Every GOCDNEXT_* env var the server reads on boot, organised by surface.
---

This page catalogs every `GOCDNEXT_*` env var consumed by the
server's [config loader](https://github.com/klinux/gocdnext/blob/main/server/internal/config/config.go).
The Helm chart exposes most of these via the `values.yaml` blocks
that map 1:1 — see [Helm install](/gocdnext/docs/install/helm/)
for the value-side names.

## Core

| Var | Default | Notes |
|---|---|---|
| `GOCDNEXT_DATABASE_URL` | (required) | Postgres DSN. Wired via Helm secret. |
| `GOCDNEXT_HTTP_ADDR` | `:8153` | HTTP listen address |
| `GOCDNEXT_GRPC_ADDR` | `:8154` | gRPC listen address (agent stream) |
| `GOCDNEXT_PUBLIC_BASE` | empty | Externally-reachable base URL. Required for OAuth callbacks + webhook URLs. |
| `GOCDNEXT_LOG_LEVEL` | `info` | `debug \| info \| warn \| error` |
| `GOCDNEXT_WEBHOOK_TOKEN` | empty | Pre-shared token for the legacy `/webhook?token=…` endpoint |
| `GOCDNEXT_WEBHOOK_PUBLIC_URL` | empty | Override for the URL handed to GitHub when registering a repo webhook. Defaults to `GOCDNEXT_PUBLIC_BASE`. |
| `GOCDNEXT_AGENT_REGISTRATION_TOKEN` | empty | Shared fleet token that lets an unknown agent name auto-register on first contact. Empty requires pre-provisioning every agent. |

## Secrets backend

| Var | Default | Notes |
|---|---|---|
| `GOCDNEXT_SECRET_KEY` | (required) | AES-256-GCM key (64 hex chars) for project-secret encryption. |
| `GOCDNEXT_SECRET_BACKEND` | `db` | `db \| kubernetes` |
| `GOCDNEXT_SECRET_K8S_NAMESPACE` | release ns | Namespace for K8s-backed secrets |
| `GOCDNEXT_SECRET_K8S_NAME_TEMPLATE` | `gocdnext-secrets-{slug}` | Secret name template; `{slug}` = project slug |

## Artifacts

| Var | Default | Notes |
|---|---|---|
| `GOCDNEXT_ARTIFACTS_BACKEND` | `filesystem` | `filesystem \| s3 \| gcs` |
| `GOCDNEXT_ARTIFACTS_FS_ROOT` | `/var/lib/gocdnext/artifacts` | Filesystem backend storage root |
| `GOCDNEXT_ARTIFACTS_PUBLIC_BASE` | = public_base | Base URL artefacts are downloaded from |
| `GOCDNEXT_ARTIFACTS_SIGN_KEY` | (required) | HMAC key for signed download URLs |
| `GOCDNEXT_ARTIFACTS_KEEP_LAST` | `30` | Keep N most recent runs per pipeline; 0 disables |
| `GOCDNEXT_ARTIFACTS_PROJECT_QUOTA_BYTES` | `107374182400` | Per-project soft cap (100 GiB). 0 disables. |
| `GOCDNEXT_ARTIFACTS_GLOBAL_QUOTA_BYTES` | `0` | Global hard cap. 0 = disabled. |
| `GOCDNEXT_ARTIFACTS_MAX_BODY_MB` | `2048` | Per-request body cap on uploads |
| `GOCDNEXT_ARTIFACT_WRITE_ONCE` | `false` | Sign artifact PUT URLs create-only so a reused/leaked signed URL can't overwrite a confirmed artifact. Opt-in: requires a backend that supports conditional writes (AWS S3, modern MinIO, GCS). No effect on caches (which overwrite by design) or the filesystem backend (already write-once). Enable only after the whole agent fleet is upgraded — see the note below. |
| `GOCDNEXT_ARTIFACTS_S3_BUCKET` | empty | S3 bucket name (when backend=s3) |
| `GOCDNEXT_ARTIFACTS_S3_REGION` | `us-east-1` | |
| `GOCDNEXT_ARTIFACTS_S3_ENDPOINT` | empty | Custom S3-compatible endpoint (MinIO, R2, etc.) |
| `GOCDNEXT_ARTIFACTS_S3_USE_PATH_STYLE` | `false` | `true` for MinIO and most S3-compatibles |
| `GOCDNEXT_ARTIFACTS_S3_ENSURE_BUCKET` | `false` | Auto-create the bucket on boot |
| `GOCDNEXT_ARTIFACTS_S3_ACCESS_KEY` | empty | Plumbed via Helm secret |
| `GOCDNEXT_ARTIFACTS_S3_SECRET_KEY` | empty | Plumbed via Helm secret |
| `GOCDNEXT_ARTIFACTS_GCS_BUCKET` | empty | GCS bucket (when backend=gcs) |
| `GOCDNEXT_ARTIFACTS_GCS_PROJECT_ID` | empty | Required for ensure_bucket |
| `GOCDNEXT_ARTIFACTS_GCS_ENSURE_BUCKET` | `false` | |
| `GOCDNEXT_ARTIFACTS_GCS_CREDENTIALS_FILE` | empty | Service-account JSON path |
| `GOCDNEXT_ARTIFACTS_GCS_CREDENTIALS_JSON` | empty | Service-account JSON content (alternative to file) |

:::caution[Enabling `GOCDNEXT_ARTIFACT_WRITE_ONCE`]
Write-once signs each artifact upload with a "must not already exist"
precondition (`If-None-Match: *` on S3, `x-goog-if-generation-match: 0` on GCS).
The server returns the required header on the upload ticket and the agent echoes
it, so **upgrade the whole agent fleet before turning the flag on** — an older
agent that doesn't send the header would fail every upload with a signature
mismatch. Roll it out in a canary environment first and flip it back off (config
only, no redeploy) if your object store doesn't support conditional writes.
:::

## Cache (per-job content cache, not log archive)

| Var | Default | Notes |
|---|---|---|
| `GOCDNEXT_CACHE_TTL_DAYS` | `30` | Inactivity window before eviction |
| `GOCDNEXT_CACHE_PROJECT_QUOTA_BYTES` | `0` | Per-project cap (disabled by default) |
| `GOCDNEXT_CACHE_GLOBAL_QUOTA_BYTES` | `0` | Global cap (disabled by default) |

## Approvals

| Var | Default | Notes |
|---|---|---|
| `GOCDNEXT_APPROVAL_DEFAULT_TIMEOUT` | `168h` | How long an approval gate may sit unanswered before its run is **canceled** (not failed). Applies to every gate that doesn't set its own `timeout:` in YAML. Go duration, no `d` unit (`168h` = 7 days); clamped to `[1m, 2160h]`. `never` / `off` / `0` disables the fleet-wide window — per-gate `timeout:` still applies. A typo aborts boot. |
| `GOCDNEXT_APPROVER_GROUPS_URL` | — | External approver-group source ([ADR-0002](https://github.com/klinux/gocdnext/blob/main/adr/0002-approval-identity-and-group-resolution.md)). When set, `approver_groups:` membership is also resolved against this endpoint at vote time (`GET <url>?provider=&subject=`, answer `{"groups":[...]}`, `404` = none). Fails closed: an error refuses the vote with `503`. https only (http to loopback). See [Approvals](/concepts/approvals/). |
| `GOCDNEXT_APPROVER_GROUPS_TOKEN` | — | Bearer token for the endpoint above. Required when the URL is set; boot aborts without it. |
| `GOCDNEXT_APPROVER_GROUPS_TIMEOUT` | `2s` | Per-lookup bound, Go duration within `[100ms, 30s]`. Out of range aborts boot. |

## Logs

| Var | Default | Notes |
|---|---|---|
| `GOCDNEXT_LOG_RETENTION` | empty | Drop log_lines partitions older than this duration. Empty = no drop. Format: Go duration (`720h`, `30d`). |
| `GOCDNEXT_LOG_MONTHS_AHEAD` | `3` | Months of partitions stocked ahead of "now" |
| `GOCDNEXT_LOG_ARCHIVE` | `auto` | `auto \| on \| off`. `auto` = on iff artefact backend wired. |
| `GOCDNEXT_LOG_ARCHIVE_CACHE_BYTES` | `268435456` | LRU cache for decoded archives. 0 = disabled. (256 MiB) |
| `GOCDNEXT_LOG_BUFFER_MAX_LINES` | `4096` | Per-agent-stream log batcher buffer, line-count bound. Clamped to `[batch(100), 65536]`. Raise if `gocdnext_log_lines_dropped_total{reason="backpressure"}` climbs. |
| `GOCDNEXT_LOG_BUFFER_MAX_BYTES` | `16777216` | Same buffer, retained-bytes bound (16 MiB). Clamped to `[1 MiB, 512 MiB]`. Caps heap under fat log lines (scanner cap is 1 MiB/line); watch `reason="bytes_full"`. |

## Authentication

| Var | Default | Notes |
|---|---|---|
| `GOCDNEXT_AUTH_ENABLED` | `false` | Master switch. `false` keeps every route open. |
| `GOCDNEXT_AUTH_ADMIN_EMAILS` | empty | Comma-separated list. First-login users on this list become admin. |
| `GOCDNEXT_AUTH_ALLOWED_DOMAINS` | empty | Comma-separated. Logins from other domains are rejected. |
| `GOCDNEXT_AUTH_GITHUB_CLIENT_ID` | empty | OAuth app client id |
| `GOCDNEXT_AUTH_GITHUB_CLIENT_SECRET` | empty | Wired via Helm secret |
| `GOCDNEXT_AUTH_GITHUB_API_BASE` | empty | Override for GitHub Enterprise (`https://github.example.com/api/v3`) |
| `GOCDNEXT_AUTH_GOOGLE_CLIENT_ID` | empty | |
| `GOCDNEXT_AUTH_GOOGLE_CLIENT_SECRET` | empty | |
| `GOCDNEXT_AUTH_GOOGLE_ISSUER` | `https://accounts.google.com` | OIDC issuer URL |
| `GOCDNEXT_AUTH_KEYCLOAK_CLIENT_ID` | empty | |
| `GOCDNEXT_AUTH_KEYCLOAK_CLIENT_SECRET` | empty | |
| `GOCDNEXT_AUTH_KEYCLOAK_ISSUER` | empty | `https://kc.example.com/realms/<name>` |
| `GOCDNEXT_AUTH_OIDC_CLIENT_ID` | empty | Generic OIDC fallback |
| `GOCDNEXT_AUTH_OIDC_CLIENT_SECRET` | empty | |
| `GOCDNEXT_AUTH_OIDC_ISSUER` | empty | `https://idp.example.com` |
| `GOCDNEXT_AUTH_OIDC_NAME` | empty | Display name on the login button |

## GitHub App (for higher rate limits + Checks API)

| Var | Default | Notes |
|---|---|---|
| `GOCDNEXT_GITHUB_APP_ID` | empty | App ID |
| `GOCDNEXT_GITHUB_APP_PRIVATE_KEY` | empty | Inline PEM (alternative to file) |
| `GOCDNEXT_GITHUB_APP_PRIVATE_KEY_FILE` | empty | PEM file path; mounted from a Helm secret |
| `GOCDNEXT_GITHUB_APP_API_BASE` | `https://api.github.com` | Override for GHE |

## Plugin catalog

| Var | Default | Notes |
|---|---|---|
| `GOCDNEXT_PLUGIN_CATALOG_DIR` | `/etc/gocdnext/plugins` (set in Dockerfile) | Colon-separated path list. The chart appends `/etc/gocdnext/extra-plugins` when `extraPlugins:` is non-empty. |

## Runner profiles

| Var | Default | Notes |
|---|---|---|
| `GOCDNEXT_RUNNER_PROFILES_FILE` | empty | YAML the chart mounts via ConfigMap; server upserts entries on boot |

## Agent (separate binary, not server)

The agent's binary reads its own env. Most operators set these via
the chart's `agent:` values block.

| Var | Default | Notes |
|---|---|---|
| `GOCDNEXT_SERVER_ADDR` | (required) | gRPC endpoint (`server.example.com:8154`) |
| `GOCDNEXT_AGENT_NAME` | (required) | Unique per agent — must match a registered name on the server |
| `GOCDNEXT_AGENT_TOKEN` | (required) | Pre-provisioned auth token |
| `GOCDNEXT_AGENT_TAGS` | empty | Comma-separated. Used to route jobs (`agent.tags:` in YAML). |
| `GOCDNEXT_AGENT_CAPACITY` | `1` | Max concurrent jobs |
| `GOCDNEXT_AGENT_ENGINE` | `shell` | `docker \| kubernetes \| shell`. The Helm chart explicitly overrides this to `kubernetes` by default. |
| `GOCDNEXT_WORKSPACE_ROOT` | empty | Checkout root. Empty uses the agent's temporary-directory default; native macOS installs set a persistent absolute path. |
| `GOCDNEXT_DOCKER_SOCKET` | `/var/run/docker.sock` | (engine=docker) |
| `GOCDNEXT_DOCKER_PULL_POLICY` | empty | `always \| missing \| never`. Empty = docker default (`missing`). |
| `GOCDNEXT_DOCKER_STRICT` | `false` | Reject `image:` references not in the plugin catalog |
| `GOCDNEXT_DOCKER_EXTRA_ARGS` | empty | Extra args appended to every `docker run` (`--init`, etc.) |
| `GOCDNEXT_K8S_NAMESPACE` | empty | (engine=kubernetes) Namespace where job Pods spawn |
| `GOCDNEXT_K8S_INSTANCE` | empty | (engine=kubernetes) Value of the `app.kubernetes.io/instance` label on job and service Pods. The chart sets it to the release name, and its job egress policies select on it. |
| `GOCDNEXT_K8S_EGRESS_PROXY` | empty | (engine=kubernetes) `http://host:port` of the proxy handed to job pods. No credentials: every job can read it. The chart sets it when `agent.egressProxy.enabled`. |
| `GOCDNEXT_K8S_EGRESS_NO_PROXY` | empty | (engine=kubernetes) Comma-separated hosts job pods reach directly, in `NO_PROXY` syntax. CIDRs are not passed on to JVM tools, which can't express them. |
| `GOCDNEXT_K8S_KUBECONFIG` | empty | Path to kubeconfig; empty = in-cluster service account |
| `GOCDNEXT_K8S_WORKSPACE_MODE` | `isolated` | `isolated` (per-job ephemeral PVC, default since v0.5.0) or `shared` (legacy RWM PVC owned by the agent StatefulSet). See [Kubernetes runtime](/gocdnext/docs/concepts/kubernetes-runtime/). |
| `GOCDNEXT_K8S_WORKSPACE_PATH` | empty | (mode=shared) Mount path the agent + spawned job pods agree on. Required when mode=shared; ignored in isolated. |
| `GOCDNEXT_K8S_WORKSPACE_PVC` | empty | (mode=shared) PVC name the agent + jobs share. Set by the chart to the StatefulSet's volumeClaimTemplate. |
| `GOCDNEXT_K8S_WORKSPACE_STORAGE_CLASS` | empty | (mode=isolated) Storage class for the per-job ephemeral PVC. Empty = cluster default. |
| `GOCDNEXT_K8S_WORKSPACE_SIZE` | `20Gi` | (mode=isolated) Resource request for the ephemeral PVC. |
| `GOCDNEXT_K8S_AGENT_IMAGE` | empty | (mode=isolated, required) The agent image reference used by the `prep` init container — it re-execs itself inside the pod to clone materials. Wire to the same image you deploy the agent from. |

## Egress proxy (`gocdnext-agent egress-proxy`)

A forward proxy that only connects to the hosts you list. It ships in the agent
image and runs as its own pod. On its own it restricts nothing, because a script
can ignore proxy settings: a NetworkPolicy has to make it the job pods' only way
out, and only job pods should be able to reach it.

| Var | Default | Notes |
|---|---|---|
| `GOCDNEXT_EGRESS_ALLOW` | empty | Entries separated by commas or newlines: `host`, `host:port`, `*.example.com`, `*.example.com:8443`. The port defaults to 443. A wildcard covers all subdomains but not the domain itself. A malformed entry stops the proxy from starting. |
| `GOCDNEXT_EGRESS_MODE` | `enforce` | `enforce` refuses unlisted hosts with a 403. `observe` lets them through and logs them as `would_deny`, to help build the list. |
| `GOCDNEXT_EGRESS_LISTEN` | `:3128` | Proxy listener |
| `GOCDNEXT_EGRESS_ADMIN_LISTEN` | `:9465` | `/metrics` and `/healthz`, unauthenticated |
| `GOCDNEXT_EGRESS_DRAIN` | `5m` | How long open transfers may finish after SIGTERM. Keep the pod's termination grace period longer. |

- Handles HTTP and HTTPS only. Other protocols need NetworkPolicy rules.
- HTTPS is not decrypted, so the list decides on the host, not the path: allowing
  a host that serves many tenants (a git host, an object store) allows all of them.
- A tunnel to a listed host must be TLS, and the server name the client asks for
  must be listed too. Anything else through `CONNECT` is refused (`not_tls`,
  `name_mismatch`). Entries given as an IP skip this check. The encrypted `Host`
  header can't be checked, so a shared server that ignores a mismatch between it
  and the TLS name can still be asked for another of its sites.
- Encrypted ClientHello (ECH) is refused (`encrypted_name`), because it can hide a
  different server name that a shared provider would follow. **This affects
  browsers**: Chrome and Chromium send the extension on every connection, real or
  not, so browser jobs fail in `enforce` even for listed hosts. For Chromium, set
  the managed policy `{"EncryptedClientHelloEnabled": false}` in
  `/etc/chromium/policies/managed/`. The `--disable-features` flag is not enough.
- Up to 4,096 client connections are accepted, 512 per client IP. Those over the
  limit are closed at once (`overloaded`).
- Loopback, link-local and cloud metadata addresses are refused in both modes,
  even for a listed name that resolves to one.
- Each refused or unlisted host is logged at most once a minute. `gocdnext_egress_requests_total{decision}`
  counts every request.

## Observability

| Var | Default | Notes |
|---|---|---|
| `GOCDNEXT_OTEL_EXPORTER_OTLP_ENDPOINT` | empty | OTLP traces endpoint. Empty = disabled. |
| `GOCDNEXT_PROMETHEUS_ENABLED` | `true` | Expose `/metrics` on the HTTP listener |

The OTel SDK reads the standard `OTEL_*` vars too — anything those
control is also controllable via plain `OTEL_RESOURCE_ATTRIBUTES`,
`OTEL_SERVICE_NAME`, etc.
