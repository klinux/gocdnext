---
title: Kubernetes runtime
description: How agents run jobs on Kubernetes — shared vs isolated workspaces, the init+task+housekeeper pod model, RBAC.
---

When the agent runs with `GOCDNEXT_AGENT_ENGINE=kubernetes` it
launches each job as its own Pod inside the namespace the agent
lives in. There are two ways the workspace under `/workspace` can be
provisioned, controlled by `agent.workspace.accessMode` in the Helm
chart.

## Shared (legacy, `ReadWriteMany`)

The agent StatefulSet owns one PVC (`volumeClaimTemplates`) mounted
into the agent pod. Every job pod the agent spawns mounts the **same**
PVC. Jobs land in their own subdir `/workspace/<run>/<job>` but the
underlying volume is shared.

```
Pod (job-<run>-<job>)
├── volumes:
│   └── workspace: PVC <agent-statefulset-pvc>   (RWX)
└── containers:
    └── task: <user/plugin image>
        volumeMounts: workspace → /workspace
```

Constraints:

- Storage class **must** be RWX-capable: NFS, Filestore, CephFS, etc.
  Performant block storage (`pd-ssd`, `local-ssd`, `gp3`) is RWO-only,
  not usable here.
- Workspace is shared across jobs in the same agent — convenient when
  a downstream job wants the upstream's checkout for free, but a job
  crash can leave stale files behind for the next job.
- Pre-v0.5.0 default; kept for upgrade paths where the operator can't
  migrate off RWX yet.

## Isolated (default since v0.5.0, `ReadWriteOnce`)

Each job pod gets its **own** ephemeral PVC, provisioned via
`volume.ephemeral.volumeClaimTemplate` against the storage class the
operator picked. The PVC is born with the pod and dies with it — no
shared filesystem between jobs.

```
Pod (job-<run>-<job>)
├── volumes:
│   ├── workspace: ephemeral PVC (storageClassName=<cfg>, RWO)
│   └── assignment: Secret (JobAssignment serialised .pb)
├── initContainers:
│   └── prep: gocdnext-agent:<version>
│       command: ["gocdnext-agent", "prep", ...]
│       — clones materials, downloads upstream artefacts via signed
│         URLs, fetches cache tarballs, expands cache key templates
├── containers:
│   ├── task: <user/plugin image>
│   │   command: existing (plugin or user script)
│   └── housekeeper: alpine / gocdnext-housekeeper
│       command: ["sleep", "infinity"]
│       — keeps the pod alive while the agent execs `tar` to stream
│         artefacts + caches out, then the pod is deleted
```

The agent itself does NOT need a workspace PVC of its own in this
mode — the StatefulSet's `volumeClaimTemplates` is conditionally
omitted by the chart.

Trade-offs:

- Works with any storage class. `pd-ssd` / `local-ssd` / `gp3` deliver
  the IO that artefact transfer and cache restore actually need.
- Real isolation: a job crash can never poison the next job's
  workspace; the volume is gone the moment the pod is reaped.
- Slightly slower pod startup (init container does prep work that
  shared-mode did inside the agent process), but the difference is
  drowned by the much faster artefact untar on real block storage.
- Materials are cloned **inside** the prep init container, not in the
  agent. Materials that need network egress need the cluster's egress
  policy to allow it from the job namespace.

## Cache & artifact compression (gzip / zstd)

In isolated mode both the cache tarball AND build artifacts are compressed
**inside the housekeeper sidecar** (`tar` piped through a compressor), and
restored the same way. For large payloads (a populated Gradle/Go cache, or an
artifact that is a big SDK bundle / image tarball) compression, not upload,
dominates the store time — single-threaded gzip caps around 20–25 MB/s.
Worse, gzipping an **already-compressed** artifact (a `.zip`, a `.jar`, an
image layer) burns that CPU for essentially zero size win.

Chart knobs:

- `agent.workspace.housekeeperImage` — point at **`gocdnext-housekeeper`**
  (alpine + `zstd` + pipefail-capable `sh`) to unlock zstd. The default
  `alpine` image has only gzip.
- `agent.cache.compression` — `gzip` (default) or `zstd`. zstd `-T0`
  compresses several times faster and smaller.
- `agent.artifacts.compression` — same, for the artifact store. zstd is
  especially worth it for already-compressed artifacts: its fast path stores
  incompressible blocks near memcpy speed instead of grinding through deflate.
- `agent.workspace.housekeeperCPULimit` — raise (e.g. `"4"`) so zstd `-T0`
  can use multiple cores. The idle CPU **request** stays tiny, so pod
  scheduling is unchanged; the limit only lets the burst happen.

**Restore always auto-detects the codec by the blob's magic bytes** (the same
`UntarGz` path backs both cache and artifact download), so a blob written as
gzip and one written as zstd both restore through the same code. That makes the
switch safe for existing caches/artifacts — but flip `compression: zstd` only
**after** every agent in the fleet runs a version whose housekeeper image can
read zstd (reader-before-writer). Rolling back the codec is instant (set it
back to `gzip`); new stores revert while old zstd blobs still restore.

### Direct upload (`agent.artifacts.directUpload`)

Compression decides *how much* the housekeeper writes; **directUpload decides
where it goes.** By default the isolated-mode artifact upload streams the
tar back through the agent's exec channel (SPDY via the apiserver) and the
agent PUTs it to the store. That exec channel caps around **~20 MB/s**
regardless of disk or network — a multi-GB artifact (an SDK bundle, an image
tarball) burns minutes there even when the object store is seconds away.

With `agent.artifacts.directUpload: true` the **housekeeper curls the
tar+compress stream straight to the store's signed URL** — the bytes go
pod→store at network speed, never through the agent. size + sha256 are still
computed in-pod and cross-checked server-side (`InspectObject`), so integrity
is unchanged. Requirements:

- The housekeeper image has `curl` (the bundled `gocdnext-housekeeper` does).
- The store accepts **chunked PUT** on its signed URL: **GCS does** (it
  doesn't sign `Content-Length`); **S3 does not** — leave it off there.

The agent probes for curl and falls back to the exec-stream path when it's
absent, so enabling it on a rolling fleet never breaks a job. Download is
unaffected (prep already fetches via signed URL). Default off.

> **Artifacts, both paths:** `agent.artifacts.compression: zstd` is safe
> end-to-end. Job→job restore auto-detects the codec, and the manual UI/API
> download is codec-aware too (since v0.106.0) — it names a zstd artifact
> `.tar.zst` and serves `application/zstd`, so a hand-downloaded artifact
> extracts cleanly. Existing gzip artifacts keep downloading as `.tar.gz`.

## Per-profile storage sizing

The workspace PVC size/class above are **agent-global** defaults
(`agent.workspace.size` / `storageClassName`). A single fleet often has
one lightweight majority and a few heavy jobs — a big container-image
build being the classic case. A [runner profile](/gocdnext/docs/concepts/runner-profiles/)
can override storage **per job** so the heavy ones get a bigger/faster
disk without inflating every pod:

| Field | Overrides | Applies to |
|---|---|---|
| `workspace_size` | agent-global workspace PVC size | any isolated job on the profile |
| `workspace_storage_class` | agent-global workspace PVC class | any isolated job on the profile |
| `dind_storage_size` | — (adds a dedicated disk) | **`docker: true`** jobs on the profile |
| `dind_storage_class` | — | **`docker: true`** jobs on the profile |

All four are **optional**. Empty keeps today's behaviour: the agent-global
workspace default, and DinD storing on the node's ephemeral disk.

### Why `dind_storage_*` matters for big images

A `docker: true` job runs a DinD sidecar; dockerd + buildkit keep the image
layer store **and** the export/push staging area under `/var/lib/docker`.
By default that directory lives on the DinD container's writable layer — the
**node's ephemeral disk**. For a multi-GB image, `exporting layers` and
`pushing layers` are dominated by that disk's throughput, not by CPU or the
network. Setting `dind_storage_size` mounts a **dedicated ephemeral PVC** at
`/var/lib/docker`, so the export/push run on a disk you sized for it. On GCE,
PD throughput scales with the provisioned size (a 300Gi `premium-rwo` gives
far more MB/s than a 20Gi one even if you only use a few GB); a `local-ssd`
class is faster still where the node pool provides it.

```yaml
# runner profile (admin UI, or seeded via Helm runnerProfiles[])
- name: image-build
  engine: kubernetes
  tags: [linux, docker]
  workspace_size: 100Gi
  dind_storage_size: 300Gi
  dind_storage_class: premium-rwo
```

```yaml
# pipeline job opts in
build-image:
  agent: { profile: image-build }
  docker: true
  uses: ghcr.io/you/plugin-buildx@v1
  with: { ... }
```

Sizes are validated as positive Kubernetes quantities and classes as
DNS-1123 names at write time, so a typo fails with a clear error instead of
a pod stuck `Pending` on an unbindable PVC. Kubernetes **isolated** mode
only — shared mode and the Shell/Docker engines ignore these fields.

## Choosing

| If you have… | Pick |
|---|---|
| Existing v0.4.x install on Filestore/NFS and don't want to migrate yet | `ReadWriteMany` (pin in values, see [Upgrade runbook](/gocdnext/docs/install/upgrade/)) |
| GCP and want speed without Filestore | `ReadWriteOnce` + `storageClassName: pd-ssd` |
| Bare-metal / on-prem with local-path provisioner | `ReadWriteOnce` + `storageClassName: local-path` |
| EKS and want gp3 | `ReadWriteOnce` + `storageClassName: gp3` |
| AKS | `ReadWriteOnce` + `storageClassName: managed-csi` |
| Need cross-job workspace sharing on a single agent | `ReadWriteMany` (no RWO equivalent) |

## RBAC

There are **two ServiceAccounts** in the loop, in two different
clusters — don't confuse them:

- **Agent SA** — where the agent itself runs job pods (chart-provisioned,
  release namespace).
- **Deployer SA** — where the agent's `kubectl`/`kustomize`/`helm`
  invocations land on the target cluster (customer-provisioned,
  authenticated via a kubeconfig passed to the plugin).

### Agent SA — namespace the agent runs jobs in

| Resource | Verbs | Why |
|---|---|---|
| `pods` | `create`, `get`, `list`, `watch`, `delete` | Spawn + reap job pods |
| `pods/log` | `get` | Tail container logs |
| `pods/exec` | `create` | **Isolated mode**: stream `tar` out of housekeeper sidecar for artefact + cache upload |
| `pods/status` | `get` | Detect terminal task container status |
| `secrets` | `create`, `get`, `patch`, `delete` | Materialise the `JobAssignment` for the prep init container; patch owner ref for GC |
| `persistentvolumeclaims` | `list`, `delete` | Cleanup recovery if ephemeral PVCs leak (rare; controller usually reaps them) |

The Helm chart wires this up. `pods/exec` is the one that's specific
to isolated mode; if you've tightened the chart-provided ClusterRole
in your fork, check it's still granted.

### Deployer SA — target cluster (kubeconfig)

Plugins like `plugin-kubectl`, `plugin-kustomize`, and `plugin-helm`
authenticate to the *target* cluster with a kubeconfig you supply via
the job's `kubeconfig:` input (typically a base64-encoded Secret token
for a ServiceAccount that lives in the target cluster). The chart
does **not** provision this SA — customers create it in whichever
namespace of the target cluster their tooling lives.

The verbs that SA needs depend on what your pipelines actually do.
This is the minimum set that lets the standard "apply + wait + read
logs on failure" flow work end-to-end without silent gaps:

| Resource | Verbs | Why |
|---|---|---|
| `deployments`, `statefulsets`, `daemonsets` (apps) | `get`, `list`, `watch`, `create`, `patch`, `update` | Everything `kubectl apply` and `rollout status` needs |
| `services`, `configmaps`, `secrets` (core) | `get`, `list`, `watch`, `create`, `patch`, `update` | Same for the non-workload objects most manifests carry |
| `jobs`, `cronjobs` (batch) | `get`, `list`, `watch`, `create`, `delete`, `patch` | DB migrations and other one-shots — `create` + `delete --ignore-not-found` for idempotent re-runs |
| **`pods`** | `get`, `list`, `watch` | Look up Job-owned pods by label to inspect / tail — *not* `create` (that's the workload controller's job) |
| **`pods/log`** | `get` | **Tail Job pod logs** — see failure mode below |
| `pods/status` | `get` | Poll terminal container status when `wait --for=condition=complete` isn't enough (e.g. reading `exitCode` off a specific container) |
| `events` | `get`, `list`, `watch` | `kubectl describe` includes Events; useful when a pod is stuck `Pending` or `ImagePullBackOff` |

> **Failure mode: `pods/log` forbidden after a successful Job.** The
> most common miss is `pods/log` (or the whole `pods` verb set)
> being absent from the Deployer SA. Symptom:
>
> ```
> Error from server (Forbidden): pods "migration-<app>-1.<n>.<sha>-<hash>" is forbidden:
>   User "system:serviceaccount:<ns>:<deployer-sa>" cannot get resource "pods/log"
>   in API group "" in the namespace "<target-ns>"
> ```
>
> The Job itself **completed** — the migration ran, data was
> mutated. What failed is the *log fetch* the plugin does when
> `wait` returns, which the run then reports as a failure. Operators
> then re-run and either double-mutate (if the migration isn't
> idempotent) or paper over the error.
>
> Fix: add `pods` (`get`, `list`, `watch`) + `pods/log` (`get`) to the
> Deployer SA's Role/ClusterRole scoped to the target namespace.
> `pods/log` is the load-bearing one — `pods/list` alone lets `kubectl
> get pods -l job-name=…` work but not `kubectl logs`.

If your setup uses a **cluster-scoped** ClusterRole for the Deployer
SA (common when it deploys across many namespaces), keep the same
verbs — the resources listed above are all namespaced, so the
ClusterRoleBinding just fans them out.

## Restricting job egress

By default a job can connect anywhere, so a script that receives a secret can
also post it anywhere. `agent.jobNetworkPolicy` turns that into an allow-list:

```yaml
agent:
  jobNetworkPolicy:
    enabled: true
    egress:                     # job pods
      - to:
          - namespaceSelector:
              matchLabels:
                kubernetes.io/metadata.name: egress-proxy
        ports:
          - { protocol: TCP, port: 3128 }
    serviceEgress: []           # `services:` pods
```

The chart creates one policy for job pods and one for `services:` pods. Both
allow cluster DNS and traffic to service pods; everything else needs a rule.
They are separate because a job can always reach its services: a service with
open egress would be a way around the jobs' list.

**Before enabling it**, list what your jobs use. With no rules, even the git
clone fails. Typical needs:

- the git host
- the gocdnext URL and the object store, for artifacts and caches
- package and image registries (`docker: true` jobs pull from inside the pod;
  the node's own image pulls are unaffected)
- the API server of any cluster a job deploys to

If a URL resolves to a load balancer in the same cluster, most CNIs see the
traffic as going to the ingress controller's pods, so allow those pods rather
than the load balancer's IP.

**Limits to know about:**

- The CNI must enforce NetworkPolicy. If it doesn't, the policies exist and do
  nothing. Check with a job that tries to reach a host you did not allow.
- Rules match IPs, not hostnames. To allow by domain, use the
  [egress proxy](#allowing-by-domain).
- Some CNIs apply a policy a moment after the pod starts, and a job's first
  connection can slip through; kind's default CNI does. Calico did not in our
  tests. Check with a job whose *first* command connects to a host you did not
  allow.
- It doesn't stop a leak through a destination you allow, or through DNS
  queries. Keep credentials short-lived with
  [`id_tokens`](/gocdnext/docs/concepts/id-tokens/) where you can.
- The policies select pods by a label the agent adds, so the agent must be at
  least the version that introduced this option. If you pin `agent.image.tag` to
  an older one, the policies match nothing. Pods already running when you upgrade
  are not covered either.
- Policies add up: another NetworkPolicy selecting the same pods can allow more.

### Allowing by domain

`agent.egressProxy` runs a forward proxy that only connects to the domains you
list, and points every job pod at it. Together with `jobNetworkPolicy`, which
makes it the only way out, jobs reach the listed domains and nothing else:

```yaml
agent:
  egressProxy:
    enabled: true
    mode: enforce               # observe while you build the list
    allow:
      - github.com
      - "*.example.com"         # subdomains, not example.com itself
      - registry.example.com:8443
  jobNetworkPolicy:
    enabled: true               # already allows job pods to reach the proxy
```

The chart runs two replicas on different nodes, without a Kubernetes token. Only
this release's job pods can connect to them. `services:` pods don't get the proxy.

#### Turning it on

Each step needs the previous one finished. Skipping ahead breaks running jobs.

1. **Proxy in `observe`, policy off.** Set `egressProxy.enabled: true` and upgrade
   to a version that has it. Nothing is blocked yet. Then wait for:
   - the proxy: `kubectl rollout status deploy/<release>-gocdnext-egress-proxy`
   - all agents: `kubectl rollout status sts/<release>-gocdnext-agent`
   - job pods from before the upgrade to finish. They have neither the proxy
     settings nor, coming from an older version, the label the policy selects on:
     `kubectl get pods -l app.kubernetes.io/name=gocdnext-job --sort-by=.metadata.creationTimestamp`
2. **Build the list.** Run your usual pipelines for a few days and collect the
   hosts logged as `would_deny`:
   `kubectl logs -l app.kubernetes.io/component=egress-proxy --prefix --tail=-1 | grep would_deny`.
   Only traffic that uses the proxy shows up here; a tool that ignores it still
   connects directly.
3. **Policy on, still `observe`.** Set `jobNetworkPolicy.enabled: true`, plus an
   `egress` rule for whatever jobs reach directly (`noProxy` hosts, the API
   server). This is where tools that ignore the proxy start failing, usually with
   a timeout, while unlisted domains still work. Fix those, and add the new
   `would_deny` hosts.
4. **`mode: enforce`**, once `would_deny` stays quiet.

To back out, undo the last step: `observe` re-opens unlisted domains, and
disabling `jobNetworkPolicy` re-opens direct connections. Disable the policy
before the proxy, never the other way around.

#### What jobs see

Job containers get `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` in both spellings.
`NO_PROXY` holds localhost, the cloud metadata address, the API server, the job's
`services:` and `egressProxy.noProxy`. A job that sets its own proxy keeps it; its
`NO_PROXY` is added to ours. These variables are a convenience, not the control: a
job that unsets them is stopped by the policy.

| Tool | Behaviour |
| --- | --- |
| git, curl, npm, pip, Go | Work as they are |
| Maven, Gradle, other JVM tools | Configured through `JAVA_TOOL_OPTIONS`. The JVM prints a `Picked up JAVA_TOOL_OPTIONS` line on stderr. A value baked into the image is replaced; one set in the job is kept after ours |
| `docker pull` in `docker: true` jobs | Works: the daemon gets the proxy |
| Image builds with the `docker`, `buildx` and `kaniko` plugins | Work: base images and `RUN` steps get the proxy. For Maven or Gradle inside a Dockerfile, see below |
| `docker build` and `docker run` in a script | `docker build` pulls base images, but **`RUN` steps and containers don't inherit the proxy**. Pass `--build-arg HTTP_PROXY --build-arg HTTPS_PROXY`, or `-e` for `docker run` |
| Tests that reach a container by its Docker bridge address, as Testcontainers sometimes does | Fail with a 502: that network exists only inside the pod. Add `172.17.0.0/16` and `"172.17.*"` to `egressProxy.noProxy`; the second form is for the JVM, which can't read CIDRs |
| Chrome | Always sends Encrypted Client Hello, which the proxy refuses in `enforce`. Turn it off with the [`EncryptedClientHelloEnabled`](https://chromeenterprise.google/policies/#EncryptedClientHelloEnabled) policy |
| Anything that isn't HTTP(S), such as git over SSH or a database | Can't use the proxy; needs an `egress` rule |

**JVM tools in a Dockerfile.** Declare the argument in the stage that runs them, and
the plugins fill it in:

```dockerfile
FROM maven:3.9-eclipse-temurin-21 AS build
ARG JAVA_TOOL_OPTIONS
RUN mvn -B package
```

Keep it out of the final stage: unlike the proxy arguments, a declared argument is
recorded in the image history, and a new value invalidates the layers after it.

With `kaniko` and `cache: true`, the proxy settings are part of the cache key. A job
with `services:` gets new service IPs in `NO_PROXY` on each run, so its `RUN` layers
are rebuilt every time.

#### Operating it

All job traffic depends on these pods, so prefer nodes that are not preemptible
(`egressProxy.nodeSelector`). Replacing a pod is safe: it stops taking new
connections and gives open transfers `drainSeconds` to finish. On a single-node
cluster set `whenUnsatisfiable: ScheduleAnyway`, or the second replica stays
Pending. Metrics are closed until you set `metricsFrom`; see
[the proxy reference](/gocdnext/docs/reference/env-vars/#egress-proxy-gocdnext-agent-egress-proxy)
for what is logged and counted.

## Failure modes

**Init container fails.** Pod ends in `Init:Error`. The agent tails
the prep container logs (`stream=init.prep`) and reports
`JobResult{Status: failed}` with the tail as the failure reason. The
task container never runs.

**Ephemeral PVC provisioning slow.** Pod sits in `Pending` while the
CSI provisioner allocates. Cluster-autoscaler + `WaitForFirstConsumer`
storage class are the usual cause. The job's `start_time` is stamped
when the task container starts, not when the pod is scheduled — so
slow provisioning shows up as queue time in run timing.

**Housekeeper restarts.** Pod has `restartPolicy: Never` in both
modes, so this doesn't happen — if the task container terminates the
pod runs out of work and is cleaned up. The housekeeper only exists
to keep the pod alive for the post-task exec window.

**Secret limit.** `JobAssignment` serialisation includes pre-signed
URLs for artefact downloads and cache fetches. The agent enforces a
~950 KiB cap on the serialised proto; a job that exceeds it (very
large `needs_artifacts` lists or hundreds of cache entries) fails
fast at dispatch with a clear error. Split the work into smaller
jobs if you hit this.

## Migration tips

- Before flipping `ReadWriteMany → ReadWriteOnce` in production,
  validate in a staging namespace with one real pipeline. Artefact
  upload + cache restore are the operations whose timing changes
  most.
- If you depended on workspace state surviving between jobs of the
  same agent (rare — most pipelines use artefacts/caches for this),
  refactor the pipeline to declare the dependency explicitly via
  `needs_artifacts:` or `cache:` before migrating.
- The ephemeral PVC lifetime is the pod's lifetime. If a job pod is
  force-deleted, the PVC goes with it. No risk of leaked PVCs unless
  the CSI controller is wedged — then you'll see them with
  `kubectl get pvc -l gocdnext.io/managed-by=agent`.
