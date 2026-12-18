# Changelog

All notable changes to gocdnext.

The format follows [Keep a Changelog](https://keepachangelog.com/),
versions follow [SemVer](https://semver.org/) (with the v0.x.y
convention that minor bumps may carry breaking changes until 1.0).

## [Unreleased]

## v0.134.1 — 2026-12-17

### Fixed

- **The GitHub App webhook no longer refuses other Apps' check events.** GitHub
  sends the App every `check_run` and `check_suite` event of the repository, GitHub
  Actions' and those of your other configured Apps, and they were answered with 401:
  the server log and the App's delivery list filled with failures. They are now
  verified and ignored. The GitHub "Re-run" button now acts only when the App that
  received the request created the check run. Check runs created before v0.98.0
  don't record their App, so the button no longer re-runs them: use *Rerun* in
  gocdnext.
- **Pipeline list: a stage with many jobs stays in its column.** The job circles of
  a wide stage, such as an image matrix, ran over the Lead/Proc/C/A metrics and the
  *Run latest* button. They now wrap onto more lines.

## v0.134.0 — 2026-12-17

### Before you upgrade

This release adds **migration `00099_pull_request_origin`**. The server applies it at
startup, in one transaction: it adds `from_pull_request` to `modifications` and `runs`,
scans both tables to mark commits that came only from a pull request and runs that
descend from one or whose origin can't be verified, and creates the SQL function
`run_from_pull_request`. Until it commits, both tables are locked, so the previous
server can't create or update runs. It took 5–6 s with 100k modifications (1 GB of
payloads) and 100k runs; measure it on a copy of your database first. It is
forward-only.

Do these first, in this order:

1. **Measure the migration on a copy of your database**, to size the maintenance
   window.
2. **Cancel running jobs of runs derived from a pull request.** The upgrade doesn't stop
   them, and they keep the secrets they already received. The query in the description
   of [#438](https://github.com/klinux/gocdnext/pull/438) lists them and works before
   the migration.
3. **Cancel queued runs you no longer want.** Runs stuck on the problems fixed below
   start moving again, with the definition they were created with.
4. **Migrate runner profiles that hold literal secrets** if pull request builds use
   them. See "Runner profiles on pull requests" in the secrets docs.

### Fixed

- **The codecov plugin uploads again.** A rebuild picked up `sentry-sdk` 3.x, which
  removed an option `codecov-cli` passes at startup, so every upload crashed before
  reaching the API. The plugin now pins `sentry-sdk` below 3.
- **Runs execute the definition they were created with.** Jobs were looked up in
  the pipeline's current definition, so applying a change while a run waited gave it
  the new scripts, services and variables, and a job that had been renamed or removed
  stayed queued forever. Every run now uses its own snapshot, job reruns included; a
  full rerun is a new run and still takes the current definition. Secret values,
  cluster authorization, freezes and deploy targets keep being read at dispatch.
- **Pull requests running their own config really run it.** Those runs looked jobs
  up in the base branch's definition: a changed script ran the old version, and a
  job added in the PR never started.
- **`notifications:` are sent.** A notification whose `on:` matched was never handed
  to an agent, which also left the run in `running`. Runs now keep the list they were
  created with, the one inherited from the project included.
- **A job missing from its run's definition fails with a message** instead of being
  retried on every scheduler tick.
- **Agents no longer leave job pods behind when they lose the server.** A server
  restart ended the agent process before it could delete its job pods, and they
  kept running, with their CPU requests, until someone removed them. The agent now
  waits for that cleanup and reconnects without restarting. Jobs running at that
  moment are still requeued. After a crash (OOM, lost node), the agent deletes the
  pods its previous process left when it starts again. Pods created by earlier
  versions have no owner label and need one manual cleanup.
- **Agent: the log now shows why a session ended** instead of a bare `EOF`.

**When you upgrade**, runs stuck on one of these problems move again. Notifications
more than 24 hours late are skipped, not sent, and their runs close with the result
of their jobs; they count once in the duration metrics with the time they were stuck.
Other jobs stuck in the queue will **start**: cancel the runs you no longer want
before upgrading.

### Added

- `gocdnext_agent_reconnects_total`: sessions that ended unexpectedly. Agent
  restarts no longer signal this.
- `gocdnext_fanout_suppressed_total{reason}`: downstream runs not created on purpose.

### Security

- **Pull request runs no longer trigger downstream pipelines.** The downstream run had
  cause `upstream`, so the pull request restrictions on secrets, clusters and deploys
  did not apply to it. *Run latest* and schedules also skip upstream runs and commits
  that came only from a pull request. Pushes, tags, manual runs and the merge queue
  chain as before. **If you validate PRs through chained pipelines**, move
  those jobs to a pipeline with `pull_request` in its `when.event`. **Downstream runs created
  this way before the upgrade can't execute anymore**: their queued jobs fail, and
  rerunning them, or rolling back to or redeploying a deploy they made, is refused.
  The same applies to older runs whose origin can no longer be verified, because their
  upstream pipeline or their material was removed. Deploy again from the branch if you
  need one of those versions to stay available for rollback.
  Jobs already running during the upgrade are not stopped: cancel them first.

- **Pull requests can't use a runner profile that holds literal secrets.** On every
  `pull_request` run, with the PR's own config or the base branch's, each secret of
  the profile must be one whole `{{secret:NAME}}` reference to a global secret exposed
  to pull requests. Otherwise the job fails, naming the profile and the keys. This
  includes the `default` profile. Other runs are unchanged. **PR builds that rely on
  such values will break**: before upgrading, list them with the command in "Runner
  profiles on pull requests" and migrate them.

## v0.133.0 — 2026-12-16

### Added

- **Helm: optional egress allow-list for job pods (`agent.jobNetworkPolicy`).**
  Off by default. When enabled, job pods and `services:` pods can only reach
  cluster DNS, service pods and the destinations you list, so a script can't post
  a secret to an arbitrary host. Jobs and services have separate lists. Needs a
  CNI that enforces NetworkPolicy, and rules for everything your jobs use,
  including the git host.
- **Egress proxy with a domain allow-list (`gocdnext-agent egress-proxy`).** A
  forward proxy for HTTP and HTTPS that only connects to listed hosts, with an
  `observe` mode that logs what would be refused. It never reaches loopback or
  cloud metadata addresses.
- **Helm: allow job egress by domain (`agent.egressProxy`).** Off by default. Runs
  that proxy next to the agents and points job pods at it, including JVM tools and
  the Docker daemon of `docker: true` jobs. With `agent.jobNetworkPolicy` it
  becomes the only way out. Follow the rollout steps in "Restricting job egress":
  enabling both at once breaks running jobs.
- **Plugins `docker`, `buildx` and `kaniko`: image builds work behind a proxy.** When
  the job has `HTTP_PROXY` or `HTTPS_PROXY`, `RUN` steps now get it, and so does
  buildx's BuildKit container, which previously ignored it. JVM tools in a
  Dockerfile need `ARG JAVA_TOOL_OPTIONS` in their stage. Without a proxy nothing
  changes.

### Security

- **Helm: `agent.metrics.networkPolicy` with an empty `from` now denies, as
  documented.** It rendered a rule that allowed every source, leaving the agent's
  unauthenticated `/metrics` open to the whole cluster. If you enabled the policy
  without listing peers, your scraper loses access on upgrade: add it to `from`.
- **Pull requests running their own config can no longer use `cluster:` or native
  deploys.** With "Pull request config" turned on, a same-repo PR could add a job
  with `cluster:` and receive that cluster's kubeconfig, or a `deploy:` job that
  made the server sync the PR's revision into a registered environment. Both now
  fail the job before any credential is resolved. PR runs on the base branch's
  config, and every other trigger, behave as before. Projects that deploy previews
  from a PR's own config through either path must move that job to a branch push.

## v0.132.1 — 2026-11-19

### Fixed

- **Web: users no longer see menus their role can't use, and admin pages no
  longer crash for non-admins.** The sidebar and the ⌘K palette showed the
  whole Admin group (Settings, Users, Groups, Profiles, Clusters, Compliance,
  Audit, Secrets, Service accounts) to every role, and opening one as a viewer
  or maintainer hit an unhandled server error, since every `/admin/*` and
  `/settings/*` read is admin-only. The Admin group is now shown only to admins
  and the project **Schedules** tab only to maintainers and admins. Opening one
  of those pages by URL, bookmark or a stale tab redirects (to `/`, or back to
  the project for Schedules) before any privileged read. When the auth probe
  is unreachable or returns a malformed answer, the dashboard now renders with
  privileged nav hidden instead of returning a 500, and only a `401` from
  `/api/v1/me` sends the user to `/login` (a `5xx` no longer risks a login
  loop). The server's role checks are unchanged and remain the enforcement
  point. (#414)

### Security

- **Web: Next.js 16.4.2 → 16.4.5** (and `eslint-config-next`), picking up the
  [November 2026 Next.js security release](https://nextjs.org/blog/november-2026-security-release).
  (#415)

## v0.132.0 — 2026-11-18

### Added

- **Analytics: build-time percentiles panel.** The org analytics dashboard now
  has a **Build time (p50 · p85 · p95)** section — build-pipeline duration
  percentiles over the window, org-wide plus a per-group breakdown. A "build" is
  a successful, non-PR, non-deploy run that produced a `ready` artifact, so it
  isolates the pipelines that build the artifact/image from pull-request
  validation noise (excluded) and from deploy runs (whose duration isn't build
  time, excluded). Percentiles are computed live from run history. New
  `GET /api/v1/analytics/build-times?key=&window_days=` endpoint.

### Changed

- **Analytics: the "Group by" picker only lists label keys with activity in the
  window.** An unused project label (e.g. `app` with no runs) no longer appears
  as a group-by option that renders an all-zero dashboard. `GET
  /api/v1/analytics/label-keys` accepts an optional `window_days` to return the
  filtered set (falls back to all keys when nothing has activity, so the picker
  is never empty).

## v0.131.0 — 2026-11-14

### Added

- **Reproducible iOS toolchain and ephemeral code signing for macOS agents.**
  An idempotent host bootstrap selects full Xcode, completes its explicit
  one-time setup, and installs a pinned Ruby series plus exact Bundler, Fastlane and CocoaPods
  versions outside the system Ruby. A production-ready `fastlane match`
  example receives the App Store Connect key and match credentials only from
  job secrets, writes the `.p8` mode `0600` outside the workspace, imports the
  certificate/profile into a per-run keychain, and cleans both on exit. The
  runbook covers initial signing-repository provisioning, non-PR exposure, and
  the real-Mac verification contract.
- **Native iOS build convention for macOS agents.** A copyable project example
  routes `scan` and `gym` jobs by the `macos` tag, selects side-by-side Xcode
  versions through `DEVELOPER_DIR`, resolves App Store signing into a per-run
  keychain, and publishes a fail-loud `.ipa` plus dSYM artifact pair. Its
  locked Fastlane/CocoaPods toolchain, pipeline, Fastfile, secret-safe build
  wrapper and recipe cover the path from Simulator tests to a signed archive.
- **`app-store-connect` plugin — upload iOS builds and distribute to
  TestFlight.** Runs on Linux and uses Apple's Build Upload API to reserve an
  `.ipa`, stream every server-prescribed byte range, and commit the complete
  file with SHA-256. Upload-only mode exits after Apple accepts the binary for
  asynchronous processing; TestFlight mode waits for a processed build, adds
  localized release notes, and assigns exact beta groups. The base64 `.p8`
  team key comes from `secrets:`, is decoded mode `0600` outside the workspace,
  removed on exit, and never enters argv/logs. Hermetic entrypoint tests and an
  in-image fake-service smoke pin the complete upload/processing/group flow.
- **Native macOS agents for iOS/Xcode build hosts.** Releases now attach
  `darwin/arm64` and `darwin/amd64` agent binaries to the same signed checksum
  set as the CLI. A Cosign-verifying installer provisions the matching binary,
  a token-free LaunchDaemon plist, a mode-`0600` configuration outside the
  workspace, and an unprivileged `shell`-engine service tagged `macos` plus the
  host architecture. The new macOS runbook covers private gRPC reachability,
  shared-token auto-registration, installation, routing smoke, upgrades, and
  removal. The agent now registers the same ldflags-stamped version reported by
  `--version` instead of the old static development string.

## v0.130.0 — 2026-11-13

### Added

- **`google-play` plugin — publish to the Play Store.** Deploys a signed
  `.aab`/`.apk` to Google Play via the Developer API edit transaction
  (insert → upload → assign-to-track → commit), which is atomic — a failure
  before commit leaves the listing untouched. Supports tracks
  (internal/alpha/beta/production or custom closed tracks), staged rollout
  (`status: inProgress` + `rollout`), release notes, and R8/ProGuard
  `mapping.txt` upload for crash de-obfuscation. Pairs with the `android`
  plugin (point `artifact` at the signed bundle). The service-account JSON
  comes from `secrets:`, is written to a `0600` tempfile outside the
  workspace (removed on exit), and never reaches argv or the logs. Ships a
  hermetic entrypoint suite plus an in-image unit test that drives the full
  edit transaction against a fake Play service.
- **`firebase-app-distribution` plugin — distribute builds to testers.** Uploads
  a signed `.apk`/`.aab` to Firebase App Distribution and releases it to tester
  groups and/or individual testers, with optional release notes, via the
  Firebase CLI authenticated by a service account. Pairs with the `android`
  plugin (covers the "ship the build to the team to test" flow; store releases
  use `google-play`). The service-account JSON comes from `secrets:`, is written
  to a `0600` tempfile outside the workspace (removed on exit) and exposed only
  via `GOOGLE_APPLICATION_CREDENTIALS`; release notes are passed through a file
  so neither the credentials nor the notes ever reach argv. Ships a hermetic
  entrypoint suite plus an image smoke that verifies the CLI + the
  `appdistribution:distribute` subcommand and flags the entrypoint relies on.
- **`android` plugin — build + sign Android apps.** A Bitrise-comparable Android
  *build* step: runs Gradle (wrapper-first, same semantics as the `gradle` plugin)
  on an image that ships the Android SDK (command-line tools pinned by SHA256,
  platform-tools, and the latest stable platform + build-tools, API 36). When a
  keystore is supplied via `secrets:`, the built artifacts are signed — `.apk` with
  `apksigner` (zipaligned first), `.aab` with `jarsigner` (upload key; Play App
  Signing re-signs). The signing password never reaches argv (apksigner `env:` /
  jarsigner `:env` references) and the keystore is base64-decoded to a `0600`
  tempfile outside the workspace, removed on exit. Projects on a different
  `compileSdk` add packages via `sdk-components:` (installed per job; bake a
  derived image to avoid re-downloading). Device testing and deploys to Google
  Play / Firebase are intentionally out of scope (separate plugins). Ships a
  hermetic entrypoint unit suite plus a real image smoke that signs an
  aapt2-built APK and a bundle and verifies both signatures.

## v0.129.0 — 2026-11-13

### Added

- **Per-secret `pull_request` exposure — settings UI.** The secret dialog (project
  + global) now has an **"Expose to pull requests"** toggle (off by default, with a
  one-line warning that a PR editing the pipeline could otherwise read it); rotate
  preserves the current value. The project and global secret tables show a **PR**
  badge on exposed secrets so operators can see at a glance which secrets reach PR
  builds. Completes the `expose_on_pr` work (the server/core gate landed first).
- **Per-secret `pull_request` exposure (`expose_on_pr`) — server/core.** A secret
  can now be opted into (or kept out of) runs caused by a pull request. On a
  pull_request-caused run the scheduler withholds any declared secret that isn't
  PR-exposed and fails the job with a precise, value-free error, so a contributor
  who controls a PR branch can't exfiltrate a secret by editing the pipeline at
  the PR head (the #223 PR-head-config risk; matches Woodpecker's "secrets aren't
  exposed to pull_request events by default"). Migration `00096` grandfathers every
  existing secret to exposed (no behavior change on upgrade); secrets created
  afterwards default to PR-closed. The gate is scoped to the pull_request cause
  only (push / tag / merge_group / manual / cron / upstream resolve as before) and
  is computed before resolution, so a withheld value is never fetched, decrypted,
  put on the assignment, or added to the log masks. The same gate covers a
  profile's `{{secret:NAME}}` global interpolation — a PR-selectable runner profile
  can't read a PR-closed global either. API: the project + global secret `POST`
  (upsert) endpoints accept `expose_on_pr` (absent = PR-closed, safe for CLI/API
  clients) and record it in the audit event; the settings-UI checkbox lands in a
  follow-up.

## v0.128.0 — 2026-11-12

### Added

- **PR-head config trust is now a toggle in project settings (GitHub checks tab).**
  Same-repo (non-fork) PR-head config (#223 — a PR running against its own
  `.gocdnext/` so it self-validates pipeline changes) already existed behind the
  per-project `trust_same_repo_pr_config` flag, but could only be flipped via the
  API. Added an admin `Switch` (`ProjectPrHeadSettings`) that reads
  `GET /pr-head-config` and writes `PUT /pr-head-config`, with a description of
  what enabling means (the PR author controls the jobs/images/profiles/OIDC/
  deploys that run with the project's secrets; fork PRs never use head config).
  Default stays **off**; the toggle is read-only for non-admins (the write is
  admin-only + audited server-side). No backend change.

### Changed

- **Project settings page grouped into vertical tabs.** The per-project settings
  page had grown into a long vertical scroll of cards. Grouped them behind a
  vertical left-rail of tabs — **General** (labels, polling, status badge),
  **GitHub checks** (check reporting, required checks), **Build & cache** (log
  archive, build cache) and **Compliance** — so each area is scannable and the
  page stays manageable as more settings land. Purely presentational: a new
  `ProjectSettingsTabs` client component lays out the tabs and receives the
  existing server-rendered section cards as slots; no section's behavior, data
  fetching, or conditional visibility changed (a tab only appears when it has at
  least one available section, and Compliance stays admin-only).
- **Default GitHub check reporting mode for new projects → `commit_status`.**
  New projects previously defaulted to `both` (a rich Check Run **and** a legacy
  Commit Status for every run), which doubled GitHub API writes and showed two
  entries on the PR. The new default is `commit_status` only — the Woodpecker/GoCD
  model our forge integration is built around (Woodpecker's GitHub forge only ever
  calls the Commit Status API). It keeps branch-protection required checks and the
  merge-queue required check working, because those match on the status **context
  name**, which `commit_status` still posts (only `check_run`-only would strand
  them). Migration `00095` changes the column **default** only: projects created
  before it keep their current mode, and any project can still pick `both` or
  `check_run` in settings. The merge_group reporting path fails loud in every mode;
  a new test pins that for `commit_status` (a failed status POST → 5xx → GitHub
  retries). No data is backfilled on upgrade.
- **web frontend image → node 24 (off EOL node 20), 3 base CRITICAL cleared.**
  Resolves #391. `web/Dockerfile` built and ran the Next.js app on `node:20-alpine`
  across all three stages — including `runner`, the **production** runtime serving
  the app. Node 20 reached end-of-life on 2026-04-30 (no upstream security/bug
  fixes). Migrated all three stages to `node:24-alpine` pinned by digest
  (`@sha256:a34ab6d7…`): node 24 is Maintenance LTS (EOL 2028-04-30 — node 26 is
  the current Active LTS, but 24 gives the longest still-security-supported runway
  while keeping bundled corepack 0.36.0, which the `pnpm@10.33.0` `packageManager`
  pin needs; node 26 unbundled corepack), and satisfies Next 16's
  `engines.node >= 20.9.0`. A new `web/Dockerfile.dockerignore` keeps the host's
  `web/node_modules` + `web/.next` out of the build context so `COPY web/ ./`
  can't overwrite the clean in-image install with host-built (glibc) artifacts. No app change needed — the
  Next.js 16 / React 19 build, `pnpm install --frozen-lockfile`, and the
  standalone server all work unchanged on node 24 (no node-20-ABI-pinned native
  dep: `sharp` is N-API, `esbuild` is a standalone binary, `canvas` is an
  optional transitive). Trivy (`--ignore-unfixed`): the base goes from **3
  CRITICAL + 43 HIGH** (node:20-alpine) to **0 CRITICAL + 6 HIGH** (node:24; the
  residual HIGH are npm/corepack-bundled `undici`/`brace-expansion`, observe-mode
  — the same class the plugin images carry). The CI `web` job now runs on node 24
  (was pinned to `node-version: "20"`, which validated the wrong runtime), and a
  new `web/docker_smoke.sh` — run by that job — builds the image and boots the
  `runner` stage (asserts the runtime is node 24 and `GET /docs` → 200 with the
  docs-index marker), so the production stage CI never exercised before is now
  regression-covered. `@types/node` stays at `^22` (a compatible subset on a
  node-24 runtime; no functional need to churn the lockfile).

- **node plugin → `@v4`, drops EOL node 20 (baked matrix now 22/24/26).**
  Resolves #373. **Breaking for pipelines pinned to node 20.** Node 20 reached
  end-of-life on 2026-04-30 (no upstream security/bug fixes), so the maintained
  image no longer bakes it. The baked set is now node **22** (Maintenance LTS,
  EOL 2027-04-30), **24** (Maintenance LTS, EOL 2028-04-30) and **26** (Active
  LTS, EOL 2029-04-30); the default stays **22** so hint-less projects keep v3
  behaviour. A pipeline that resolves to node 20 — `engines.node: "20.x"`,
  `node-version: 20`, `.nvmrc`/`.node-version` = `20`, or a `<22` range — now
  **fails loud (exit 2)** with the baked set + a migration message, never a
  silent run on a different node (the existing anti-silent-skew contract). Node
  26 **unbundled corepack** (node stopped distributing it as of node 25), so the
  image installs `corepack@0.36.0` standalone in the node-26 stage — the same
  version node 22/24 bundle — keeping corepack consistent across the set; bun is
  unaffected. npm/tar posture unchanged: node 22 is bumped to `npm@11.19.1`
  (tar 7.5.22), node 24 already ships it, node 26 ships `npm@11.20.0`
  (tar 7.5.22) — all ≥ 7.5.19, clear of CVE-2026-59873. Trivy (gate args,
  `--ignore-unfixed`): **0 CRITICAL**; residual HIGH are npm/corepack-bundled JS
  (`undici`, `brace-expansion`) observe-mode WARN, the same classes the v3 image
  already shipped. **Only `@v3` freezes** at its last digest (still baking
  20/22/24) — not rebuilt or patched. On release, `@v4`, **`@v1` and `@latest`
  all move to the new 22/24/26 image** (the rolling `v1` tracks current content,
  it is not a frozen major), so pipelines pinned to `@v1`/`@latest` with a
  node-20 declaration also start failing loud — pin `@v3` as a temporary bridge,
  or a gocdnext release tag to hold the whole catalog. `select-node.sh` now derives
  the "pin node-version: …" guidance from the actually-baked majors (no
  hard-coded list to drift), `entrypoint_test.sh` + `smoke_test.sh` cover the
  22/24/26 matrix, node-26 selection + standalone corepack, and the explicit
  node-20 rejection (exit 2, command never runs) across all four channels. See
  [`plugins/node/README.md`](https://github.com/klinux/gocdnext/blob/main/plugins/node/README.md)
  for the migration note.

- **helm-push plugin → Helm 4 (alpine/helm 3.22.1 → 4.3.1), ahead of Helm 3
  security EOL.** Resolves #349. A proactive migration: the Helm project has set
  the Helm 3 security end-of-life for **2027-02-10**
  (<https://helm.sh/blog/helm-v3-end-of-life/>, extended from Nov 2026), after
  which 3.x receives no releases of any kind — a late CVE in the shipped `helm`
  binary would then have no patched 3.x base to move to. Moving now, while 3.x is
  still patched, keeps the plugin on the actively-maintained line. Migrated the
  base to `alpine/helm:4.3.1` (pinned by digest, current Go). The plugin's CLI
  surface is
  **unchanged** across the v3→v4 major: the only helm commands it runs are `helm
  package` (`--destination`/`--version`/`--app-version`), `helm push` (OCI), and
  `helm registry login --username --password-stdin <host>` — all present and
  behaviour-compatible in 4.3.1 (the smoke packages a minimal `apiVersion: v2`
  chart, exercises the version/app-version overrides, and drives each backend to
  the registry/repo DNS boundary, failing there rather than on an unknown
  flag/command — a v3→v4 surface break would surface as a parse error). The
  `chartmuseum`/`nexus` backends use `curl`, not helm, so they are unaffected.
  No contract change. Trivy (gate args, `--ignore-unfixed`): **0 CRITICAL**; the
  2 residual HIGH are upstream-bound Go CVEs in the helm binary
  (`golang.org/x/net` CVE-2026-78661, `stdlib` CVE-2026-111943), observe-mode
  WARN and tracked by the weekly gate — the same posture the interim 3.22.1 base
  carried. `smoke_test.sh` now asserts the helm binary is on the **4.x** line.

- **gravitee plugin → Python 3.12 on Debian trixie (off EOL 3.9), OS CRITICALs
  cleared.** Resolves #341. Migrated from `python:3.9-slim-bookworm` (3.9 EOL
  2025-10-31) to `python:3.12-slim-trixie` (pinned by digest). The
  `klinux/gravitee-cli` fork (built for CPython 3.7–3.9) runs clean on 3.12:
  `gio apim apis definition generate`/`lint` return `errors(0)`, and its async
  path — `gio apim apis list`, run on every invocation to resolve the API id by
  name (asyncio.get_event_loop + run_until_complete + a ThreadPoolExecutor that
  fetches each API's /state) — works on 3.12 (get_event_loop deprecated but not
  removed); the smoke exercises it against a mock Management API.
  `requirements.txt` regenerated hash-locked
  on 3.12 (`pip install --require-hashes`); gio stays 0.4.1, yq stays v4.54.2.
  The fork still declares the dead `asyncio` backport (`asyncio==3.4.3`) so it is
  installed, but it is **inert** — stdlib `asyncio` shadows it on `sys.path`
  (the smoke now asserts this). bookworm had no fix for `libsqlite3-0`
  CVE-2025-7458 or `zlib1g` CVE-2023-45853; trixie ships both fixed (debian
  13.7). Trivy (gate args, DB 2026-11-07): **0 CRITICAL**; residual HIGH are
  unfixed trixie base OS libs (util-linux family etc.), reported in `observe`.
  The `zlib1g` `os-no-fix` baseline exception drops `gravitee` from its target
  list; the gate comparator confirms **0 failures**. `smoke_test.sh` gains an
  OS-base probe (dpkg version compare: trixie 13.x with fixed zlib/sqlite) and a
  stdlib-asyncio-not-shadowed assertion.

- **lighthouse-ci plugin → Debian trixie base, 3 OS CRITICALs cleared.** Migrated
  the base from `node:22-bookworm-slim` to `node:22-trixie-slim` (pinned by
  digest). bookworm had no fix for `libsqlite3-0` CVE-2025-7458, `glib`
  CVE-2026-58016 or `zlib1g` CVE-2023-45853; trixie ships all three fixed
  (debian 13.7: libsqlite3-0 `3.46.1`, libglib2.0-0t64 `2.84.4-3~deb13u5`,
  zlib1g `1:1.3...`). Chromium + LHCI 0.16.0 unchanged. Trivy
  `--severity HIGH,CRITICAL --scanners vuln --pkg-types os,library` (gate args,
  DB 2026-11-07): **1 CRITICAL** (`libxml2` CVE-2026-6653) — unchanged, `no-dsa`
  on trixie, and already signed off in the baseline. The `zlib1g` `os-no-fix`
  exception drops `lighthouse-ci` from its target list; the `libxml2` exception's
  `installed` is updated to the exact trixie version
  (`2.12.7+dfsg+really2.9.14-2.1+deb13u3`, part of the gate identity). The gate
  comparator confirms **0 failures** against the trixie scan. `smoke_test.sh`
  gains an OS-base probe (dpkg version compare: trixie 13.x with the fixed
  zlib/sqlite/glib) on top of the existing collect/assert gating coverage.

- **node plugin → Debian trixie base, OS CRITICALs cleared.** Migrated the v3
  multi-version image (node 20/22/24 + bun) from bookworm to trixie: the three
  node builder stages to `node:{20,22,24}-trixie-slim` and the final runtime to
  `debian:trixie-slim` (all pinned by digest). bookworm had no fix for
  `libsqlite3-0` CVE-2025-7458, `linux-libc-dev` CVE-2026-99083 or `zlib1g`
  CVE-2023-45853; trixie ships the fixed versions (debian 13.7: zlib1g
  `1:1.3...`, libsqlite3-0 `3.46.1`, linux-libc-dev `6.12.116`). The node
  binaries are unchanged (only `/usr/local` is copied out of the builders); the
  npm 11.19.1 bump for the node-tar CVE-2026-59873 (node 20/22) is retained.
  Trivy `--ignore-unfixed --pkg-types os,library` (DB 2026-11-07): **0 CRITICAL**;
  residual HIGH are node-runtime-bundled libs (`undici`, `brace-expansion`),
  unchanged by the base move. The zlib1g `os-no-fix` baseline exception drops
  `node` from its target list. `smoke_test.sh` gains an OS-base probe (dpkg
  version compare: trixie 13.x with the fixed zlib/sqlite) on top of the existing
  version-selection / npm-tar / bun / corepack coverage. Node 20 is EOL
  (2026-04-30); replacement tracked in #373.

- **codecov plugin → Debian trixie base, 2 OS CRITICALs cleared.** Migrated from
  `python:3.12-slim-bookworm` to `python:3.12-slim-trixie` (pinned by digest).
  bookworm had no fix for `zlib1g` CVE-2023-45853 or `libsqlite3-0`
  CVE-2025-7458; trixie ships the fixed `zlib1g` 1.3 and `libsqlite3-0` 3.46.
  The apt layer now runs `apt-get upgrade` (opts into `no_cache: true`).
  codecov-cli stays 10.3.0. Trivy `--ignore-unfixed --pkg-types os,library` (DB
  2026-11-07): **0 CRITICAL** (was 2). The zlib1g `os-no-fix` baseline exception
  drops `codecov` from its target list (the finding is now fixed, not excepted).
  New real `smoke_test.sh`: asserts the base is trixie with the fixed zlib/sqlite
  versions, codecov-cli runs on trixie's Python (10.3.0), the CLI assembles a real
  request and reaches the Codecov ingest API (failing only at the network, not on
  startup/args), and the entrypoint fails fast without a token.

### Security

- **codecov plugin — Codecov upload token no longer lands on process argv or in
  the build log.** Resolves #393. The plugin passed the repo upload token as
  `codecov upload-process --token <value>`, which put the secret on the `codecov`
  child's argv (readable via `ps` / `/proc/<pid>/cmdline`, a broader read surface
  than the process env) and — because the wrapper echoes `==> codecov ${args[*]}`
  before exec — printed it verbatim into the job log. The token now rides the
  `CODECOV_TOKEN` environment variable, which the baked codecov-cli (10.3.0) maps
  to the upload token (`--token` is defined with `envvar="CODECOV_TOKEN"` and
  `upload-process` reuses it via `@global_options`), so it reaches no argv and no
  log line; `PLUGIN_TOKEN` is unset right after the export so the child never
  carries the secret under two names. codecov runs in the same container as the
  entrypoint, so env-name-only is the proportionate pattern (no creds-file needed —
  that was a buildx-only requirement, #335, because its BuildKit is a separate
  container). No contract change — `token:` is still piped via `secrets:`; this
  only removes the argv/log exposure of a value that was already a secret env
  input. `entrypoint_test.sh` (new) uses a mock `codecov` to prove the token is
  absent from argv and the banner and present only on the `CODECOV_TOKEN` channel
  (with the negative control: no token → exit 2, CLI never runs); `smoke_test.sh`
  proves on the real image that the baked CLI accepts the env token (reaching the
  ingest API, stable exit 1) and that the sentinel never appears in stdout/stderr.
  Same class as #339 (lighthouse-ci), cited as precedent.

- **lighthouse-ci plugin — self-hosted LHCI build token no longer lands on
  process argv or in the build log.** Resolves #339. For `upload-target=lhci` the
  plugin passed the secret build token as `lhci upload --token=<value>`, which
  put it on the `lhci` child's argv (readable via `ps` / `/proc/<pid>/cmdline`)
  and — because the wrapper echoes `==> lhci upload ${upload_args[*]}` before
  exec — printed it verbatim into the job log. The token now rides the
  `LHCI_TOKEN` environment variable, which `@lhci/cli` maps to the upload `token`
  option through yargs' `.env('LHCI')`, so it reaches no argv and no log line;
  `--serverBaseUrl` stays a flag (not a secret). The env channel is scoped to the
  `lhci` target only. No change to the contract — `upload-token:` is still piped
  via `secrets:`; this only removes the argv/log exposure of a value that was
  already a secret env input. `entrypoint_test.sh` (new) uses a mock `lhci` to
  prove the token is absent from the upload argv and the echoed banner but
  reaches the child via `LHCI_TOKEN` (negative-control-verified), that a non-lhci
  target never exports it, and that the validation exits (unknown target,
  missing server-base-url) leak nothing; `smoke_test.sh` runs the shipped
  lhci 0.16.0 against an unreachable server (`127.0.0.1:9`, `--network none`,
  watchdog) and proves the binary gets **past** the token guard (no "Must provide
  token") and fails on the connection — i.e. it read the token from the env — with
  the token sentinel absent from all output.

- **buildx plugin — AWS layer-cache credentials no longer land on process argv
  or in the builder's `Config.Env`.** Resolves #335. For `cache: bucket` the
  plugin configured the S3 cache secret by passing `docker buildx create
  --driver-opt env.AWS_SECRET_ACCESS_KEY=<value>` (and `AWS_SESSION_TOKEN`),
  which put the resolved secret on the `docker buildx create` argv — readable via
  `ps` / `/proc/<pid>/cmdline` / any sidecar sharing the PID namespace. (Even
  `docker run -e NAME` would only move it to the container's `Config.Env`, still
  readable via `docker inspect`.) The `bucket` path now runs a **self-managed
  BuildKit** container (`docker create --rm --privileged`, pinned/override image)
  and hands it the credentials through an **AWS shared-credentials file** written
  `umask 077` (0600, incl. `aws_session_token` when present) and copied in with
  `docker cp` — the value crosses no argv or `Config.Env` boundary — then attaches
  buildx via the remote driver (`--driver remote docker-container://`). Only
  non-secret knobs ride as env: the checksum opt-out and the credentials-file
  **path**. `registry`/`inline`/`none` keep the standard docker-container driver
  (no secret, smaller blast radius). Scope: static keys/HMAC + `AWS_SESSION_TOKEN`;
  IRSA/Workload Identity is a separate follow-up. New opt-in
  `GOCDNEXT_LAYER_CACHE_USE_PATH_STYLE=true` emits S3 path-style on **both** cache
  specs (needed for MinIO and other S3-compatible stores without
  `bucket.<endpoint>` virtual-host DNS; AWS/GCS/R2 keep virtual-host) — validated
  up front, never inferred from the endpoint. `entrypoint_test.sh` proves the
  secret + session token reach no docker argv (negative-control-verified), a
  partial credential fails fast instead of silently using the SDK default chain,
  and the path-style knob is opt-in/dual-spec/validated; `smoke_test.sh` stands up
  an S3-compatible store (`adobe/s3mock`, pinned; `minio/minio` isn't pullable
  through this CI's Docker Hub mirror) inside DinD and proves, by inspecting the
  live self-managed buildkitd, that neither sentinel is in its argv or
  `Config.Env` while the 0600 creds file holds both, the mirror config is staged +
  wired, teardown happens on a forced failure, and a path-style S3 round-trip
  exports (build #1) then imports `CACHED` (build #2) with cleanup on success. Residual, by construction: whoever controls
  `docker.sock` controls the daemon and can read the builder filesystem — this
  removes incidental argv/metadata exposure, not the Docker admin.

- **playwright plugin — extra args no longer glob-expand against the working
  dir.** #361 sweep (after aws-cli #377, gcloud #378, argocd #379, dotnet #380,
  go #381, gradle #382, semgrep #383, gitleaks #384, golangci-lint #385) — final
  plugin. `exec npx playwright "${cmd}" "${args[@]}" ${PLUGIN_EXTRA_ARGS:-}`
  word-split `${PLUGIN_EXTRA_ARGS}` **unquoted**, so a `*`/`?`/`[…]` in the extra
  args (e.g. a test filter `tests/*.spec.ts`) also underwent pathname expansion
  against the working directory. `set -f` before the dispatch; word-splitting
  still applies, and the quoted `"${cmd}"`/`"${args[@]}"` are unaffected. Ships a
  new `entrypoint_test.sh` (the plugin had only a smoke): default reporter/command
  assembly, modelled-input flag mapping, and the glob regression asserting the
  exact argv vector. Verified via negative control: without the fix, `*.spec.ts`
  expands to the decoy spec filenames.

- **golangci-lint plugin — run args no longer glob-expand against the working
  dir.** #361 sweep (after aws-cli #377, gcloud #378, argocd #379, dotnet #380,
  go #381, gradle #382, semgrep #383, gitleaks #384). `exec golangci-lint run
  --timeout "${TIMEOUT}" ${ARGS}` word-split `${ARGS}` **unquoted**, so a
  `*`/`?`/`[…]` in args (e.g. a path filter `./pkg/*`) also underwent pathname
  expansion against the working directory. `set -f` before the dispatch; word-
  splitting still applies. `entrypoint_test.sh` gains a glob regression case
  asserting the exact argv vector `[run, --timeout, 5m, *.go]` (the stub now also
  logs argv one-per-line, since `ARGS=$*` joins the args).

- **gitleaks plugin — allowlist-paths no longer glob-expand against the
  workspace.** #361 sweep (after aws-cli #377, gcloud #378, argocd #379, dotnet
  #380, go #381, gradle #382, semgrep #383). The allowlist tokeniser split the
  input with an unquoted `for raw_token in ${input}` (IFS comma/space), so a
  `*`/`?`/`[…]` token glob-expanded against the workspace **before** the
  per-token validation — turning a charset-invalid input like
  `allowlist-paths: "*"` (which must be rejected, exit 2) into the workspace's
  real, charset-valid filenames, silently allowlisting whatever sat in the dir.
  `set -f` before the split; the IFS word-splitting still applies. Ships a new
  `entrypoint_test.sh` (the plugin had only a smoke): unknown scan_mode, valid
  allowlist → runtime TOML (useDefault + one entry per path) via `--config`,
  traversal rejection, and the #361 case (decoy files + `allowlist-paths='*'`
  must exit 2). Verified via negative control: without the fix the `*` expands
  to the decoy names and the scan runs.

- **semgrep plugin — config and paths no longer glob-expand against the
  workspace.** #361 sweep (after aws-cli #377, gcloud #378, argocd #379, dotnet
  #380, go #381, gradle #382). Two unquoted loop-splits built the argv — `for c
  in ${CONFIG}` and `for p in ${PLUGIN_PATHS}` (IFS=', ') — so a `*`/`?`/`[…]` in
  config or paths (e.g. `paths: "src/*.py"`) underwent pathname expansion against
  the workspace before semgrep saw it. `set -f` before both loops; the IFS word-
  splitting still applies. Ships a new `entrypoint_test.sh` (the plugin had only
  a smoke): fail-on validation, CONFIG/PATHS splitting, and two glob regressions
  (one per expansion) that assert a literal `*` reaches semgrep and the decoy
  files do not. Verified via negative control (set -f stripped): both expand to
  the decoy filenames.

- **gradle plugin — command and extra args no longer glob-expand against the
  workspace.** #361 sweep (after aws-cli #377, gcloud #378, argocd #379, dotnet
  #380, go #381). The `exec` had **two** user-controlled unquoted expansions —
  `${PLUGIN_COMMAND}` and `${extra_args}` (`PLUGIN_ARGS`) — so a `*`/`?`/`[…]` in
  either (e.g. `build *.jar`, a task filter) underwent pathname expansion against
  the workspace. `set -f` before the exec; word-splitting still applies (empty
  tri-state flags still disappear, the plugin-built flags carry no globs).
  `smoke_test.sh` gains two regression cases — one per expansion — using a stub
  `./gradlew` that reports its real argv (the entrypoint's own `==>` banner is
  double-quoted, so it can't witness a glob); each asserts the literal `*.txt`
  reaches gradle and the decoy workspace files do not. Verified against the real
  image with `set -f` stripped: both expand to the decoy filenames.

- **go plugin — command args no longer glob-expand against the working dir.**
  #361 sweep (after aws-cli #377, gcloud #378, argocd #379, dotnet #380). `exec go
  ${PLUGIN_COMMAND}` word-split the command **unquoted**, so a `*`/`?`/`[…]` token
  (e.g. `build *.go`) also underwent pathname expansion against the working
  directory. `set -f` before the dispatch; word-splitting still applies.
  `entrypoint_test.sh` gains a glob regression case asserting the exact argv
  vector `[build, *.go]` (the stub now also logs argv one-per-line, so the test
  proves order/count/boundaries — `ARGS=$*` joins the args and can't catch the
  whole command arriving as a single arg).

- **dotnet plugin — command args no longer glob-expand against the working dir.**
  #361 sweep (after aws-cli #377, gcloud #378, argocd #379). `exec dotnet
  ${PLUGIN_COMMAND}` word-split the command **unquoted**, so a `*`/`?`/`[…]` token
  (e.g. `nuget push bin/Release/*.nupkg`) also underwent pathname expansion
  against the working directory. `set -f` before the dispatch; word-splitting
  still applies. Ships a new `entrypoint_test.sh` (the plugin had none): required
  command, word-split dispatch, working-dir honored, unknown-SDK fail-loud, and
  the glob regression (literal `*` reaches dotnet).

- **argocd plugin — command args no longer glob-expand against the CWD.**
  #361 sweep (after aws-cli #377, gcloud #378). The wrapper word-split
  `${PLUGIN_COMMAND}` **unquoted** in `exec argocd "${flags[@]}" ${PLUGIN_COMMAND}
  "${extra[@]}"`, so a `*`/`?`/`[…]` token (e.g. a `-l` label selector) also
  underwent pathname expansion against the container's working directory. `set -f`
  before the split; word-splitting still applies, and the quoted `flags`/`extra`
  arrays (`--plugin-env` CMP value) are unaffected. Adds a glob regression case to
  `entrypoint_test.sh` (literal `*` reaches argocd).

- **gcloud plugin — command args no longer glob-expand against the workspace.**
  #361 sweep (after aws-cli #377). `exec gcloud ${PLUGIN_COMMAND}
  "${project_args[@]}"` word-split `${PLUGIN_COMMAND}` unquoted, so a `*`/`?`/`[…]`
  also glob-expanded against the workspace (`storage cp *` became the actual
  filenames). `set -f` before the split; word-splitting still applies. Adds a
  glob regression case to `entrypoint_test.sh` (literal `*` reaches gcloud).

- **aws-cli plugin — command args no longer glob-expand against the workspace.**
  Part of the #361 sweep (after helm #359, buf/kubectl/kustomize #360). The
  wrapper word-split `${PLUGIN_COMMAND}` **unquoted** (`exec aws ${PLUGIN_COMMAND}
  …`), so a `*`/`?`/`[…]` in the command also underwent pathname expansion and
  was silently rewritten from whatever files sat in the workspace (e.g. `s3 cp *`
  became the actual filenames). Now runs `set -f` (disable globbing) right before
  the split; word-splitting — the intended behaviour — still applies. Adds
  `entrypoint_test.sh` (new) asserting a literal `*` reaches aws, plus the
  command/profile/region dispatch.

- **Plugin Trivy gate — three signed-off `os-no-fix` baseline exceptions.** After
  the v0.127.0 release re-scan, three OS-package CRITICALs remain with no fix in
  the supported Debian release scanned, each reviewed against the Debian security
  tracker and signed off (`risk_accepted_by: klinux`): `zlib1g` CVE-2023-45853 (7
  plugins — MiniZip not built into the bookworm binary; 90-day window), `libxml2`
  CVE-2026-6653 (lighthouse-ci — DoS, bookworm `postponed`/trixie `no-dsa`;
  30-day), and `openssh-client` CVE-2026-60002 (ansible — client-side UAF,
  bookworm `postponed`/trixie `no-dsa`; 30-day, with #370 tracking pinned
  `known_hosts`). Each lapses the instant Trivy reports a fixed version. No plugin
  image change.

### Changed

- **python plugin → uv 0.13.7, 1 CRITICAL cleared.** The published `:v1` pinned
  `uv==0.5.5`, which carried **GHSA-hq85-5cpj-mr62** (CRITICAL): uv's bundled CA
  store trusted an emSign root whose intermediate CA keys are compromised, fixed
  in uv 0.13.4. Bumped to **0.13.7** (latest). The plugin only uses uv's stable
  surface (`uv sync`, `--frozen`, `--extra`/`--all-extras`, `uv run`), unchanged
  across the jump; `poetry`/`pip` untouched. Trivy `--ignore-unfixed --pkg-types
  os,library` (DB 2026-11-07): **0 CRITICAL** (was 1). New real `smoke_test.sh`:
  asserts uv is 0.13.7, then runs the plugin's uv manager end to end — `uv sync`
  (no lockfile) installs a real dependency and `uv run` executes against it, and
  a committed `uv.lock` is honoured via `uv sync --frozen` — plus a failing user
  command still propagates its exit code.

## v0.127.0 — 2026-11-09

### Changed

- **sonar plugin → Gradle 8.14.6, 2 bouncycastle CRITICALs cleared; OS HIGHs
  patched.** The image bundles a Gradle CLI (one of its three scanner
  front-ends) that shipped 8.10, whose vendored bouncycastle suite
  `bcpg`/`bcprov`/`bcutil` 1.78.1 carried **CVE-2025-14813** and
  **CVE-2026-8763** (both in `bcprov`) — same root cause and fix as the `gradle`
  plugin: bump to 8.14.6 (bundles the BC suite at 1.85), since Gradle resolves
  these jars by exact filename and an in-place swap breaks startup. The
  `maven:3.9-eclipse-temurin-21` base's apt layer now runs `apt-get upgrade`
  (opts into `no_cache: true`), clearing the OpenSSL/`libssl3`, `apt`/`libapt`
  and `libbrotli` HIGHs. Trivy `--ignore-unfixed --pkg-types os,library` (DB
  2026-11-07): **0 CRITICAL** (was 2); HIGH 7 → 2 (bundled `guava`
  CVE-2026-102554 DoS in the gradle + maven distributions, upstream-bound). New
  real `smoke_test.sh`: asserts the BC suite is a single version ≥ 1.85 with no
  1.78.1 survivor, that all three front-ends (gradle 8.14.6 / sonar-scanner /
  maven) still report versions, that the bundled gradle PGP-signs a file for real
  (exercising `bcpg`+`bcprov` with a per-run disposable key), and that the
  entrypoint fails fast (exit 2) with no token.
- **gradle plugin → Gradle 8.14.6, 2 bouncycastle CRITICALs cleared.** The
  bundled Gradle CLI (wrapper fallback) shipped 8.10, whose vendored
  bouncycastle suite `bcpg`/`bcprov`/`bcutil` 1.78.1 carried **CVE-2025-14813**
  and **CVE-2026-8763** (both in `bcprov`). Gradle references these jars by exact
  filename in its internal module registry, so swapping the jar in place breaks
  startup — the fix is a version bump. Gradle 8.14.6 (latest 8.x) bundles the BC
  suite at 1.85, which clears both; staying on 8.x avoids the 9.x major-version
  behaviour change for the legacy wrapperless projects this fallback serves. Real
  projects ship `./gradlew` and are unaffected. Trivy `--ignore-unfixed
  --pkg-types os,library` (DB 2026-11-07): **0 CRITICAL** (was 2); HIGH 10 → 1
  (bundled `guava` DoS CVE-2026-102554, upstream-bound). New real
  `smoke_test.sh`: asserts the BC suite is ≥ 1.85 with no 1.78.1 survivor, then
  runs a real `gradle` build that applies the core `signing` plugin and PGP-signs
  a file (exercising `bcpg`+`bcprov`, not just checking the jar is present) with a
  per-run disposable key, and a failing build exits 1 within a watchdog cap.
- **playwright plugin → npm 11.19.1, 3 `tar` CRITICALs cleared; base pinned by
  digest.** The published `:v1` (`mcr.microsoft.com/playwright:v1.50.0-noble`)
  shipped npm 10.9.2 whose bundled `node-tar` — 6.2.1 directly and 7.4.3 under
  `cacache`/`node-gyp` — all sit below 7.5.19 and carry **CVE-2026-59873**. The
  playwright version is deliberately kept (it must match the browsers baked into
  the image — chromium-1155 — so a bump is a browser/API change, not a CVE fix);
  instead npm is bumped to 11.19.1 (the same npm the node plugin standardised
  on), which bundles a single deduped tar 7.5.22 and clears all three. npm 11
  needs node ^20.17.0 || >=22.9.0 and the image ships node 22.13.1. The base is
  pinned by digest and the apt layer runs `apt-get upgrade`. Trivy
  `--ignore-unfixed --pkg-types os,library` (DB 2026-11-07): **0 CRITICAL** (was
  3). New real `smoke_test.sh`: asserts npm is 11.19.1 and every bundled tar is
  ≥ 7.5.19, then actually runs `playwright test` with the baked chromium — a
  passing project writes JUnit at the pinned `test-results/junit.xml`, and a
  failing test exits 1 within a hard time cap (no false green, no hang). Also
  hardens the entrypoint: the default `html` reporter runs `open: 'on-failure'`,
  which starts a **blocking** `show-report` server that would hang a
  non-interactive job on the first failing test — the entrypoint now forces
  `PLAYWRIGHT_HTML_OPEN=never` (override-respecting), writing the report to disk
  for the artifact instead of serving it. Opts into `no_cache: true`. (#365)
- **node plugin → npm 11.19.1 in the node 20/22 builders, 2 `tar` CRITICALs
  cleared; bases pinned by digest.** The published `:v3` baked node 20/22/24,
  and the npm bundled with node 20 (10.8.2) and node 22 (10.9.8) carried
  `node-tar` 6.2.1 / 7.5.11 — both < 7.5.19 and vulnerable to
  **CVE-2026-59873**. node 24 was already clean (npm 11.19.1 / tar 7.5.22), so
  the node 20 and 22 builder stages are bumped to that **same** npm 11.19.1,
  which bundles tar 7.5.22; pinning the identical npm keeps the npm↔tar API
  aligned (npm 11 expects tar 7, so surgically swapping only tar would cross
  tar's 6→7 break under npm 10). All five bases (node 20/22/24-bookworm-slim,
  `oven/bun:1.4.0-slim`, `debian:bookworm-slim`) are now pinned by digest, and
  the final stage runs `apt-get upgrade`. Trivy `--ignore-unfixed --pkg-types
  os,library` (DB 2026-11-07): **0 CRITICAL** (was 2). Residual HIGH are
  npm-bundled JS deps (brace-expansion, undici, minimatch, …) — upstream-bound,
  gate-tracked; the unfixed-in-bookworm OS findings (sqlite3, linux-libc-dev)
  stay for the separate trixie migration. The smoke now asserts the npm-bundled
  `tar` is ≥ 7.5.19 in all three majors. Opts into `no_cache: true`. (#364)
- **semgrep plugin → semgrep 1.184.0 (alpine 3.23.8, Python 3.12), 3 CRITICALs
  cleared by the upstream bump.** The published `:v1` (`semgrep/semgrep:1.96.0` on
  alpine 3.20.3) carried the OS OpenSSL `libcrypto3`/`libssl3` **CVE-2026-31789**
  and, in semgrep's own Python venv, `certifi` **GHSA-6q48-6c7w-9gw2**. Bumped the
  base to `semgrep/semgrep:1.184.0` pinned by digest: alpine 3.23.8 already ships
  the patched OpenSSL and the image bundles `certifi` 2026.10.23 (≥ the 2026.10.18
  fix), so **all three CRITICALs clear with no pip/apk surgery** — `apk upgrade`
  (+ `no_cache: true`) only keeps the OS layer fresh against drift. semgrep is a
  scanner, so the engine/rules bump is desirable; the wrapper **contract** (SARIF
  output, `--metrics=off`, `--baseline-commit`, the jq severity gate that keeps the
  full report while the threshold only sets the exit code) is unchanged and
  smoke-proven. Trivy `--pkg-types os,library` (DB 2026-11-07): **0 CRITICAL, 0
  HIGH**. New real `smoke_test.sh` (fully offline, local rule files under
  `--network none`): asserts semgrep is 1.184.0 and `certifi` ≥ 2026.10.18; a bad
  `fail-on` exits 2; an error-severity finding gates `fail-on=error` (exit 1) while
  `fail-on=none` exits 0 **with the finding still in the SARIF** (the gate never
  drops findings); a clean tree exits 0 with an empty report; a warning-severity
  finding does not gate `fail-on=error` but does gate `fail-on=warning` (exercising
  the jq `ruleId`→level resolution, since semgrep does not stamp `.level` per
  result); a broken `--config` propagates loud (exit ≥ 2); and `--baseline-commit`
  reports only findings new since a commit. (#363)
- **liquibase plugin → alpine `apk upgrade` + `lpm` removed, 2 CRITICALs cleared
  (liquibase version unchanged).** The published `:v1` (`liquibase/liquibase:
  4.31-alpine`) carried the OS OpenSSL `libcrypto3`/`libssl3` **CVE-2026-31789**
  and, in `/liquibase/bin/lpm` (the Liquibase **Package Manager**, a Go binary on
  an old Go), stdlib **CVE-2025-68121**. Pinned the base by digest + `apk upgrade`
  (clears the OpenSSL CRITICAL) and **removed `lpm`** — the plugin only ever runs
  `liquibase` (status/validate/update-sql/update), never `lpm` (a separate CLI for
  installing extensions). **The liquibase version is deliberately NOT bumped**: it
  is a schema-migration tool and both CRITICALs are cleared without touching it, so
  its SQL/changelog behaviour is unchanged (no gratuitous migration-tool churn).
  Trivy `--pkg-types os,library` (DB 2026-11-07): **0 CRITICAL**; HIGH = bundled
  Java JARs (jackson/JDBC) — upstream-bound, gate-tracked. New real `smoke_test.sh`
  (fully offline, `offline:` JDBC URL): asserts liquibase is 4.31.1 and `lpm` is
  gone, the entrypoint guards (missing/non-whitelisted command, rollback
  forward-only, missing URL, missing changelog) all exit 2, `validate` passes a
  well-formed changelog and fails a malformed one, and `update-sql` generates the
  expected DDL. Opts into `no_cache: true`. (#362)

### Fixed

- **buf / kubectl / kustomize plugins — command args no longer glob-expand against
  the workspace.** These wrappers word-split a user-supplied command/args by
  leaving the expansion **unquoted** (`exec buf ${PLUGIN_COMMAND}`,
  `kubectl … ${PLUGIN_COMMAND}`, `kubectl apply … ${PLUGIN_EXTRA_ARGS}`), which
  also subjected `*`/`?`/`[…]` to pathname expansion — so a command containing a
  glob was silently rewritten from whatever files happened to be in the workspace
  (e.g. a `--set` value or a path). Each now runs `set -f` (disable globbing) right
  before the split; word-splitting — the intended behaviour — still applies.
  Regression tests assert a literal `*` reaches the tool (the kubectl/kustomize
  mock argv logs and the buf smoke). The same class was found in more wrappers
  (`aws-cli`, `gcloud`, `argocd`, `dotnet`, `go`, and some extra-args handling) and
  is tracked separately for a wider audit. (helm was already fixed in #359.)

### Changed

- **helm plugin → helm v3.22.1 + alpine 3.24.4, Go CRITICALs cleared; download
  checksum-verified + architecture-aware.** The published `:v1` built on the
  now-EOL `alpine:3.20` and `curl`'d helm v3.16.2 (old Go + grpc →
  **CVE-2025-68121** + **CVE-2026-33186**) **with no integrity check**, amd64-only.
  Bumped helm to **v3.22.1** (go1.26.9), pinned the base `alpine:3.24.4` + `apk
  upgrade`, and the download is now **architecture-aware** (`TARGETARCH`
  amd64/arm64) and **verified against the get.helm.sh sha256**. **Also installs
  helm-diff** (`v3.15.15`, pinned + checksum-verified + architecture-aware, into
  `HELM_PLUGINS`) — the advertised `diff upgrade` command is an **external plugin**
  that **wasn't in the image**, so it failed with `unknown command "diff"`; the
  smoke now proves `helm diff` is recognized. Trivy `--pkg-types os,library` (DB
  2026-11-07): **0 CRITICAL**; HIGH **→ 17** (`x/net` + stdlib across helm and the
  helm-diff binary, which is built on an older Go — all upstream-bound,
  gate-tracked). **Security fix:** `${PLUGIN_COMMAND}` was word-split **unquoted**,
  so a `*`/`?`/`[…]` would also glob-expand against the workspace and silently
  rewrite args — now split with `read -a` (word-split without globbing). Pinned
  Helm 3 (security fixes to 2027-02-10); the Helm 4 migration is tracked in #349.
  **Shared kubeconfig fix**
  (this plugin mirrors kubectl/kustomize): the base64 detection used a byte-window
  grep and the token/cert config was written to a fixed `/tmp` path then `chmod`'d
  — now it's materialised into a fresh `mktemp /tmp/gocdnext-kubeconfig.XXXXXX`
  (0600, `/tmp`-anchored so `$TMPDIR` can't redirect it) written by redirection,
  and base64 is distinguished by scanning the **whole** decoded file for
  `apiVersion` (this image has no kubectl, so `kubectl config view` isn't
  available; helm validates the config when it runs). New `entrypoint_test.sh`
  (guards + kubeconfig 0600/fresh-path/content for file/base64/base64-behind-a-
  comment/literal) and a real `smoke_test.sh` (fully offline): asserts v3.22.1, a
  missing command exits 2, and `helm template` renders a local chart. Opts into
  `no_cache: true`. (#359)
- **goose plugin → goose v3.29.0 + Go 1.27 + alpine 3.24.4, 3 CRITICALs cleared.**
  The published `:v1` built `goose@v3.27.0` with `golang:1.25` on `alpine:3.21`:
  the binary bundled vulnerable deps — pgx/v5 **CVE-2026-33815** + **CVE-2026-33816**
  and grpc **CVE-2026-33186** (all CRITICAL). Bumped goose to **v3.29.0** (via `go
  install`, content-addressed; pgx ≥5.9.0, grpc ≥1.79.3), builder to **golang:1.27**
  (pinned), base to **alpine:3.24.4** (pinned) + `apk upgrade`. Trivy `--pkg-types
  os,library` (DB 2026-11-07): **0 CRITICAL**; HIGH **→ 1** (`golang.org/x/net` in
  the binary — upstream-bound, gate-tracked). **Behavioral note** (the v3.27→v3.29
  span includes v3.28): the schema of a **newly created** `goose_db_version`
  tracking table changed for two advertised drivers — ClickHouse now orders by
  `version_id`, and MySQL/TiDB `tstamp` is `DATETIME` instead of `TIMESTAMP`.
  **Existing tables are not altered**, so running pipelines are unaffected; only
  tables created from first use on the new version differ. New real
  `smoke_test.sh` (fully offline): asserts the binary is v3.29.0, the entrypoint
  guards (missing command, a non-whitelisted command, `down`/`redo` forward-only,
  missing `GOOSE_DBSTRING`, missing dir) all exit 2, `validate` passes on a
  well-formed migration and fails on a malformed one, and the **core flow** runs
  against a real driver — `up` applies a migration to a SQLite DB in the workspace
  and `status` then reports it applied. Opts into `no_cache: true`. (#358)
- **kustomize plugin → kustomize 5.8.3 + kubectl v1.37.2 + alpine 3.24.4, stdlib
  CRITICALs cleared; downloads checksum-verified + architecture-aware.** The
  published `:v1` built on the now-EOL `alpine:3.20` and `curl`'d **two** binaries
  with **no integrity check**, amd64-only: kustomize 5.4.3 and kubectl v1.31.1,
  both on an old Go (**CVE-2025-68121**, ×2). Bumped to **kustomize 5.8.3** +
  **kubectl v1.37.2** (both patched Go), pinned the base `alpine:3.24.4` + `apk
  upgrade`, and both downloads are now **architecture-aware** (`TARGETARCH`
  amd64/arm64) and **verified against the upstream sha256** (kustomize
  `checksums.txt` / `dl.k8s.io`). **Also installs Helm** (`v3.22.1`, pinned +
  checksum-verified + architecture-aware, go1.26.9) — `enable_helm` was advertised
  (`kustomize build --enable-helm` to inflate `helmCharts:`) but **Helm wasn't in
  the image**, so the feature was broken; the smoke now renders a local chart to
  prove it. Trivy `--pkg-types os,library` (DB 2026-11-07): **0 CRITICAL**; HIGH
  **→ 9** (stdlib/`x/net`/`x/text` across the three binaries — upstream-bound,
  gate-tracked). (Published `:v1` stays `linux/amd64` fleet-wide.) **Compat:** the
  plugin's **wrapper contract** (inputs + apply/build/diff/validate) is preserved,
  but kustomize `5.4.3 → 5.8.3` includes render fixes (e.g. namespace propagation
  for Helm), so **rendered manifests may legitimately change**; and bundled kubectl
  is now v1.37.2 — supported within **±1 minor** of the API server (core verbs work
  wider; operators needing an exact match derive this image).
  **Shared kubeconfig fix** (this plugin mirrors kubectl/helm): the entrypoint's
  base64 detection used a byte-window grep and the config was written to a fixed
  `/tmp` path then `chmod`'d — now the token/cert config is validated whole via
  `kubectl config view` and materialised into a fresh `mktemp
  /tmp/gocdnext-kubeconfig.XXXXXX` (0600, anchored to `/tmp` so `$TMPDIR` can't
  redirect it) written by redirection. New real `smoke_test.sh` (fully offline):
  asserts kustomize 5.8.3 + kubectl v1.37.2, a missing path fails, `build` renders
  (namePrefix), `images:` rewrites a tag, and `envsubst:` substitutes a `${VAR}`;
  `entrypoint_test.sh` gains a kubeconfig section asserting 0600 at a fresh
  `/tmp`-anchored path for file/base64/literal. Opts into `no_cache: true`. (#357)
- **kubectl plugin → kubectl v1.37.2 + alpine 3.24.4, stdlib CRITICAL cleared;
  download now checksum-verified + architecture-aware.** The published `:v1` built
  on the now-EOL `alpine:3.20` and `curl`'d kubectl v1.31.1 (built on an old Go →
  **CVE-2025-68121**) **with no integrity check**, hardcoded amd64. Bumped kubectl
  to **v1.37.2** (latest stable, patched Go), pinned the base `alpine:3.24.4` +
  `apk upgrade`, and the download is now **architecture-aware (`TARGETARCH`,
  amd64/arm64)** and **verified against the official dl.k8s.io sha256**. (The
  published `:v1` stays `linux/amd64` — `plugins.yml` publishes amd64 fleet-wide;
  this Dockerfile builds correctly for arm64 once multi-arch publishing returns.)
  Trivy `--pkg-types os,library` (DB
  2026-11-07): **0 CRITICAL**; HIGH **40 → 3** (`x/net`/`x/text` in the kubectl
  binary — upstream-bound, gate-tracked). NB: kubectl is supported within ±1 minor
  of the API server; core verbs work across a wider range, and operators needing an
  exact match derive this image and re-pin kubectl. **Two entrypoint fixes the new
  smoke exposed:** (1) base64-kubeconfig detection used a byte-window grep that
  could never match `apiVersion` (and would miss keys behind a leading comment),
  so a valid base64 `kubeconfig:` was silently written as literal and broke — now
  the decoded file is validated as a whole by `kubectl config view --kubeconfig`;
  (2) the kubeconfig (tokens/certs) was written to a FIXED path (`/tmp/gocdnext-
  kubeconfig`) and `chmod 0600`'d afterward — but a preexisting/permissive file at
  that path keeps its mode (redirection inherits the existing inode's mode), so
  "0600 from the first byte" wasn't guaranteed. It's now materialised into a fresh
  `mktemp` file (0600, unique) **anchored to `/tmp`** (`mktemp
  /tmp/gocdnext-kubeconfig.XXXXXX` — a bare `mktemp` honours `$TMPDIR`, which a job
  could point at a persisted `/workspace` volume and leak the tokens/certs),
  written via redirection (not `cp`, which copies the source's mode), so the
  private mode holds with no window and no path reuse. New real `smoke_test.sh` (fully offline):
  asserts v1.37.2, a missing command exits 2, `kubectl kustomize` renders, `create
  --dry-run=client` emits an object while a `kind`-less manifest fails client-side,
  and base64 (incl. behind a long comment), literal, and file kubeconfigs all
  round-trip through `config current-context`. Opts into `no_cache: true`. (#356)
- **buf plugin → bufbuild/buf 1.75.0 + alpine 3.24.4, OpenSSL/Go CRITICALs
  cleared.** The published `:v1` used `bufbuild/buf:1.47`: the binary was built on
  an old Go + grpc (**CVE-2025-68121**, **CVE-2026-33186**) on an Alpine carrying
  the OpenSSL `libcrypto3`/`libssl3` **CVE-2026-31789** (CRITICAL). Bumped the base
  to **1.75.0** (pinned by digest; its binary is built on go1.27.3, on Alpine 3.24)
  + `apk upgrade`. Trivy `--pkg-types os,library` (DB 2026-11-07): **0 CRITICAL**;
  HIGH **93 → 1** (only `golang.org/x/net` in the buf binary — upstream-bound,
  gate-tracked). The plugin's **wrapper contract** (the `command`/`working-dir`
  inputs and lint/breaking/generate subcommands) is preserved; note this is a
  28-minor jump, so lint/breaking **analyses evolved** — a pipeline's findings may
  legitimately change (gain or lose). New real `smoke_test.sh` (offline): asserts
  the binary is v1.75.0, a missing command exits 2, `buf lint` passes clean / fails
  (non-zero, naming the rule) on a violation, `buf breaking --against
  .git#branch=main` detects a deleted field against a disposable git repo
  (exercising git + the entrypoint's `safe.directory` + multi-arg word-split), and
  `buf generate` runs a local offline plugin to completion. Opts into `no_cache:
  true`. (#355)
- **gitleaks plugin → gitleaks v8.30.1 built on Go 1.27 + alpine 3.24.4, stdlib
  CRITICAL cleared.** The published `:v1` used the upstream `zricethezav/gitleaks:
  v8.21.2` image (binary built on go1.22.8 → **CVE-2025-68121**) on alpine 3.19,
  whose OS packages (git/openssh/musl) added HIGHs. Rather than the upstream image
  (whose binary still lagged on go1.24.13), **build v8.30.1 from source on
  golang:1.27** (`go install`, content-addressed; version set via `-ldflags`) on a
  pinned **alpine:3.24.4** + `apk upgrade`. Trivy `--pkg-types os,library` (DB
  2026-11-07): **0 CRITICAL**; HIGH **42 → 14** (the 23 stdlib HIGHs cleared by
  go1.27; the remaining 14 — `golang.org/x/crypto`/`x/text`/`klauspost/compress` —
  are gitleaks' pinned deps, upstream-bound, gate-tracked). `gitleaks detect` and
  its flags are unchanged in v8.30.1 (verified — no deprecation warning). New real
  `smoke_test.sh` (offline — rules are embedded): asserts the binary is v8.30.1, a
  planted secret is detected (exit-code 1 → exit 1 with findings in the JSON
  report), advisory mode (exit-code 0) reports but passes, and a clean workspace
  passes. Opts into `no_cache: true`. (#354)
- **osv-scanner plugin → osv-scanner v2.7.0 + Go 1.27 + alpine 3.24.4, CRITICAL
  cleared.** The published `:v1` built `osv-scanner@v2.0.0` with `golang:1.25` on
  `alpine:3.21`: the binary bundled grpc v1.71.0 (**CVE-2026-33186**, CRITICAL)
  and the OS carried OpenSSL/musl/zlib HIGHs. Bumped osv-scanner to **v2.7.0**
  (via `go install`, content-addressed by the Go checksum DB; grpc ≥1.79.3),
  builder to **golang:1.27** (pinned by digest), and base to **alpine:3.24.4**
  (pinned) + `apk upgrade`. Trivy `--pkg-types os,library` (DB 2026-11-07): **0
  CRITICAL**; HIGH **62 → 1** (only `golang.org/x/net`, upstream-bound — v2.7.0 is
  the latest release — tracked by the gate). New real `smoke_test.sh`: asserts the
  binary is v2.7.0, a no-lockfile workspace is a clean pass with a parser-valid
  empty SARIF (offline), and a lockfile pinning a known-vulnerable `lodash` is
  detected (fail-on=any → exit 1 with findings in the SARIF; fail-on=none → exit 0
  report-only, findings retained). Opts into `no_cache: true`. (#353)
- **nuclei plugin → nuclei v3.11.1 + yq v4.54.2 + alpine 3.24.4, 4 CRITICALs
  cleared.** The published `:v1` bundled `projectdiscovery/nuclei:v3.3.2` (built
  on Go 1.21.13) carrying stdlib CVE-2025-68121, go-git CVE-2025-21613, and
  kin-openapi GHSA-r277-6w6q-xmqw; a `yq` v4.44.3 binary with stdlib
  CVE-2025-68121; and the now-EOL `alpine:3.20` runtime. Bumped nuclei to
  **v3.11.1** (pinned by digest, go1.26.5, deps patched), **yq to v4.54.2** (now
  downloaded with a **pinned sha256** matching yq's published checksums — a
  floating download was a supply-chain hole), and the base to **alpine:3.24.4**
  (pinned) + `apk upgrade`. Trivy `--pkg-types os,library` (DB 2026-11-07): **0
  CRITICAL** (the goal, 4 → 0); **27 HIGH remain in the nuclei binary**
  (stdlib/kin-openapi/grpc/go-git/x-net/…) and are **upstream-bound** — v3.11.1 is
  the latest upstream release, so they clear only when ProjectDiscovery rebuilds;
  the weekly Trivy gate tracks them. Templates are **immutably pinned** to the
  `v10.4.5` commit (`e5a0fba…`, verified at build — a moved tag fails the build)
  and baked, never updated at runtime. The entrypoint test (14 groups) and the
  real smoke (now `--no-cache`; boots a target, runs the baseline scan **and** an
  OpenAPI-spec-driven scan) pass on the new engine. Opts into `no_cache: true`.
  (#352)
- **slack plugin → Go 1.27 toolchain + alpine 3.24.4, stdlib CRITICAL cleared;
  webhook no longer logged on error.** The published `:v1` built the reference
  Go binary with `golang:1.23-alpine` (stdlib carrying Go CVE-2025-68121) on the
  now-EOL `alpine:3.20` runtime. Bumped the build stage to **golang:1.27**
  (pinned by digest, go1.27.3 — patched stdlib) and the runtime to
  **alpine:3.24.4** (pinned) + `apk upgrade`. Trivy `--pkg-types os,library`:
  **0 CRITICAL, 0 HIGH**. **Security:** on a failed POST the plugin used to print
  the `net/http` error, which echoes the full webhook URL — whose path carries
  the secret token; it now scrubs the error (operation + host-level cause only,
  with a belt-and-suspenders exact-string redaction), so the token stays out of
  the log even if the job didn't route the webhook through `secrets:`. New Go unit
  tests (`main_test.go`, run via `entrypoint_test.sh`) cover the scrub across
  `url.Error`/wrapped/plain shapes, and a real `smoke_test.sh` posts to an
  `example.invalid` webhook with a token in the path, asserting the binary
  reaches the network (not a panic), the token never appears in the log, and a
  missing webhook exits 2. Opts into `no_cache: true`; build adds `-trimpath`.
  (#351)
- **cloudflare-pages plugin → wrangler 4.158.0, Go/esbuild CRITICALs cleared.**
  The published `:v1` was built on a floating `node:22-alpine` with
  `wrangler@3`, whose bundled `esbuild` (built on Go 1.20.4) carried the
  Go-stdlib CVE-2024-24790 and CVE-2025-68121, and whose floating base could
  drift to an npm with a vulnerable `tar`. Pinned the base by digest
  (`node:22-alpine`, Alpine 3.24, npm `tar` 7.5.22) + `apk upgrade`, and bumped
  wrangler to **4.158.0** (ships esbuild 0.28.x on a patched Go). Deps now
  install with `npm ci` from a **committed `package-lock.json`** so the npm
  dependency tree is locked/reproducible and the gate scans a frozen tree (the
  OS layer is not bit-reproducible — `apk upgrade` hits mutable repos, pinned by
  the FROM digest + weekly gate). Trivy `--pkg-types os,library`: **0 CRITICAL,
  0 HIGH**. The wrangler **v3 → v4 major** keeps the plugin surface (`wrangler
  pages deploy <dir> --project-name --branch`) unchanged; token/account continue
  to ride env (never argv). Sets `WRANGLER_SEND_METRICS=false` so a CI job never
  phones home (no deviceId/telemetry). New real `smoke_test.sh` (points
  `CLOUDFLARE_API_BASE_URL` at `example.invalid`, runs with `--branch` +
  `WRANGLER_LOG=debug`, and asserts wrangler hits the exact Pages projects API
  endpoint — not a generic fetch failure — recognises `--branch`, keeps the
  token out of the log, and reports telemetry disabled) and `entrypoint_test.sh`
  (mocks wrangler, capturing argv to prove the token and account id never reach
  argv and every required-input guard fails fast). Opts into `no_cache: true`.
  (#350)
- **cosign plugin → cosign v3.1.4, Go CRITICALs cleared.** The published `:v1`
  shipped the cosign v2.4.1 binary (built on an old Go), carrying the Go-stdlib
  CVE-2025-68121 and grpc CVE-2026-33186; the base was also the now-EOL
  `alpine:3.20`. Bumped the binary to **v3.1.4** (pinned by digest, built with Go
  1.27.1 — Trivy on the binary: 0 CRITICAL) and the base to **alpine:3.24.4**
  (supported, pinned) + `apk upgrade`. Trivy `--pkg-types os,library`: **0
  CRITICAL**. **cosign v2 → v3 is a major release and may be breaking** (bundle
  format / defaults) for consumers that parse its output — but the plugin's
  surface is unchanged: `sign` / `verify` / `attest` / `login` and the flags it
  passes (`--key`, `--certificate-identity`, `--certificate-oidc-issuer`,
  `--predicate`, `--type`, `--yes`; `COSIGN_PASSWORD` via env) all still exist.
  Opts into `no_cache: true`. Wrapper inputs unchanged (`@v1`; key password via
  env, never on argv). New real `smoke_test.sh`: the binary is v3.1.4 and, using
  an **ephemeral local keypair** (no interactive OIDC), each action the plugin
  drives — `verify` / `sign` / `attest` with `--key` (+ `COSIGN_PASSWORD`) and
  `login` — runs the real entrypoint and reaches cosign, failing on the
  deterministic `example.invalid` registry-DNS lookup (not a parse error), with
  the key passphrase and login password asserted absent from the log/argv.
- **helm-push plugin → alpine/helm 3.22.1, Go CRITICALs + brotli cleared.** The
  published `:v1` was built on `alpine/helm:3.16.2`, whose `helm` binary (old Go)
  carried the Go-stdlib CVE-2025-68121 and grpc CVE-2026-33186, on an Alpine with
  the brotli-libs CVE-2026-111497 (CRITICAL). Bumped the base to **3.22.1**
  (pinned by digest, Go 1.26.9, Alpine 3.24) + `apk upgrade`. Trivy `--pkg-types
  os,library`: alpine **0**, helm binary **0 CRITICAL** (2 HIGH remain —
  `golang.org/x/net` CVE-2026-78661 + stdlib CVE-2026-111943, baked into the
  upstream helm binary, upstream-bound until `alpine/helm` rebuilds on Go
  1.26.10+/x-net 0.62.0; HIGH is observation-only per the gate policy). Stays on
  the **Helm 3** line (not 4.x, a breaking major) — the plugin surface (`helm
  package` / `push` / `registry login` and its flags) is unchanged. **Helm 3
  reaches security EOL on 2026-11-11**; a Helm 4 migration is tracked in #349.
  Opts into `no_cache: true`. **Security fix:** the chartmuseum/nexus backends no
  longer pass `--user u:p` on the curl argv (visible via `/proc/<pid>/cmdline`) —
  credentials now go into a 0600 `--config` file, escaped for curl's config
  grammar so a password can't inject a second option, shredded on exit. New
  `smoke_test.sh` (packages a chart, drives oci login + oci push + chartmuseum +
  nexus to the `example.invalid` DNS boundary) and `entrypoint_test.sh` (mocks
  `helm`/`curl`, capturing argv to prove the password never reaches argv and the
  auth config is a single well-formed line). (#348)

## v0.126.0 — 2026-11-07

### Changed

- **Plugin Trivy gate hardening.** The scheduled gate (added in v0.125.0) gained:
  finding de-duplication by identity (so the per-target aggregate matches the
  canonical list); OS-vs-binary classification taken strictly from Trivy's report
  `Class` (`os-pkgs`/`lang-pkgs`), with `trivy_target` optional for OS findings
  (whose Trivy target is a volatile image+distro string) and required for
  binary/library findings; a hard fail on an unknown/missing `Class`; and a new
  **`os-no-fix`** exception class — a narrow, signed-off, CRITICAL-only, ≤90-day
  cover for an OS-package CRITICAL with no upstream fix that lapses the instant
  Trivy reports a fix (`emergency` stays the only cover for a CRITICAL that has a
  fix or is non-OS). Gate tooling only; no plugin image change.
- **trivy plugin → Trivy 0.76.2, 5 → 0 CRITICAL.** The published `:v1` bundled
  Trivy 0.56.2, which carried 5 CRITICAL: Alpine OpenSSL (`libcrypto3`/`libssl3`
  CVE-2026-31789) and the Trivy Go binary's deps (`go-git` CVE-2025-21613,
  `grpc` CVE-2026-33186, Go-stdlib CVE-2025-68121). Bumped to **0.76.2** (pinned by
  digest — its binary bundles the patched deps) + `apk upgrade` (clears the OS
  packages). Trivy `--pkg-types os,library`: **0 CRITICAL** (was 5; no residual).
  The binary bump also moves the **embedded misconfig checks** forward with it.
  Also hardened the `config` path so those embedded checks are *actually* used:
  `--skip-check-update` alone still reused a check bundle sitting in the (persisted)
  cache, so `config` scans now run against a **fresh, isolated cache dir** (the CVE
  DB isn't used by config) — forcing the embedded fallback regardless of what's on
  disk, without disturbing the shared `TRIVY_CACHE_DIR`. And since a `config` scan
  needs no network, it now also passes `--skip-version-check` + `--disable-telemetry`
  (genuinely offline, no skew). Opts into `no_cache: true` for OS currency. Wrapper
  inputs unchanged (`@v1`; registry creds via `TRIVY_USERNAME`/`PASSWORD`, off argv).
  New real `smoke_test.sh`: the binary is 0.76.2; a `config` scan flags a privileged
  pod (embedded checks, **no skew error**) and passes a clean dir — and a dedicated
  case proves it uses **embedded checks even against a pre-warmed on-disk cache**; an
  `fs` scan detects a known CVE (lodash 4.17.4 / CVE-2019-10744) and passes a clean
  dir; the wrapper arg wiring stays covered by `entrypoint_test.sh`. **Note:**
  `apk upgrade` uses Alpine's mutable repos, so the OS set is patched at build time,
  not byte-identical; the FROM digest pins the base layer and the weekly Trivy gate
  catches drift.

- **vercel plugin → Vercel CLI v65.12.1 + pinned tree, 7 → 0 CRITICAL.** The
  published `:v1` bundled Vercel CLI v37, whose deps carried 7 CRITICAL: an
  **esbuild binary built on Go 1.18.3** (CVE-2023-24538/24540, CVE-2024-24790,
  CVE-2025-68121) and three copies of vulnerable **node-tar** (CVE-2026-59873).
  Bumped the CLI to **v65.12.1** (modern esbuild) and pinned node-tar to the
  patched 7.5.x via an `overrides` (a patch-level bump within tar 7.x — one
  transitive copy lagged at 7.5.11). The CLI is installed from a **committed
  `package.json` + `package-lock.json` via `npm ci`**, so the whole transitive
  tree is pinned + integrity-verified across `no_cache` rebuilds. Base pinned by
  digest (`node:22-alpine` = supported Alpine 3.24) + `apk upgrade`. Trivy
  `--pkg-types os,library`: **0 CRITICAL** (was 7; no residual). **The wrapper
  contract is preserved, but Vercel CLI v37→v65 crosses many majors and may be
  breaking** for pipelines that parse the CLI's output — the plugin only runs
  `vercel deploy --yes --global-config … [--prod] [--prebuilt]`, and those flags
  all still exist. Opts into `no_cache: true` for OS currency. Wrapper inputs
  unchanged (`@v1`). **Token hardening:** v65 reads `VERCEL_TOKEN` from the env, so
  the entrypoint now writes the token to a `0600` `auth.json` (`--global-config`)
  **and unsets `VERCEL_TOKEN`**, keeping the secret off both argv and the deploy
  process env; the prebuilt catalog example does the same (and is bumped off the
  vulnerable `vercel@37` to `@65.12.1`). New real `smoke_test.sh`: the CLI is
  v65.12.1 and the **real entrypoint** given a bogus token authenticates **from the
  file** and fails with the CLI's stable "The specified token is not valid" (not a
  module/parse error) for both preview and `--prod` — proving the deploy path
  (incl. the overridden tar) loads and the file-based auth is actually used. **Note:** `apk upgrade` uses Alpine's mutable repos, so the OS set is
  patched at build time, not byte-identical; the FROM digest pins the base layer
  and the weekly Trivy gate catches drift.

- **argocd plugin → argocd CLI v3.6.1 + checksum-verified, 6 → 0 CRITICAL.** The
  published `:v1` bundled the argocd CLI v2.13.1, whose Go binary carried 6
  CRITICAL (argo-cd CVE-2025-47933 / CVE-2025-55190 / CVE-2026-77459, go-git
  CVE-2025-21613, grpc CVE-2026-33186, Go-stdlib CVE-2025-68121) — and it was
  downloaded with **no checksum verification**. Bumped the CLI to **v3.6.1** (built
  with Go 1.27.3, bundling the patched deps; Trivy on the binary: 0 CRITICAL) and
  the download is now **sha256-verified** against the release's published checksum.
  Base bumped `alpine:3.20` → **`alpine:3.24.4`** (pinned by patch+digest): 3.20
  went EOL 2026-04-01 and an unsupported base stops receiving security updates (and
  degrades scanner coverage — "OS version is no longer supported"), which
  `apk upgrade` can't fix. Trivy `--pkg-types os,library`: **0 CRITICAL** (was 6; no
  residual). **The wrapper's contract is preserved, but argocd v2→v3 is a major CLI
  release that may be breaking for output consumers:** v3 defaults the CLI's
  log/error output to **JSON** (it was plain text in v2), so a pipeline that greps
  the plugin's stdout/stderr may need updating — see the
  [Argo CD v3 upgrade notes](https://argo-cd.readthedocs.io/en/release-3.0/operator-manual/upgrading/overview/).
  The plugin's own surface is unchanged: every subcommand it drives (`app sync` /
  `wait` / `rollback`) and flag it passes (`--insecure`, `--server-crt`,
  `--grpc-web`, `--plugin-env`) still exists, and the relevant sync/rollback/wait/
  set gRPC calls stay wire-compatible v2.13↔v3.6. Opts into `no_cache: true` for OS
  currency. Wrapper inputs unchanged (`@v1`; token stays env-only). New real
  `smoke_test.sh`: the binary is v3.6.1 and the **real entrypoint** run against a
  dead endpoint reaches a genuine connection failure (not a parse error) for both
  `app sync` and `app set` + `plugin_env` — proving the v3 CLI still accepts the
  wrapper's commands/flags; the wrapper arg/token handling stays covered by
  `entrypoint_test.sh`. **Note:** `apk upgrade` uses Alpine's mutable repos, so the
  OS set is patched at build time, not byte-identical; the FROM digest pins the base
  layer and the weekly Trivy gate catches drift.

- **gravitee plugin → patched base + yq 4.54.2, 12 → 0 fixable CRITICAL.** The
  published `:v1` carried fixable CRITICAL because its apt layer was cache-frozen
  with stale OpenSSL/GnuTLS and a yq binary built on an old Go. Base pinned by
  digest (`python:3.9-slim-bookworm@sha256:a02e9c5…`) with `apt-get upgrade`
  applying Debian security backports at build time (clears libssl3/openssl
  CVE-2026-31789 and libgnutls30 CVE-2026-33845/CVE-2026-42010); yq bumped
  `v4.44.3` → `v4.54.2` (built with Go 1.27.3, clearing the Go-stdlib
  CVE-2025-68121). **Python stays on 3.9** — the graviteeio-cli fork targets
  CPython 3.7–3.9, and none of the CRITICAL were Python-version-bound, so no
  gio-breaking bump. The **entire Python tree is now hash-locked**: a committed
  `requirements.txt` (the fork wheel's URL + every transitive dep, each with
  sha256) installed via `pip --require-hashes`, so `no_cache` rebuilds resolve the
  exact same tree. Trivy: **12 CRITICAL total (10 fixable) → 2 total (0 fixable)**.
  The 2 residual are the unfixed Debian OS CVEs (`libsqlite3-0`, `zlib1g`) handled
  in the fleet-wide no-fix baseline triage. Opts into `no_cache: true` so the
  publish build can't re-import the stale OS layer. Wrapper inputs unchanged
  (`@v1`; token still env-only, never on argv). New real `smoke_test.sh`: on the
  built image, `gio` runs on the patched base, the bumped `yq` performs the exact
  deep-merge (`*+`, array concat) and overwrite (`*= load()`, array replace) the
  entrypoint relies on, a real offline `gio apim apis definition lint` reports a
  clean definition, and the bundled `gravitee-validate` linter passes a locked-down
  definition and BLOCKS an open one. **Note:** `apt-get upgrade` uses Debian's mutable repos, so the OS set
  is patched at build time, not byte-identical; the FROM digest pins the base layer
  and the weekly Trivy gate catches drift.

- **lighthouse-ci plugin → Node 22 + current Chromium, 280 → 0 fixable CRITICAL.**
  The published `:v1` carried ~280 CRITICAL because its apt layer had been cached
  at Chromium 149 and never refreshed (a browser image is real exposure). Base
  bumped `node:20-bookworm-slim` → `node:22-bookworm-slim` **pinned by digest**,
  with `apt-get upgrade` applying Debian security backports at build time (Chromium
  **156** now, OS packages current). LHCI bumped 0.14.0 → 0.16.0, which clears the
  node-tar DoS (CVE-2026-59873): 0.14.x pulled vulnerable node-tar 6.2.1
  transitively, while 0.16.0 switched to the maintained `modern-tar`. LHCI is
  installed from a **committed `package.json` + `package-lock.json` via `npm ci`**,
  so the entire transitive tree is pinned and reproducible (a plain `npm install`
  would let it float on any cache miss). Trivy `--ignore-unfixed`: **0 CRITICAL**
  (was 280). The **4 residual CRITICAL are all unfixed Debian OS CVEs**
  (`libglib2.0-0`, `libsqlite3-0`, `libxml2`, `zlib1g` — fix-deferred/won't-fix,
  fleet-wide), handled in the fleet-wide no-fix baseline triage, not here.
  **Durable freshness:** the plugin opts into `no_cache: true` (new `nocache` step
  in `plugins.yml`), so the publish build rebuilds it from scratch and the registry
  build cache can't re-import a stale Chromium/apt layer on a release that didn't
  touch the Dockerfile; the `smoke_test.sh` build is `--no-cache` for the same
  reason. Wrapper inputs unchanged (`@v1`). New real `smoke_test.sh`: bundled
  Chromium runs headless against a local static page, `lhci collect` writes a report
  and `lhci assert` gates (passes a satisfiable budget, fails a breached
  `first-contentful-paint`). **Note:** `apt-get upgrade` pulls Debian's mutable
  security repos, so the OS set is patched at build time, not byte-identical; the
  FROM digest pins the base layer and the weekly Trivy gate catches drift.

## v0.125.0 — 2026-11-07

### Added

- **Scheduled Trivy gate for plugin images** (`.github/workflows/trivy-plugins.yml`
  + `plugins/scripts/trivy_gate.py` + `plugins/.trivy-baseline.yaml` +
  `plugins/SECURITY-SCANNING.md`). Weekly + on-demand (not a per-PR blocker): scans
  every published `:v1` plugin image **and** the external images buildx pins
  (binfmt + buildkit, read digest-pinned from `entrypoint.sh`) against a versioned
  baseline of **specific, dated** exceptions. CRITICAL, expired/over-window
  exceptions, invalid baseline and missing scans fail from day one; HIGH runs in
  `observe` during calibration, flipped to `enforce` later by a one-line change.
  Fail-closed (expected targets come from the versioned inventory, not the
  registry), strict exception identity (target + internal binary + CVE + package +
  installed version + origin), socketless digest-pinned scanner, sharded scans with
  a shared DB snapshot, and a byte-capped job summary. Comparator covered by
  `trivy_gate_test.py`.

### Changed

- **flyway plugin → Flyway 13** (was 11), pinned by exact patch + digest
  (`flyway/flyway:13.12.1-alpine@sha256:6af6ece…`). CVE-driven: the latest 11.x
  (11.20.3) still shipped a fixable CRITICAL in its bundled
  `io.netty:netty-handler` 4.2.9 (CVE-2026-75595) that no 11.x image clears;
  13.12.1 bundles the patched netty 4.2.19 and scans **0 fixable CRITICAL**. The
  major bump is contract-safe — Flyway 13 reads, validates and continues a
  schema-history table written by Flyway 11 with no baseline reset (proven by an
  upgrade spike + a new real-Postgres `smoke_test.sh`). Plugin tag stays `@v1`;
  inputs, env-based credentials and the Postgres lock/statement-timeout behavior
  are unchanged.
- **gcloud plugin → Cloud SDK 592.0.0** (was 502.0.0), pinned by exact version +
  digest (`google/cloud-sdk:592.0.0-alpine@sha256:3257dcd…`). CVE bump: clears
  the 2 fixable CRITICAL the old pin carried (Trivy `--ignore-unfixed`:
  **0 CRITICAL**). The plugin **wrapper contract is unchanged** (tag stays `@v1`;
  `PLUGIN_COMMAND` word-split, `--project`, service-account key-file auth with the
  key never on argv, and `working-dir`), and the image still runs as root — **but
  the plugin runs arbitrary `gcloud` commands, and the SDK itself had breaking
  changes across 502→592 that a pipeline may need to migrate**: removed
  components/commands, changed `gcloud storage rsync` behavior, removal of the
  Cloud SQL Auth Proxy v1, and (in 592) the Datastore/Firestore emulators now
  require Java 25. See the [Cloud SDK release notes](https://docs.cloud.google.com/sdk/docs/release-notes).
  The smoke asserts the subcommands this plugin documents (`run deploy`,
  `builds submit`, `container clusters get-credentials`, `storage cp`) still
  exist and expose their documented flags on 592. New `smoke_test.sh` (real
  binary: version, those documented `--help` surfaces, `--project`, fail-closed
  SA activation with no key leak) + `entrypoint_test.sh`.
- **rust plugin → Rust 1.99.1** (was 1.83), pinned by exact version + digest
  (`rust:1.99.1-slim@sha256:7eab7ce…`) with an `apt-get upgrade`. CVE bump: the
  stale slim base carried **10 fixable CRITICAL + 900+ HIGH** OS packages; the
  bump + upgrade clears them (Trivy `--ignore-unfixed`: **0 CRITICAL / 0 HIGH**).
  Wrapper inputs unchanged (tag `@v1`; `PLUGIN_COMMAND` word-split, `TOOLCHAIN`,
  `RUSTFLAGS`, cacheable `CARGO_HOME`, `working-dir`); runs as root. Also hardened
  the entrypoint: it now logs **only the cargo subcommand** and runs the args as a
  quoted array (no shell glob expansion), and `cargo publish` takes the crates.io
  token from `CARGO_REGISTRY_TOKEN` in the environment (the example no longer puts
  `--token` in `command:`) — keeping the token off both the log and the process
  argv. The pinned digest fixes the base, but `apt-get upgrade` applies Debian
  security updates at build time, so the OS-package set is security-patched, not
  byte-identical build-to-build. **Toolchain
  caveat:** this is a large jump (1.83 → 1.99) — clippy and rustfmt gain lints and
  formatting rules across releases, so a pipeline on the default `stable`
  toolchain running `clippy -- -D warnings` or `fmt --check` may surface new
  findings; pin `PLUGIN_TOOLCHAIN` to hold a version. New `smoke_test.sh` (real
  toolchain: build + clippy-clean + fmt-check on a crate, and clippy actually
  failing `-D warnings` on a lint) + `entrypoint_test.sh`.
- **netlify plugin → netlify-cli 27.16.2 on Node 24** (was cli 17 / node 22),
  pinned by exact patch + digest. CVE bump: the shipped `:v1` carried 9 fixable
  CRITICAL; the bump plus **removing the bundled `@netlify/local-functions-proxy`
  executable** brings Trivy `--ignore-unfixed` to **0 CRITICAL** (6 residual HIGH,
  all netlify-cli npm transitive deps — upstream to bump). That binary is a
  `netlify dev` local-emulation tool this **deploy-only** plugin never invokes; it
  carried old Go-stdlib CVEs with no upstream fix (27.16.2 is the latest CLI). The
  image runs `netlify deploy --no-build` exclusively — **`netlify dev` / local
  function emulation are NOT supported**. The build fails if the proxy binary
  isn't found (so a layout change can't silently skip the hardening) and verifies
  none remain; the JS wrapper is kept. Wrapper inputs unchanged (`@v1`; dir /
  site-id / prod / alias, with the token + site id on the env, off argv). **The
  CLI jump 17 → 27 is a major-version change and may be breaking.** New
  `smoke_test.sh` (real CLI: binary-removed, version, `deploy --help` flags, and a
  throwaway-cred deploy reaching an auth failure with no missing-module error) +
  `entrypoint_test.sh`.
- **kaniko plugin → community fork `osscontainertools/kaniko` v1.29.0** (was
  `GoogleContainerTools/kaniko` v1.23.2), pinned by version + digest. **Authority
  change:** the original kaniko was archived (2025-06) and even its latest
  release (v1.24.0) carries Go stdlib + grpc CRITICALs with **no future fix**;
  the maintained fork is active and ships public cosign-signed images. Trivy
  `--ignore-unfixed`: **0 CRITICAL / 0 HIGH** (was 4 CRITICAL). `/kaniko/executor`
  and `/busybox/sh` are preserved, wrapper inputs unchanged (`@v1`; image /
  dockerfile / context / build-args / cache / push, with registry creds written
  to a `0600` `/kaniko/.docker/config.json`, off argv). Also fixed on the way:
  the `cache-repo` now strips the image tag/digest (kaniko had been silently
  skipping caching), build-arg values keep embedded spaces, and the config file
  is locked to the owner. **Breaking:** v1.29 **invalidates
  pre-existing layer caches on the first build** and changes cache / auth / image-
  format semantics — review the [v1.29.0 release notes](https://github.com/osscontainertools/kaniko/releases/tag/v1.29.0)
  before upgrading a cache-heavy pipeline. New `smoke_test.sh` (real build against
  a throwaway TLS registry: `--no-push` with a build-arg, push + read-back,
  `cache=true` push + second build, plus a mock-executor pass for argv + the
  credential config.json with the password off argv/log).
- **docker / buildx / docker-push plugins → `docker:29.9.3-cli`** (was
  `docker:24-cli`), all three pinned by version + digest
  (`docker:29.9.3-cli@sha256:2357639…`) with an `apk upgrade`. CVE bump: the old
  `24-cli` base carried **7 fixable OS CRITICAL**; the bump + upgrade clears them
  (Trivy `--ignore-unfixed`: **0 CRITICAL**). **4 residual fixable HIGH remain on
  each image, all `gobinary` class** — embedded in the upstream Docker CLI /
  buildx Go binaries, not Alpine packages, so `apk upgrade` can't touch them:
  `github.com/moby/go-archive` (CVE-2026-17106, fix 0.3.0) and `golang.org/x/net`
  html+http2 (CVE-2026-78661 / CVE-2026-78669, fix 0.62.0). They clear only when
  Docker rebuilds the CLI against the patched modules (29.9.3 is the latest CLI).
  Wrapper inputs are unchanged (all `@v1`). **CLI jump 24 → 29 (five majors):**
  Docker 29.0 dropped daemon API < 1.44, but 29.3 restored the minimum to 1.40,
  so this 29 CLI still drives the runtime's default `docker:24-dind` daemon —
  proven end to end (the smokes run the 29 CLI against a real `docker:24.0.9`
  DinD, negotiating API 1.43). `docker build` on the 29 CLI uses the daemon's
  integrated BuildKit, so the docker plugin needs no separate buildx binary for
  single-arch builds. The buildx plugin's `docker buildx` CLI plugin is already
  **bundled** in the 29.9.3-cli base (v0.38.2), so we drop the previously-added
  `docker-cli-buildx` apk package — an older, ~71 MiB, never-executed duplicate.
  **Note:** `apk upgrade` pulls from Alpine's mutable repos,
  so the OS-package set is security-patched at build time, not byte-identical
  build-to-build; the FROM digest pins only the base layer.
  **buildx supply-chain hardening:** the QEMU `binfmt` installer (run
  `--privileged`) and the default BuildKit builder were docker's **floating**
  tags (`tonistiigi/binfmt:latest`, `moby/buildkit:buildx-stable-1`) — a cold run
  weeks apart could boot a different privileged image / builder with no record in
  the job. Both are now pinned by digest
  (`tonistiigi/binfmt@sha256:400a4873…`, `moby/buildkit:v0.34.2@sha256:c5f8862f…`);
  operators still override the builder via `PLUGIN_BUILDKIT_IMAGE`. The pinned
  buildkit is new enough to honour the aws-sdk-go-v2 auto-checksum opt-out the
  non-AWS S3 cache path needs, so the old special-case `v0.20.2` pin is gone.
  New real `smoke_test.sh` for all three against a throwaway `docker:24.0.9`
  DinD + registry: **docker** proves a (spaced) build-arg reaches the image
  LABEL, multiple tags build + push, and the registry holds every tag with a
  config+layers manifest; **buildx** proves a real `linux/amd64,linux/arm64`
  build pushes a manifest list containing **both** architectures and that
  `cache: registry` makes the second build `CACHED`; **docker-push** proves a
  pre-loaded image retags + pushes under every tag as a faithful copy (marker
  round-trip) and that `PLUGIN_PULL=true` really pulls a registry-only source.
  New `entrypoint_test.sh` for **docker-push** (required inputs, tag/push per
  tag, pull gating, no credential leak) and extended **buildx** (binfmt + default
  buildkit pinned by digest, override honoured).

### Fixed

- **Plugin catalog audit.** Coveralls now uses the checksum-pinned official
  Universal Coverage Reporter instead of invoking a nonexistent binary with
  unsupported flags; uploads support the documented formats and entry-less
  parallel finalisation uses `coveralls done`. Terraform's documented
  `version:` input now selects and checksum-verifies exact releases through a
  pinned tfenv instead of silently running the bundled version. Its default
  also moves from the vulnerable Terraform 1.9.8 image to 1.17.1; consumers
  that require 1.9.8 can now request it explicitly. Deploy-marker
  now honours `working-dir`, and ai-review rejects malformed decimal
  temperatures before constructing its API request.

### Security

- Discord and Teams notification plugins no longer print credential-bearing
  webhook URLs or expose them in process arguments; private curl config and
  payload files carry the request instead. Coveralls likewise keeps its repo
  token out of the finalisation URL and process arguments. Alpine bases touched
  by the fixes move to the supported 3.22 line, and the Terraform runtime runs
  package security upgrades during build.

## v0.124.0 — 2026-11-05

### Changed

- **golangci-lint plugin now bundles golangci-lint v2** (was v1.63). It is built
  from source (`go install @v2.15.0`) on `golang:1.27.3-alpine` so the Go stdlib
  compiled into the linter carries current fixes — 0 HIGH/0 CRITICAL vs the
  upstream pre-built image — and the Go version is a one-line, Dependabot-watched
  bump. The v1 line is EOL and its newest build (Go 1.24) cannot lint Go 1.26+
  modules, so the upgrade is required for current Go. The plugin tag stays `@v1`
  and its inputs (`args` / `working-dir` / `timeout`) are unchanged.
  **Breaking for consumers with a `.golangci.yml`:** golangci-lint v2 requires
  `version: "2"` and refuses a v1 config (`unsupported version of the
  configuration`). Run `golangci-lint migrate` once
  (https://golangci-lint.run/docs/product/migration-guide/). A project with no
  config is unaffected (runs the v2 default linters). The v2 default linter set
  differs from v1, so the set of reported findings may change after migration.
  The fix lands in the `@v1` image on the next release-tag build.

## v0.123.0 — 2026-11-04

### Added

- **Human-only approval identity + stable subject refs (#172, #324).** Approval
  gates (job and rollout) now refuse service-account tokens — a gate exists to
  record which *human* authorised a change — and `approvers:` entries can name a
  person by their stable IdP subject (`sub:<provider>:<subject>`), which survives
  rename and email change. One shared authorizer backs both engines; a subject
  ref matches only by subject (never by display name or email, closing a spoof),
  and is validated both at parse and on the rollout governing gate.
- **External approver-group source over HTTP (#172 phase 2, #326).** An optional
  endpoint (`GOCDNEXT_APPROVER_GROUPS_URL` / `_TOKEN` / `_TIMEOUT`, or Helm
  `approvals.groupSource.{url,timeout,tokenSecret}`) resolves a voter's group
  membership against an external platform at vote time: https-only (plain http
  only to loopback), bearer-authenticated, redirects refused so the token is
  never replayed, with the request carrying only the stable subject and the body
  bounded (≤ 64 KiB, ≤ 1024 groups). Fails closed — while the source is
  unreachable the vote is refused (503), never resolved from a stale copy — with
  a per-lookup timeout, a consecutive-failure circuit breaker, and a
  `gocdnext_approver_group_lookup_seconds{outcome}` metric. Off unless
  configured; local users and service accounts never trigger a lookup.

### Fixed

- **Docs CI builds with pnpm 10 (#325).** The Docs workflow pinned
  `pnpm/action-setup` to v9, which rejected the `pnpm-workspace.yaml` overrides
  introduced by the v0.122.0 security sweep; it now reads the version from
  `docs/package.json` (`packageManager: pnpm@10.33.0`), matching the web build.

## v0.122.0 — 2026-10-22

### Security

- **Dependency vulnerability sweep.** Go: bumped `golang.org/x/crypto`
  (critical), `google.golang.org/grpc`, `github.com/go-chi/chi/v5`,
  `go.opentelemetry.io/otel/sdk`, `github.com/moby/go-archive`,
  `github.com/gorilla/websocket` and `github.com/moby/spdystream` — `govulncheck`
  now reports **0 reachable vulnerabilities** across all modules (server, agent,
  cli, proto, plugins). The bumps raise the Go toolchain to 1.26 (CI +
  Dockerfiles). web: updated `next`, `vite`, `vitest` and transitive deps
  (undici, hono, fast-uri, browserslist, …) — `pnpm audit` down from 150 to 1
  (a dev-only `braces` advisory with no patched release yet). docs: upgraded
  Astro 5 → 7, Starlight 0.30 → 0.42 and `sharp` (clears a critical Astro RCE) —
  `pnpm audit` clean. Follow-up: applied the same Go bumps to the remaining
  modules Dependabot still flagged by dependency graph — `grpc` + `x/net` in
  `proto` and `agent`, `moby/go-archive` + `moby/sys/user` + `klauspost/compress`
  in `cli`, and `jackc/pgx/v5` in `server` — clearing all fixable Go alerts
  (the sole remaining alert is the dev-only `braces` with no upstream patch).

## v0.121.0 — 2026-10-20

### Added

- **Embedded Gradle build cache (remote, entry-addressable).** gocdnext now
  speaks the Gradle HTTP build cache protocol directly — `GET/PUT
  /api/v1/buildcache/{slug}/{key}` — backed by the same object store, so a
  project gets a proper remote build cache without running a separate cache
  server. Unlike the `cache:` block (one tar per key, whole-blob overwrite),
  each task output is one object keyed by its input hash: concurrent
  branches/PRs **share entries by key**, writes are idempotent (no
  clobbering), and only new entries transfer. Entry bytes are proxied through
  the server on GET and PUT (Gradle's cache client rejects HTTP redirects); the
  handler is stateless, so scale reads with replicas. A PUT is bounded by
  `GOCDNEXT_BUILD_CACHE_MAX_ENTRY_MB` (default 512) and streamed, not buffered.
  Auth is a per-project token (HTTP Basic) — generate/rotate/disable via
  *Project → Settings* or `POST/DELETE /api/v1/projects/{slug}/build-cache/token`
  (maintainer+); only its SHA-256 hash is stored (migration `00094`). Point
  Gradle's `HttpBuildCache` at the URL and keep the `cache:` block for
  `GRADLE_USER_HOME` deps. Eviction is via an object-store lifecycle rule on
  the `gradle-cache/` prefix.
  - **Auto-wiring.** Jobs using the `gradle` plugin need no manual config:
    when a project has the build cache enabled, the scheduler injects the
    cache URL + a short-lived, per-run token (masked in logs) into the job
    env, and the plugin drops a Gradle init script that points
    `HttpBuildCache` at gocdnext. The per-run token is a stateless HMAC
    (its signature is bound to the project's credential generation, so a
    rotate or disable→re-enable revokes outstanding tokens immediately) —
    enable it by setting `GOCDNEXT_BUILD_CACHE_SIGN_KEY` (min 32 bytes);
    without it the static per-project token still works for manual setups.
  - **Only default-branch builds write; PRs/branches are read-only.** The
    auto-wired token carries write access only for default-branch runs (the
    same rule as PR-safe scoping); PR/branch runs get a read-only token, so an
    untrusted run can't poison the shared cache or exhaust its storage. A
    single entry PUT is capped (`GOCDNEXT_BUILD_CACHE_MAX_ENTRY_MB`, default
    512) and streamed to the backend. Entry reads are proxied through the
    server (Gradle's cache client rejects HTTP redirects); the handler is
    stateless, scale with replicas.
  - **UI.** *Project → Settings → Gradle build cache* enables/rotates/disables
    the cache and shows the one-time token + a copy-paste Gradle snippet.

## v0.120.0 — 2026-10-20

### Added

- **PR-safe cache scoping — concurrent branches no longer clobber each
  other's cache.** Cache writes are now isolated per **ref lane**,
  GitHub-Actions style, automatically and with no pipeline-level config:
  a push/integration to the project **default branch** writes the shared
  lane (`@`); every other ref — feature-branch push, pull request, merge
  queue, tag — writes its **own** lane and reads its own lane first, then
  falls back to the shared lane as a base. This removes the
  last-writer-wins race on the single project-wide blob that produced
  "cache hit but still a dependency miss" when PRs ran concurrently
  against an **additive** cache (notably Gradle's build cache). The
  shared lane keeps the long TTL (`GOCDNEXT_CACHE_TTL_DAYS` /
  `caches.ttlDays`, default 30 days); isolated lanes age out on a shorter
  horizon (`GOCDNEXT_CACHE_SCOPED_TTL_DAYS` / `caches.scopedTtlDays`,
  default 7 days) so abandoned branch caches free disk fast. A PR reading
  the shared lane bumps its freshness, so the default-branch cache never
  ages out from under active PRs. Which triggers may write the shared lane
  is an explicit allowlist (push/manual/schedule/poll/upstream) — any
  other or unknown trigger is isolated, so a future trigger type can never
  silently clobber the shared cache. The retention sweeper also reclaims
  `pending` rows abandoned by an agent that died mid-upload (these now
  accumulate per-ref), and `MarkCacheReady` restarts a row's TTL clock so
  a just-completed cache is never immediately evicted. The *Project →
  Caches* page shows each row's lane ("default" = the shared lane).
  Migration `00093`. **Upgrade note:** `00093` swaps a UNIQUE constraint
  and is not online-safe against the previous binary, so the chart now
  defaults the server Deployment to `strategy: Recreate` (no two-version
  overlap). During a RollingUpdate overlap the old pod's cache GET (which
  ignores the new `scope`) can hand a ref-scoped blob to a default-branch
  build — cross-ref cache poisoning that can fail tasks or alter build
  outputs (the cache RPC is fail-open, but a wrong-yet-valid blob isn't an
  error, so fail-open doesn't catch it). Keep `Recreate` until your minimum
  supported version is past `00093`; only then is reverting to
  `RollingUpdate` safe.

### Fixed

- **`aws-cli` / `s3` plugin image builds no longer flake on the ECR Public pull
  limit.** Both based on `public.ecr.aws/aws-cli/aws-cli:2.22.8`, whose
  **anonymous** pull hits a per-IP `toomanyrequests: Data limit exceeded` when
  the Plugins CI matrix pulls it concurrently — the `aws-cli` release build
  failed on it repeatedly. The base is now mirrored into GHCR
  (`ghcr.io/klinux/gocdnext-base-aws-cli:2.22.8`, same registry the plugins
  push to and already authenticated in CI, no anonymous cap); re-mirror steps
  are in `docs/plugin-base-mirrors.md`.

## v0.119.0 — 2026-10-20

### Fixed

- **A truncated cache restore no longer breaks the job.** When a cache blob's
  stream is cut mid-transfer (`zstd: premature end` / `tar: short read`), `tar`
  has already extracted a PARTIAL tree into the workspace. The runner logged
  "task runs without cache" and carried on — but the partial content (e.g. a
  half-unpacked Gradle distribution) poisoned the build, which then failed with
  errors like `UnknownModuleException: Cannot find module 'gradle-daemon-protocol'`.
  Now a failed restore wipes the entry's declared paths so it is a TRUE miss and
  the build repopulates from scratch — in both shared mode (`os.RemoveAll`) and
  isolated mode (a shell-free `rm -rf --` in the cache-fetch container).
  The isolated path also discriminates the failure using the sha already
  computed inline over the stream (zero happy-path cost): a received sha that
  differs from the stored one means the TRANSFER truncated (transient) and is
  retried once — a re-fetch usually beats a cold rebuild; a matching sha means
  the STORED blob itself is corrupt, which is not retried (the post-job store
  overwrites it). Each case is logged distinctly so a recurrence is diagnosable.

## v0.118.0 — 2026-10-15

### Fixed

- **`plugin-docker` waits for the Docker daemon before building.** With
  `docker: true` in the Kubernetes runtime the daemon is a DinD sidecar that
  starts in parallel with the task; `docker build` firing the instant the task
  started raced the daemon and died with `Cannot connect to the Docker daemon
  … Is the docker daemon running?` (login needs no daemon, so it "succeeded"
  first and the failure looked misleading). The plugin now polls `docker info`
  until the daemon answers (configurable `PLUGIN_DAEMON_TIMEOUT`, default 120s)
  and, if it never comes up, fails with a clear message pointing at the DinD
  sidecar instead of the cryptic one-liner. Added a mock-`docker` entrypoint
  test.

## v0.117.0 — 2026-10-15

### Fixed

- **`plugin-nexus` resolves `LATEST` via `maven-metadata.xml`, not the search
  API.** `version: LATEST` previously hit Nexus's
  `/service/rest/v1/search/assets` endpoint, which requires the `nx-search`
  privilege. A Maven-scoped CI/deploy user with only repository read (the
  common case) gets `401` there — even though the same credentials download
  pinned versions fine from `/repository/`. `LATEST` now reads the repository's
  `maven-metadata.xml` under `/repository/` (prefers `<release>`, falls back to
  `<latest>` then the newest listed `<version>`) and downloads directly, so the
  whole plugin uses only `/repository/` and a plain repo read/write role is
  enough. Dropped the now-unused `jq` image dependency; added a mock-`curl`
  entrypoint test.

## v0.116.0 — 2026-10-09

### Added

- **`governed_envs` on approval gates.** `GET /api/v1/runs/{id}` (`JobDetail`)
  and `GET /api/v1/projects/{slug}` (the latest-run strip's
  `JobRunSummaryLite`) now carry, on every approval-gate job — awaiting or
  decided — the sorted list of environments the gate releases: the `deploy:`
  and bare `environment:` jobs it governs, resolved from the run's immutable
  definition snapshot with the same gate graph the change-freeze uses. It is
  present with or without a freeze, so a client can render "awaiting approval
  for production" without re-implementing the gate graph; `frozen_envs` is
  always a subset of it and keeps its meaning. Purely additive: omitted for
  non-gate jobs, for a gate that governs no environment, and for runs without
  a snapshot. The project strip now fetches run snapshots whenever a latest
  run carries a gate (one batched query), not only while one is awaiting.

## v0.115.0 — 2026-10-08

### Added

- **Image-pull / startup failures now surface in the job log (#306).** When a
  job Pod is stuck `Pending` on a bad image, a missing pull secret, denied
  registry auth or an unschedulable spec, the Kubernetes engine inspects the
  container (and init-container) waiting state and fails the job with the
  container, image and reason — in **both** the shared and isolated workspace
  modes — instead of burning down the startup timeout and reporting a blind,
  generic timeout. Truly terminal reasons (`InvalidImageName`,
  `ErrInvalidImageName`, `ErrImageNeverPull`) fail fast; retriable ones
  (`ErrImagePull`, `ImagePullBackOff`, `RegistryUnavailable`,
  `ImageInspectError`, `CreateContainerConfigError`) ride the startup timeout
  with the reason folded into the error, since k8s keeps retrying the pull and
  an early fail would both turn a transient blip into a false failure and risk
  a ghost run.

### Fixed

- **Ghost run after a startup failure (#306).** A Pod that never reached
  Running is now force-deleted regardless of `jobCleanup.onFailure`, so a late
  image pull can't execute the task *after* the job was already reported
  failed. Classification keys off the returned error (robust to a deadline
  inherited from the parent context), preserves `context.DeadlineExceeded` in
  the chain, and never masks a real API error or a cancellation.

## v0.114.0 — 2026-09-21

### Added

- **`plugin-kubectl` `continue_on_error` input (#303, #304).** When set to
  `"true"`, a non-zero `kubectl` exit is downgraded to a warning and the job
  still succeeds — off by default, so `apply`/`rollout`/`wait` failures stay
  real. It exists for **diagnostic** commands whose failure must not fail the
  run: the canonical case is a `logs` step that tails a migration Job's pod
  *after* a `wait --for=condition=complete` already confirmed the Job finished.
  Without it, a target-cluster ServiceAccount missing `pods/log` makes
  `kubectl logs` return `Forbidden` and fails a run whose migration already
  ran — so operators re-run and double-mutate. Now the run's success follows
  the Job outcome, not the log read.

### Changed

- **Docs: Kubernetes runtime RBAC split by ServiceAccount (#302)** — the agent
  SA (chart-provisioned) vs the deployer SA (customer-provisioned on the target
  cluster), with the minimum verbs for the standard apply → wait → tail-logs
  flow, and the `pods/log` failure mode called out.
- **Docs: wider content column** — `--sl-content-width` 52rem → 64rem so the
  docs body uses the space on wide screens instead of a narrow column.

## v0.113.0 — 2026-09-18

### Added

- **Sortable columns on the `/runs` table (#301).** Click a header to sort the
  global runs timeline by started time, duration, counter, pipeline, status or
  cause (asc/desc). Sorting is server-side so it stays correct across pagination;
  the sort key/direction are whitelisted at the API edge and applied via
  parameterized `CASE` expressions (no interpolation). The default (unsorted)
  view keeps its own `created_at DESC, id` query so the dashboard widget and the
  first `/runs` load stay on the lean, index-friendly path; a stable `id`
  tiebreaker keeps pagination deterministic on ties.

## v0.112.0 — 2026-09-15

### Added

- **Opt-in write-once artifact uploads (#210).** A new server flag
  `GOCDNEXT_ARTIFACT_WRITE_ONCE` (chart: `artifacts.writeOnce`, default **off**)
  signs artifact PUT URLs with a create-only precondition — `If-None-Match: *`
  on S3, `x-goog-if-generation-match: 0` on GCS — so a reused or leaked signed
  URL can no longer overwrite an already-confirmed artifact. The precondition is
  folded into the signature; the backend returns the required header on the
  upload ticket and the agent echoes it verbatim (staying backend-agnostic). The
  agent treats a `412` as "already uploaded" only for a create-only PUT (the
  server's confirm still re-reads and verifies the bytes), so a reissued ticket
  after a landed-but-unconfirmed PUT is idempotent. Cache uploads are unaffected
  (they overwrite a deterministic key by design) and the filesystem backend was
  already write-once. Requires a backend that supports conditional writes (AWS
  S3, modern MinIO, GCS); enable only after the whole agent fleet is upgraded.

### Changed

- **Community on-ramp (#296).** Added `SECURITY.md` (private disclosure via
  GitHub Security Advisories), `CODE_OF_CONDUCT.md`, structured issue templates
  and a PR checklist, and expanded `CONTRIBUTING.md` (corrected dev-setup
  commands and documented the TDD/security posture).

## v0.111.0 — 2026-09-14

### Added

- **Status badges for project READMEs (#292).** Public, anonymous SVG badges,
  Woodpecker-style: `GET /api/v1/badge/<project>.svg?token=…` (and a
  per-pipeline `…/<pipeline>.svg`), with an optional `?branch=` (defaults to the
  project's SCM default branch, else latest across branches). Opt-in per
  project: badges are disabled until a maintainer generates a token, stored only
  as its SHA-256 (plaintext shown once). A missing/wrong/disabled token — or an
  unknown project/pipeline/branch — returns the same grey `unknown` badge with
  HTTP 200, so the endpoint is never a project/run-existence oracle. The badge
  SVG carries no user-controlled content and is served `nosniff` +
  `Content-Security-Policy: default-src 'none'`. Project Settings gains a card to
  generate/rotate/disable the token with one-time **Copy Markdown** / **Copy
  link** buttons. Maintainer+ manages the token
  (`GET/POST/DELETE /api/v1/projects/{slug}/badge[/token]`).

## v0.110.0 — 2026-09-13

### Added

- **Explicit `${{ vars.NAME }}` / `${{ secrets.NAME }}` reference namespaces
  (#281).** References inside `with:` / `variables:` / template fields can now
  name their source unambiguously: `vars.` resolves strictly against the
  pipeline/job `variables:` map (never a secret, even one of the same name) and
  `secrets.` strictly against the `secrets:` set (masked in logs). Bare
  `${{ NAME }}` still works (variables-then-secrets, first hit) for
  compatibility. Because `vars.` is provably non-secret, `deploy.version` /
  `deploy.revision` now accept `${{ vars.NAME }}` — so a pipeline can compose a
  version from a `variables:` entry directly instead of laundering it through a
  throwaway outputs job. Bare and `${{ secrets.NAME }}` stay rejected in those
  persisted, UI-shown fields. Resolution is shared by the scheduler and the CLI
  `run-local` simulator, so both behave identically.

## v0.109.0 — 2026-09-13

### Added

- **Direct pod→store artifact upload (opt-in).** In isolated mode the artifact
  upload streamed the tar through the agent's exec channel (SPDY via the
  apiserver), which caps around ~20 MB/s regardless of disk or network — a
  multi-GB artifact (SDK bundle, image tarball) spent minutes there even when
  the object store was seconds away. With `agent.artifacts.directUpload: true`
  the housekeeper now PUTs the tar+compress stream **straight to the store's
  signed URL** (curl, chunked), so the bytes go pod→store at network speed. The
  agent still records size+sha256 (computed in-pod, cross-checked server-side),
  so integrity is unchanged. Needs a curl-capable housekeeper image (the
  bundled one now has it) and a store that accepts chunked PUT on its signed
  URL — GCS does; S3 does not (leave it off there). The agent probes for curl
  and falls back to the exec-stream path when absent, so it is safe to enable
  on a rolling fleet. Default off.

## v0.108.1 — 2026-09-13

### Fixed

- **Editing a just-created runner profile no longer 400s with "invalid
  profile id".** Creating a profile seeded the optimistic table row with a
  fabricated `__opt__<ts>` id; editing that row before a full refresh sent a
  PUT to a non-UUID path, which the server rejected. `createRunnerProfile` now
  returns the real id from the create response and the client seeds the row
  with it. Most visible via the new Clone action (clone → create → edit).

## v0.108.0 — 2026-09-13

### Added

- **Runner profiles: per-profile workspace + DinD storage sizing.** Four new
  optional profile fields for the Kubernetes isolated engine —
  `workspace_size` / `workspace_storage_class` override the agent-global
  workspace ephemeral-PVC per job, and `dind_storage_size` /
  `dind_storage_class` give a `docker: true` job a **dedicated ephemeral PVC at
  `/var/lib/docker`**. Big-image builds are bottlenecked on the DinD store's
  disk throughput (`exporting layers` + `pushing layers`), which by default
  lands on the node's ephemeral disk; a profile can now put it on a sized/fast
  volume (e.g. a large `premium-rwo` — GCE PD throughput scales with size — or
  a `local-ssd` class) without inflating every job. All fields are opt-in;
  empty keeps the current behaviour (agent-global workspace, DinD on node
  disk). Sizes/classes are validated (positive k8s quantity + DNS-1123 name)
  at the admin API and the store. Settable in the admin profile editor and the
  Helm `runnerProfiles[]` seed.
- **Clone a runner profile in the admin UI.** A Clone action on each profile
  row opens the editor pre-filled from the source as a new profile (name
  suffixed `-copy`); secrets are not carried (their values never leave the
  server), everything else does.

## v0.107.0 — 2026-09-11

### Added

- **buildx plugin: `compression` codec input.** New `compression:` option on
  `gocdnext/buildx` — `gzip` (default, unchanged), `zstd`, `uncompressed`, or
  `estargz`. For an image whose big layer is already-compressed (a bundled SDK
  of native libs / ML models, image tarballs), BuildKit's single-thread gzip
  export burns minutes of CPU for zero size win; `uncompressed` skips it with
  the universal `+tar` media type (no registry/puller codec support needed),
  and `zstd` produces layers fast where the registry (Harbor 2.7+) and puller
  (containerd 1.5+) understand them. Only new layers take the codec; applied on
  `push: true`.

## v0.106.0 — 2026-09-11

### Added

- **Artifact store gains the opt-in zstd codec (#274).** The isolated-mode
  artifact upload can now write zstd (`agent.artifacts.compression: zstd`,
  default `gzip`), mirroring the cache codec. This kills a real waste:
  gzipping an already-compressed artifact (a `.zip`, `.jar`, image tarball)
  costs ~80s of CPU on a couple GB for zero size win, while zstd's fast path
  stores incompressible blocks near memcpy speed. Both job→job restore
  (`runner.UntarGz` auto-detects the codec) and the manual UI/API download
  (#283, below) are codec-aware, so the codec is safe to flip. Default stays
  `gzip` (no behavior change) until an operator opts in.

- **Artifact manual download is codec-aware (#283).** The server now records
  each artifact's compression codec — sniffed from the object's magic bytes at
  mark-ready (server-observed, never trusted from the agent; piggybacked on the
  read that already computes size+sha256, so no extra I/O) — in a new
  `content_type` column (additive migration, old rows default to gzip). The
  UI/API download names the file `.tar.gz` / `.tar.zst` and sets
  `application/gzip` / `application/zstd` accordingly (filesystem handler sniffs
  the served stream; S3/GCS keep serving the object's stored Content-Type). This
  unblocks flipping `agent.artifacts.compression: zstd`: a hand-downloaded zstd
  artifact now extracts instead of failing `tar xzf`.

- **Chart: agent autoscaling, metrics/observability, and drain plumbing.** The
  Helm chart now wires the agent-side features whose Go support already shipped
  but whose chart templates lived only in a downstream deployment (drift): KEDA
  fleet autoscaling (`agent.autoscaling.*`, opt-in ScaledObject — omits the
  StatefulSet `replicas` so the HPA owns the count), the agent Prometheus
  `/metrics` Service + ServiceMonitor + a fail-closed metrics NetworkPolicy
  (`agent.metrics.*`, `agent.serviceMonitor.*`), and graceful-drain sizing
  (`agent.drain.*` → `terminationGracePeriodSeconds` with a render-time
  cross-field guard). All default off/safe; existing installs are unaffected.

## v0.105.0 — 2026-09-09

### Added

- **Cache reader learns zstd; store gains an opt-in zstd codec (#274, release
  A of 2).** Cache restore now auto-detects gzip vs zstd by magic bytes, in
  both the Go (shared) path and the in-pod isolated `cache-fetch` restore — so
  a cache written either way restores through the same code and existing gzip
  caches are untouched. A new dedicated **`gocdnext-housekeeper`** image
  (alpine + `zstd`) backs the housekeeper and `cache-fetch` containers. The
  isolated store can now write zstd via `agent.cache.compression: zstd`
  (default `gzip`), and the housekeeper CPU/memory limits are configurable
  (`agent.workspace.housekeeperCPULimit` / `housekeeperMemLimit`) so `zstd -T0`
  can parallelise. Compression is the store bottleneck for large caches
  (single-thread gzip ~23 MB/s); this is the reader-first half — flip the codec
  to zstd only once the whole fleet can read it.

## v0.104.0 — 2026-09-09

### Added

- **Phase section dividers in the run log (#277).** The agent now prints a
  readable divider at each phase boundary — `CHECKOUT` / `SERVICES` / `CACHE` /
  `RUN` / `POST-JOB` (shared) and `PREPARE` / `RUN` / `POST-JOB` (isolated) — so
  a long run reads as clear timeline sections instead of one flat stream. A
  single stdout line per boundary, conditional (an empty phase emits nothing),
  no collapsing and no schema change — survives raw export and `grep '────'`.

### Changed

- **Cache store/restore phase instrumentation (#274 slice).** Cache log lines
  now break the store into `probe` / `compress` / `upload` / `mark` and the
  restore into a download+untar phase, each with bytes and a MB/s figure — the
  compress-vs-upload split needed to size the next cache-performance work.

## v0.103.0 — 2026-09-09

### Fixed

- **`gravitee` plugin — recognize the real empty-lookup signal (#275).**
  v0.102.0 matched only `No Api(s) found` (gio's empty-*environment* message),
  but the common first-publish signal is `No result` — what `apis list` prints
  when the `-q` name filter matches nothing (no API by that name yet, even in a
  populated environment), which made a real first publish fail loud. The plugin
  now treats both signals as first-publish → create, matching the **whole
  trimmed output** (not a substring) so a banner/garbled response that merely
  contains one of them still fails loud instead of guessing a create.

## v0.102.0 — 2026-09-09

### Fixed

- **`gravitee` plugin — first publish to an empty environment (#273).** The
  create-or-update-by-name lookup died on `jq` when `gio apim apis list`
  printed the literal `No Api(s) found` (it ignores `-o json`, still exits 0)
  against a Gravitee environment with no APIs yet, so the very first publish
  never reached the create branch. The plugin now recognizes that empty-
  environment signal and falls through to create, while any *other* non-JSON
  from the lookup fails loud (never guessed into a duplicating create) and
  hard `gio` failures still abort via `set -e`.

## v0.101.0 — 2026-09-05

### Fixed

- **Artifact upload integrity (#210 slice).** Job-result reconciliation now reads
  uploaded artifact bytes from the configured backend and records only the
  server-observed size/SHA-256, downgrading a claimed success when the agent's
  reported digest or size does not match the stored object. Filesystem artifact
  PUTs are write-once with identical-retry tolerance, while cache PUTs keep their
  replacement semantics. Retrying a still-pending artifact ticket reuses the
  existing storage key and mints a fresh URL instead of getting stuck behind the
  active `(job_run_id, path)` uniqueness guard.

## v0.100.0 — 2026-09-04

### Fixed

- **Deploy cluster RBAC diagnostics (#255).** Native ArgoCD deploy target
  registration/reconciliation now preflights the registered cluster credential
  with Kubernetes `SelfSubjectAccessReview` for the exact Application
  permissions gocdnext uses (`get`, and `patch` in trigger mode), failing early
  with an actionable missing-verb message when Kubernetes denies access. The
  cluster registry RBAC examples now include `delete` and `batch/jobs`, covering
  prune/recreate flows and immutable migration Jobs without suggesting
  cluster-admin or automatic self-provisioning.

## v0.99.0 — 2026-09-04

### Fixed

- **Completion & terminalization lock-order hardening (#211).** Removed a
  latent `40P01` deadlock class between the job-completion cascade and the
  supersede / cancel / reaper / merge-group-cancel / deploy-watch paths by
  adopting a deterministic `id ASC` intra-table lock order for every multi-row
  `runs` / `job_runs` / `stage_runs` batch. Job completion now runs a cheap
  precheck before taking the authoritative row-locking CAS, keeping duplicate /
  stale / wrong-attempt result storms off the hot lock. Terminal run effects
  (GitHub check close + exposed `services:` teardown) are now durable —
  claim/lease/replay driven and `service_generation`-fenced — so a crash or a
  missed NOTIFY no longer leaks an exposed workload; the teardown gates the
  done-marker while the GitHub check close stays best-effort. `FinalizeDeployWatch`
  moves to a fence-last protocol (job/stage/run → revision → the claimed watch
  delete as the final ownership fence), so a reclaimed watcher rolls the whole
  transaction back instead of racing the completion path.

## v0.98.0 — 2026-09-04

### Added

- **GitHub merge queue support.** The GitHub App webhook now handles
  `merge_group.checks_requested` by queuing the same PR-required pipelines
  against the merge queue `head_sha` and reporting the same
  `ci/gocdnext/<project>/<pipeline>` context there. Pipelines listening to
  `pull_request` are eligible automatically; `when.paths` is ignored for
  `merge_group` so GitHub never waits forever on a skipped required context.
  `merge_group.destroyed` cancels active runs for the abandoned queue SHA,
  sends agent cancel/service-cleanup effects, and suppresses the red/canceled
  GitHub terminal report for that SHA. Requires the GitHub App webhook URL
  `/api/webhooks/github/app` subscribed to **Merge group** events. (#261)

## v0.97.0 — 2026-09-02

### Added

- **`gocdnext scaffold` — generate a starter pipeline set from a repo.** Statically
  detects a checkout's stack (Node / Go, package manager, Dockerfile — reads manifests
  only, never runs repo code) and writes a starter `.gocdnext/` set — **build-pr, build,
  security** (no deploy; that stays the dev's call). Node uses `node@v3` (version/manager
  from `engines.node`/lockfile), the image job appears only with a Dockerfile, and image
  registry is a commented TODO. Every generated file is validated with the real parser
  before writing; `--dry-run` previews, `--force` overwrites, missing scripts are warned
  (not guessed).
- **Prebuilt CLI binaries on every release.** The Release workflow now
  cross-compiles `gocdnext` for linux/darwin/windows on amd64/arm64 and
  attaches them to the GitHub Release alongside a `checksums.txt` and its
  keyless Sigstore signature (`cosign verify-blob`). The docs' "download a
  prebuilt binary" is now a real artefact — no Go toolchain required.

## v0.96.0 — 2026-09-02

### Changed

- **`node` plugin v3 — multi-version node + bun.** The node plugin now
  bakes node **20 / 22 / 24** in one image and selects the major from the
  project's own declaration (`engines.node` → `.node-version`/`.nvmrc`, or
  an explicit `node-version:` input) as a PATH switch with **no runtime
  download** — the same "one image, select the version" convention as
  `jdk-base` and `dotnet`. Adds **bun** as a first-class manager
  (auto-detected from `bun.lock`/`bun.lockb` or `packageManager: "bun@x"`;
  `install`/`frozen`/`prod` map to `bun install`/`--frozen-lockfile`/
  `--production`; cache at `.bun-cache`), with the bun binary baked
  (corepack can't manage bun). Base moves alpine → debian-slim (glibc)
  with `build-essential` + `python3` so node-gyp native builds work out of
  the box. `engines.node` is evaluated with the image's bundled `semver`
  (minor/patch, operator spaces, hyphen ranges all honored) and resolved
  to the smallest baked version that satisfies it (`">=18"` → 20,
  `">=20.99.0"` → 22); a range no baked version satisfies (`"^18"`,
  `">=18 <20"`, `"<20"`, `">=24.99.0"`), an unbaked exact `.nvmrc`, or
  explicit `node-version:` garbage fails loud rather than silently running
  a version the project didn't ask for (a non-numeric `lts/*` alias falls
  back to the default). Published as `@v3`; `@v2` stays for pinned
  pipelines.

## v0.95.0 — 2026-09-02

### Added

- **Project + pipeline filters on the `/runs` page.** The cross-project runs
  list gains a **Scope** row with two dropdowns — **Project** (from the project
  list) and **Pipeline** (distinct pipeline names across projects) — so
  "show me every failed *deploy* across projects" is one click instead of
  drilling into each project. Active selections render as removable chips, and
  pagination + every chip link carry all four filters (`status`, `cause`,
  `project`, `pipeline`). The `/api/v1/runs` endpoint now honors `?pipeline=`
  (closing a spec/implementation gap where it was already documented), backed by
  a `pipeline_filter` on the runs query; a new `GET /api/v1/pipelines/names`
  feeds the dropdown (synthetic `system_managed` pipelines excluded). (#264)

## v0.94.0 — 2026-09-01

### Added

- **Required checks for merge — admin-configured GitHub ruleset.** A new
  per-project surface (*Project → Settings → Required checks*, admin-only) picks
  which pipelines must be green before a PR can merge. gocdnext writes a
  dedicated, **per-project** repository ruleset `gocdnext-required-checks-<slug>`
  requiring those pipelines' commit-status contexts; GitHub enforces the merge
  block (gocdnext never merges). Only pipelines that reliably post a check for
  every PR to the default branch are eligible — matched by the canonical
  material fingerprint (same repo + default branch), firing on `pull_request`,
  with no path filter — so a required check can never be a context that never
  arrives. The ruleset is pinned to the gocdnext App via `integration_id` (only
  gocdnext can satisfy it) and scoped to `~DEFAULT_BRANCH`. Config survives a
  sync failure with an actionable state (e.g. the App missing
  `Administration: write`), the ruleset is re-synced on the next project apply
  (dropping a renamed/removed/re-scoped pipeline), and switching a project to
  `check_run`-only reporting is refused while required checks are set. Requires
  the GitHub App to have the **Administration: write** permission. (#263)

## v0.93.1 — 2026-08-28

### Fixed

- **Trivy plugin: `scan-type: config` no longer dies on `--ignore-unfixed`.**
  `--ignore-unfixed` is a CVE-scan flag (image/fs/repo); `trivy config` is a
  misconfiguration scan with no fixed/unfixed axis and rejects the flag with
  `unknown flag: --ignore-unfixed` (FATAL). The plugin defaulted `ignore-unfixed`
  on and forwarded it to *every* scan type, so a `config` scan that never set it
  still inherited the flag and failed at runtime — invisible to `gocdnext
  validate`, only surfacing on the first real config scan. The flag is now gated
  out for `scan_type=config` in both the primary run and the failure-summary
  re-run. (#262)

## v0.93.0 — 2026-08-19

### Changed

- **Stage p95 now reflects each pipeline's latest 10 builds, not a 7-day
  window.** The per-stage `p95` badge on the pipeline row is computed over the
  latest 10 terminal builds instead of the rolling 7-day window, so a resolved
  regression tied to an old cache / runner / pipeline-definition shape ages out
  deterministically instead of lingering for a week. Pipeline-level Lead / Proc /
  C·A stay on the 7-day window, and the badge tooltip now names both windows so
  the side-by-side numbers can't be misread. Bounded by the existing
  `runs(pipeline_id, counter DESC)` index — ~10 index entries per pipeline, not a
  history scan. (#259)

### Fixed

- **Freeze-held approvals no longer count human wait time.** When an approval
  gate is held by an environment freeze, the gate and its stage now render a
  distinct **Freezing** state (amber + snowflake) across the run canvas, stage
  sections, and the pipeline row, with the live duration paused while the hold is
  active — the DB status stays authoritative (`awaiting_approval`), this is a
  presentation-only derivation. Approval-gate stages are also excluded from stage
  p95 and from the pipeline/project process-time aggregates: their wall time is
  human/QA wait, not compute, so it no longer inflates process time or paints a
  gate as the "slowest" stage. The exclusion is index-backed
  (`idx_job_runs_run_id`) and applies consistently to the project card, the VSM
  overlay, and the stage badges. (#260)

## v0.92.0 — 2026-08-19

### Added

- **Per-stage p95 duration on the pipeline row.** Each stage in the compact
  flow/list row now shows a `p95` badge (95th-percentile duration over the
  rolling 7-day window), alongside the existing Lead / Proc / C·A metrics, so
  long-tail build time is visible where operators already inspect each step. The
  slowest *comparable* stage is highlighted amber — approval/gate stages are
  excluded from that pick (their duration is human wait time, not compute) and
  say so in the tooltip. Reuses the existing batched metrics query (one extra
  `PERCENTILE_CONT(0.95)` over the same sorted group — no new request), and the
  badge is hidden when a stage has no duration sample. (#258)

## v0.91.1 — 2026-08-13

### Fixed

- **Trivy plugin: stop the rego check-skew noise and show findings on a failing
  gate.** A `scan-type: config` gate fetches the misconfig rego bundle from the
  registry at runtime; that bundle can outpace the pinned trivy binary's schema
  and fail to compile (`[rego] undefined ref … requestedamis` / "Failed to find
  embedded check, skipping"), which reads like the cause of the failure but is
  just noise. Config scans now pass `--skip-check-update` to use the checks
  embedded in the binary — deterministic (same plugin version ⇒ same checks),
  offline, skew-free. And when the report is written to a file in a machine
  format (sarif/json/cyclonedx), a failing gate now re-runs the scan as a human
  table so the findings that actually failed it are visible in the log instead
  of only an exit code plus the noise (best-effort, never changes the exit code;
  `--skip-db-update` rides both runs so an offline runner still gets the table).
  (#256)
- **Pipeline stage track wraps instead of overflowing.** A pipeline with many
  stages pushed the stage column into a horizontal scrollbar in the Flow/List
  view; the track now wraps onto multiple rows within its (bounded) column.
  (#257)

## v0.91.0 — 2026-08-11

### Added

- **Per-service scheduling override.** A `services:` sidecar already inherits the
  job's runner-profile scheduling (v0.90.0); it can now **override** it from the
  pipeline YAML with `node_selector` / `tolerations` — e.g. keep a database on a
  stable on-demand pool while the jobs run on spot. Precedence is agent baseline
  < job profile < service override: `node_selector` keys win on collision,
  `tolerations` are appended (≤20 each), affinity stays inherited. Values are
  validated at parse time against the apiserver rules (a typo fails `gocdnext
  validate`, not a Pending pod). Security: the override is apply-gated — a
  same-repo **PR-head** run (contributor-controlled, bypasses apply-time
  authorization) has its per-service `node_selector`/`tolerations` **stripped**
  so a PR can't pin a service to an arbitrary pool or tolerate arbitrary taints;
  the service still runs, inheriting the job's scheduling. (#254)

## v0.90.0 — 2026-08-11

### Added

- **Service (`services:`) pods inherit the job's runner-profile scheduling.** A
  run-shared service sidecar (postgres, redis, …) was placed with only the agent
  baseline `node_selector` / `tolerations` and no affinity — the profile's
  scheduling never reached it, so the default scheduler could land the service on
  a cold pool that has to scale up a node (slow service startup, and the service
  sitting apart from the jobs that use it). Each service now inherits the job's
  resolved `node_selector`, `tolerations` and `preferred_node_affinity`, merged
  with the agent baseline exactly like a task pod, so it lands on the same pool as
  the jobs that use it. Empty hints (or a job with no profile) keep the prior
  baseline-only behaviour. A service attaches to the run rather than one job, so
  it inherits the scheduling of whichever job brings the services up first; an
  explicit per-service override is a tracked follow-up. (#253)

### Fixed

- **Kubernetes pod/secret creates now ride out transient apiserver backpressure.**
  The agent's pod *waiters* were already resilient to HTTP/2 `ENHANCE_YOUR_CALM` /
  `ResourceExhausted` / 429 backpressure, but every `Create` stayed single-shot,
  so a service, job, or isolated pod (and the isolated assignment Secret) died on
  the first blip — the operator-visible `create service pod …: … stream terminated
  by RST_STREAM with error code: ENHANCE_YOUR_CALM`. The four creates now retry on
  the same capped-jitter policy, immediately on the happy path; a retry adopts an
  `AlreadyExists` left by a committed-but-lost response (unique names) instead of
  failing; and an ambiguous or partial create is reconciled through a cancel-safe
  delete, so a cancelled job can no longer leak an ownerRef-less assignment Secret
  or an unknown-state pod. (#252)

## v0.89.1 — 2026-08-10

### Fixed

- **Log pane no longer under-reports a job's line count.** A completed job's
  `log_lines` are shipped to the cold archive and purged, so `COUNT(*)` returned
  0 and the true total was only computed when a `head` window was fetched. Any
  headless read — the "recent log tail" drawer, a `?since=` cursor poll, the live
  2 s poll — then showed `Logs (50 of 50)` while the visible lines were, say,
  seq 590–602: the "total" was the size of the fetched window, not the job. Runs
  now carry a real `logs_total` (from the archive decode or a line count),
  surfaced through a shared UI helper so the full-run page and the drawer agree.
  The count is clamped to at least the visible lines (the SSE stream appends
  between polls, which could momentarily read `101 of 100`), the "(N omitted)"
  divider now shows in tail-only views, and the live poll keeps the head/omitted
  it already loaded instead of collapsing to a tail-only window. No log data was
  lost — the archive is intact and the download button always streamed it in
  full; this was purely the displayed count. (#250)

## v0.89.0 — 2026-08-10

### Fixed

- **Manually triggering an upstream-driven deploy now reuses the latest build.**
  A pipeline fed only by an `upstream:` material (a `deploy` driven by `build`)
  couldn't carry the upstream's run counter when triggered by hand: the run
  seeded from the deploy repo's HEAD with `cause=manual`, so
  `CI_UPSTREAM_RUN_COUNTER` was unset. Jobs using the shell form
  `${CI_UPSTREAM_RUN_COUNTER}` shipped a malformed `…version=1..<sha>`
  (ImagePullBackOff) while the strict `${{ CI_UPSTREAM_RUN_COUNTER }}` in the
  deploy marker failed at dispatch — **after** earlier jobs already mutated the
  environment. `TriggerManualRun` now resolves the pipeline's single `upstream`
  material to the **latest successful upstream run** and inherits its counter,
  commit **and** ref as a unit (the pull-side mirror of the fanout), so a
  hand-kicked or re-run deploy rebuilds the exact `1.<counter>.<sha>` the build
  produced and re-applies the **already-built image** — no rebuild. Falls back
  to the plain manual path when the upstream has no green run yet or the pipeline
  declares more than one upstream material. (#249)

- **Re-running an upstream/deploy run no longer fails with "no modification".**
  Such runs carry two revision slots (the git checkout + the branchless upstream
  material); the replay picked one non-deterministically and could land on the
  UUID slot. It now prefers the branch-bearing material, so the re-run resolves
  the git modification and re-deploys the same version. (#249)

## v0.88.1 — 2026-08-09

### Fixed

- **Environment card layout aligned with the design handoff.** The card header
  now lays out as flex — a `flex-row` utility couldn't override the shadcn
  `CardHeader`'s `grid` base (only a `display`-group utility like `flex` evicts
  it via `tailwind-merge`), so name / status / actions were misaligned. Name and
  status now sit left, "View deploy" / native-watch / actions right. The native
  deploy target became a compact pill beside the version (full detail in its
  tooltip + `aria-label`), the frozen note moved below the version/meta, and the
  explorer search field is compact instead of stretching the toolbar. (#247)

## v0.88.0 — 2026-08-09

### Added

- **Environment deploy history, counts, and redeploy.** Project environment
  cards gained a full deploy timeline. Each environment now persists a
  `total_deploys` counter — maintained transactionally on the create/cleanup of
  every deploy revision (single-statement CTEs, `GREATEST(…,0)` floor,
  replay-safe), so cards render counts with no `COUNT(*)` probe. A dedicated
  **full history page** paginates the timeline with a keyset `(created_at, id)`
  cursor, which stays deterministic even when two deploys share a timestamp. And
  a **"Redeploy current version"** action re-runs the environment's current
  deploy job: the server resolves "current" at request time (a stale UI can't
  redeploy an older revision), refuses frozen environments inside the same
  transaction as rollback, and records the result as a normal deploy — not a
  rollback. History views show "showing N of TOTAL". (#244, #246, #243)

- **Environment explorer toolbar.** Search environments by name / version /
  target, filter by All / Active / Frozen / No-deploy (each with a live count),
  and expand-all history — all client-side over the already-loaded set. (#242)

- **Environment card actions menu.** Per-environment actions (set target, remove,
  redeploy) collapse into a `⋯` menu so the card stays compact; its dialogs
  render outside the menu to survive the menu unmounting. (#241)

- **Freeze dialog suggests environments.** The change-freeze dialog now
  autocompletes known environment names instead of offering a blank
  free-text field. (#239)

- **PR-head config provenance on runs.** A run driven by a PR head's own
  ephemeral `.gocdnext` config now carries a banner making that provenance
  explicit on the run detail. (#238)

- **Searchable project label filter.** When a project carries many labels
  (e.g. `team:*`), the filter collapses to the first few pills plus a searchable
  "+N" menu instead of overflowing the toolbar. (#237)

### Fixed

- **Stable environment card history layout.** Expanding the history region no
  longer shifts the card's height as rows load. (#240)

## v0.87.0 — 2026-08-08

### Added

- **Preempted jobs now retry instead of failing (agent + server).** Spot-node
  preemption reclaims a job's pod mid-run (SIGTERM → exit 143); the agent used
  to flatten that into a plain failure, so a transient platform teardown counted
  as a real job failure ("task exited with 143, no reason"). The agent now
  reports a distinct `DISRUPTED` status **only** on a confirmed external teardown
  (preempt/evict/delete — a startup timeout or an in-pod SIGTERM still fails),
  and the server re-dispatches a new attempt (up to the reaper's cap) instead of
  failing the run. Jobs that mutate external state (`deploy:` / `environment:`)
  are **never** auto-retried — they fail terminal while **preserving** their
  logs/artifacts/test results, and a human reruns; a cancel that won the race
  lands `canceled`. New metric
  `gocdnext_jobs_disrupted_total{outcome=requeued|failed_capped|failed_unsafe_target|canceled}`.
  (#236)

- **Server log-batcher observability + bounded memory.** The per-stream log
  batcher dropped lines silently under backpressure, so a failing job's tail
  could vanish — making preempted/failed jobs look reasonless. New
  `gocdnext_log_lines_dropped_total{reason}` (plus a separate
  `gocdnext_log_batcher_session_discarded_total` for intentional discards) make
  the loss visible, and the buffer is now bounded by **both** line count and
  retained bytes (a 1 MB/line scanner cap meant a count-only bound had a large
  worst case) — configurable via `GOCDNEXT_LOG_BUFFER_MAX_LINES` /
  `GOCDNEXT_LOG_BUFFER_MAX_BYTES`. (#235)

## v0.86.1 — 2026-08-06

### Fixed

- **Job detail sheet showed the stale attempt after a rerun (web).** Rerunning a
  failed job dispatches a new attempt, but reopening **View status** kept showing
  the previous attempt's status and logs until a full page reload. The sheet
  cached its fetch result for the component's lifetime and never re-fetched on
  reopen — and because a rerun bumps the job's `attempt` in place under the same
  `jobRunId`, nothing about its identity changed to invalidate that cache. The
  sheet now re-fetches on every open (a snapshot-per-open), dropping any response
  that lands after a close/reopen so a late in-flight request can't overwrite the
  current attempt. The lazy-on-open fetch is preserved, and the drawer now
  requests `head=0` (tail-only, as it advertises) so a single open no longer
  pulls every job's 500-line head across a wide matrix run.

## v0.86.0 — 2026-08-06

### Added

- **Preferred node affinity on runner profiles (#231).** Runner profiles gain a
  `preferred_node_affinity` field — a SOFT Kubernetes node preference
  (`nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution`). Unlike the
  hard `node_selector` (which leaves a pod Pending when nothing matches), a
  preference only biases the scheduler, so a profile can prefer a node class and
  fall back to another when it is unavailable — the canonical use is spot-first
  with on-demand fallback. Each term is a weight (1–100) plus AND-ed match
  expressions (`In`/`NotIn`/`Exists`/`DoesNotExist`/`Gt`/`Lt`), validated
  server-side against the apiserver's own rules (`labels.NewRequirement`) with
  bounded totals. Configurable in the admin runner-profile editor (nested) and
  via the Helm `runnerProfiles[]` seed. Honoured by the Kubernetes engine for the
  task/job pod only — `services:` pods keep the agent scheduling baseline.

### Fixed

- **Agent tolerates transient Kubernetes API backpressure in the pod waiters
  (#229).** The isolated pod-per-job runner polls the apiserver while waiting for
  the prep and task containers to start/terminate. When the apiserver (or a proxy
  in front of it) applied HTTP/2 flood protection — `RST_STREAM` with
  `ENHANCE_YOUR_CALM`, surfaced by gRPC as `ResourceExhausted` — the waiters
  returned on the first error and failed the whole job. ENHANCE_YOUR_CALM is a
  retryable "slow down" signal (common under bursty API load such as spot-node
  churn); the six pod waiters now retry it with capped exponential backoff +
  jitter within the existing startup budget, honouring any server `Retry-After`,
  while non-transient errors (NotFound/Forbidden/…) and context cancellation still
  fail fast. Adds `gocdnext_agent_k8s_transient_retries_total{op,reason}` so a
  chronic rate is visible.

## v0.85.0 — 2026-08-05

### Added

- **Environment-freeze hold is visible on the approval gate (#227).** When an
  environment is frozen (#202), a waiting approval gate that governs it now shows
  it — where the operator actually decides. On the **project pipelines flow/list**
  (both views), the awaiting **APPROVE node** renders a distinct ice/frozen tone
  with a snowflake instead of the usual amber, and its Approve action is disabled
  with an "on hold — approval is paused while `<env>` is frozen" reason; **Reject
  stays available** (the server permits it during a freeze). The run-detail gate
  card carries the same signal as a drill-down. Previously the node looked
  identical whether or not the environment was frozen and clicking Approve failed
  with a 409 — exactly the surprise this removes. The hold is derived from the
  run's immutable snapshot via the same governance the approve/expiry paths block
  on, so the badge can never disagree with the actual block, and it is advisory:
  the server re-checks under locks on approve. Computed on the project page only
  while an approval is waiting (a focused, project-scoped snapshot lookup — no
  extra cost on the common poll, no VSM impact). New metric
  `gocdnext_gate_freeze_annotation_errors_total{surface,kind}`.

## v0.84.0 — 2026-08-04

### Added

- **Same-repo PR-head config (#223).** For a GitHub same-repo pull request on a
  project that has opted in — a new admin-only `trust_same_repo_pr_config` toggle,
  default off — the matched repo pipelines now run from the **PR's own `.gocdnext/`
  (head config)** instead of the default-branch definition, so a contributor can
  validate a pipeline change on the very PR that introduces it. Everything else stays
  on the base flow with zero extra fetch: forks, GitLab/Bitbucket, `system_managed`
  pipelines, and toggle-off. The head controls only the executable graph (stages,
  jobs, services, variables); the base envelope (materials, concurrency, supersede,
  notifications) is preserved and every compliance policy is re-applied to the head
  definition inside the run transaction. Fail-closed throughout — a missing or
  ambiguous SCM binding, or any fetch/parse/validation error, blocks the repo
  pipelines (`422`/`503`) while the mandatory `system_managed` pipelines always run
  base, dispatched first so a slow contributor branch never delays them. A full rerun
  of a `pr_head` run is refused with a typed `422` (individual job rerun and
  re-triggering the PR still work). New metric
  `gocdnext_pr_head_resolution_seconds{outcome}`. Same-repo is decided by immutable
  provider repo ids, never by URL or name.

### Documentation

- **Plugin-arg interpolation `${VAR}` vs `${{ }}` clarified, with the SonarQube token
  pattern documented (#222).** Runtime shell expansion (`${VAR}`) vs gocdnext
  substitution (`${{ }}`) were easy to confuse in plugin `args:`; the reference now
  spells out which resolves where, using `-Dsonar.token=${SONAR_TOKEN}` as the
  worked example.

## v0.83.1 — 2026-08-03

### Fixed

- **`npm-publish` plugin: `ENEEDAUTH` against a path-based private registry (#220).**
  Publishing to a Nexus/Artifactory registry with a path (`.../repository/<name>`)
  failed with `need auth … You need to authorize this machine` even with a valid
  credential — and no `Authorization` header was sent at all. The plugin stripped
  the registry's trailing slash before `npm publish` / `npm view --registry`, but
  npm resolves per-registry auth by the registry's canonical nerf-dart, which
  always ends in `/` (`//host/path/:_authToken`), so the no-slash registry missed
  the with-slash key the plugin had written. It now passes the trailing-slash form
  to `npm`, matching the key. Both `basic` and `token` auth were affected;
  root-path registries (`registry.npmjs.org`) were not.

## v0.83.0 — 2026-08-02

### Added

- **Environment freeze holds migration jobs, not just deploys (#206).** A change-freeze
  (#202) stopped *deploys* into a frozen environment, but the risky operation a freeze
  most needs to stop often runs *just before* the deploy — a schema migration, a data
  backfill. Any job can now carry `environment:` to declare which environment it acts on
  even when it is not a `deploy:` job, and the freeze holds it at the same admission
  boundary: while `production` is frozen, a job with `environment: production` stays
  queued instead of being assigned. Freeze governance is computed from a superset of the
  gate's deploy environments (so a gated migration is covered), while the deploy-only
  admission path is unchanged. Closes the gap where a freeze blocked the promotion but
  not the migration it depended on.

- **Approval gates now expire (#205).** An abandoned gate had only two exits — a
  human clicking, or supersede cancelling it when a newer run arrived — so a gate
  nobody returned to kept its run in `running` indefinitely. Every gate now carries
  a window, **7 days by default and with no YAML required**, set fleet-wide via
  `GOCDNEXT_APPROVAL_DEFAULT_TIMEOUT` (accepts Go duration syntax; `never`/`off`
  disables it). Per-gate `timeout:` overrides the default; `timeout: never` opts a
  gate out entirely, for the compliance-window and scheduled-release cases.
  Precedence is gate → server default → never.

  An expired gate terminalises its run as **`canceled`, not `failed`** — the
  dashboard's success rate is `success/(success+failed)` with canceled excluded,
  so reporting abandonment as failure would silently degrade every pipeline's
  metric. The run carries `cancel_reason = "approval timeout (<window>) on gate
  <name>"` and the gate records `decision = expired`, distinct from a rejection.
  Each expiry increments `gocdnext_approvals_expired_total` and *attempts* an
  `approval.expired` audit event — the audit write is best-effort and logged on
  failure, matching the audit package's contract that losing a row must never
  undo an action that already committed. The DB terminalisation reuses supersede's
  in-transaction cascade, so a run's still-executing jobs are cancelled too —
  gates are armed from run creation, so a stage-0 build can be running while a
  later gate times out. After the commit, `CancelJob` frames, `services:` teardown
  and the GitHub check close are pushed. The check close matters because expiry
  terminalises straight to canceled and skips the `JobResult` path that normally
  reports a conclusion; without it a check opened for the run would sit
  `in_progress` on the PR forever.

  Those post-commit effects are **best-effort, on the same footing as the API
  cancel path** — not supersede's durable claim/lease/replay. The cancel itself is
  committed and never at risk; what can be lost is promptness. Missed `CancelJob`
  frames are recovered by the agent reconnect-replay and the reaper, but a
  `services:` teardown that reaches no connected k8s agent is **not** retried, so
  pods can leak until a manual sweep. In practice that needs a gate whose window
  is short enough to expire while jobs are still running — the 7-day default
  leaves nothing running to leak. Durable retry for this path is tracked
  separately.

  The candidate scan is keyset-paginated with a cursor that resumes across sweeps
  and wraps at the end of the queue. That is a correctness requirement, not a
  tuning choice: whether a gate expired is only knowable after reading its run
  definition, so any single capped query truncates the set before that filter runs
  and lets a wall of `never` gates permanently hide an expirable one behind them.

  On first boot after upgrading, the pre-existing backlog of abandoned gates is
  expired, bounded at 50 runs per sweep so it drains over several ticks instead of
  arriving as one burst of audit rows, agent frames and check updates.

### Fixed

- **A canceled running job now records `canceled`, not `failed` (#207).** Cancelling a
  job mid-execution recorded it as `failed`, so an intentional cancel polluted the
  dashboard's failure metric and DORA — a deliberate stop looked like a broken build.
  The terminal status is now derived server-side from the cancel request: a stamped
  cancel wins over the agent's reported result, deterministically. Stage/run rollups
  count canceled distinctly (a canceled job no longer closes its stage green); a
  `needs:` dependent of a canceled upstream is **skipped**, not failed (a cancel's
  fallout stays off the failure metric), while a failed/absent upstream still fails
  loud; the offline-agent reaper and server-managed native deploys are consistent, so a
  canceled deploy records a `canceled` revision (excluded from DORA). Also fixes the
  metric label spelled `cancelled` that bucketed every canceled job as `unknown`.

- **The approval-expiry sweeper pauses under an environment freeze (#208).** The new
  expiry sweeper was blind to freeze (#202): a change-freeze longer than a gate's window
  silently cancelled the very pending production gates the freeze exists to protect. The
  freeze check is now authoritative *inside* the cancel transaction (a pre-scan races a
  concurrent freeze), and lifting a freeze grants a fresh full window measured from the
  unfreeze — a gate that sat through a two-week freeze is not cancelled the instant it
  lifts. A rerun that re-parks a gate between the scan and the cancel is no longer
  expired out from under itself. `off` is accepted as a synonym for `never` on the
  per-gate `timeout:`.

- **`timeout:` on an approval gate did nothing.** The key was accepted by the YAML
  schema and merged by `extends`, but never lowered into the domain type, so the
  documented auto-cancel behaviour silently never ran — a pipeline that set
  `timeout: 24h` waited forever. Now enforced, with validation: out-of-range
  (below `1m`, above `2160h`), negative, ambiguous `0`, and the `7d` day-suffix shape
  Go's duration parser rejects all fail at apply time with an actionable message
  instead of being dropped. `timeout:` on a non-approval job remains parsed and
  unenforced — execution timeouts are tracked separately.

## v0.82.0 — 2026-07-31

Environment change-freezes: a maintainer can stop all promotion to a deploy
environment, enforced by the system rather than by asking approvers to hold off.

### Added

- **Environment change-freeze (#202).** Approval gates answer *who* may approve,
  never *whether anyone should right now* — during a month-end close, a holiday or
  an incident the only lever was telling approvers "don't approve". A maintainer can
  now freeze an environment: while `production` is frozen, gocdnext admits **no**
  promotion to it — approving a gate that governs it returns 409, its deploy jobs
  stay queued with `queue_reason=frozen-deploy:<env>`, and rollback returns 409. A
  reason is required and lands in the audit log in the same transaction as the
  freeze itself, so a freeze can never be recorded without who set it and why.
  `PUT`/`DELETE /api/v1/projects/{slug}/environment-freezes/{name}`, maintainer-gated.

  Three things worth knowing operationally:

  - **An environment does not have to exist yet.** Environment rows are created at
    the first deploy, so freezes are keyed by `(project, name)` — you can freeze
    `production` before anything has ever shipped there, which is precisely the
    deploy a freeze most needs to stop. Such a freeze shows up as a card of its own,
    and survives deleting and re-creating the environment.
  - **The name must match `deploy.environment` exactly**, including case: freezing
    `production` does not block a pipeline that declares `prod`.
  - **It holds the deploy job, not the run.** A stage with a frozen `production`
    deploy and a dispatchable `staging` one still ships staging; the run shows the
    freeze as its dominant queue reason.

  The guarantee is at the **admission boundary**: once the endpoint returns, nothing
  new is admitted. A deploy admitted *before* the freeze committed still finishes —
  cancelling in-flight work is deliberately out of scope.

  Viewers see *that* an environment is frozen and since when; the reason and the
  actor are maintainer-only, since a reason routinely names an incident.

## v0.81.0 — 2026-07-30

argocd plugin: verify TLS against an internal CA via a new `ca_cert` input.

### Added

- **argocd plugin — `ca_cert` input (verified TLS for an internal CA).** An Argo CD
  server behind an internal/corporate CA made the CLI fail `x509: certificate signed
  by unknown authority` (the image ships only the public CA bundle). The plugin now
  takes a `ca_cert` PEM, writes it to a file, and passes `--server-crt` so the chain
  is **verified** — the MITM-safe alternative to `insecure` (which skips verification
  entirely). The two are mutually exclusive (setting both fails fast, since
  `--insecure` would silently defeat the CA); a `ca_cert` without a
  `-----BEGIN CERTIFICATE-----` block also fails fast rather than degrading into a
  murky connection error.

## v0.80.1 — 2026-07-29

go plugin: absolute GOMODCACHE/GOCACHE for Go 1.26 (hotfix for v0.80.0's Go 1.26 bump).

### Fixed

- **go plugin — absolute `GOMODCACHE`/`GOCACHE` (Go 1.26).** Go 1.26 hard-rejects
  a relative `GOMODCACHE`/`GOCACHE` (`must be absolute path`) — v0.80.0's bump to
  Go 1.26 surfaced it, since the plugin redirected the caches to relative
  `.go-mod`/`.go-cache` (which Go 1.25 tolerated). Any relative value — the
  default **or** an explicit `variables:`/profile/env override — is now anchored
  to `$PWD` (absolute), still resolving under the working dir so the `cache:`
  paths are unchanged. Caught by re-validating a real project on the bumped
  plugin.

## v0.80.0 — 2026-07-29

Configurable GitHub check reporting + the PR "Re-run" button wired; go plugin honors go.mod's toolchain.

### Added

- **Per-project GitHub check reporting mode (#198).** A new *Settings → GitHub
  checks* control picks how each run reports to GitHub: `both` (the rich Check
  Run **and** the legacy Commit Status — the default), `check_run` only, or
  `commit_status` only. The effective mode is persisted per-run so a mid-run
  settings change can't strand the reporting, and switching off the commit
  status warns that a branch-protection *required* check may need repointing.
- **GitHub App re-run — the PR "Re-run" button now works (#199).** gocdnext now
  receives the GitHub App's `check_run` `rerequested` webhook on a dedicated
  `/api/webhooks/github/app` route (verified against the App's own webhook
  secret) and re-runs the corresponding pipeline. Exactly-once + crash-safe (a
  per-delivery ledger claims in the same transaction that creates the rerun), and
  re-running an already-active run is rejected with `409` instead of duplicating
  it. Requires the GitHub App to be configured with a webhook secret + the
  `check_run` event subscription.

### Fixed

- **go plugin — honor `go.mod`'s toolchain; bump base to Go 1.26 (#197).** The plugin shipped
  `golang:1.25-alpine`, and the official image pins `GOTOOLCHAIN=local`, so any project
  whose `go.mod` required a newer Go (e.g. `go 1.26.1`) failed on the first command
  (`go.mod requires go >= …; GOTOOLCHAIN=local`) — contradicting the plugin's "serves
  any go.mod project" contract. The entrypoint now defaults **`GOTOOLCHAIN=auto`**, so
  the `toolchain` directive is honored and the required toolchain is downloaded on
  demand into the already-cached `$GOMODCACHE`; the base image is bumped to
  `golang:1.26-alpine`. New optional `toolchain: local` input restores the hermetic
  (no-download) behavior for air-gapped runners. Adds the plugin's first
  `entrypoint_test.sh`, and fixes the `cache:` example (one path per `hash` token,
  key on `go.mod`+`go.sum`, monorepo `working-dir` shape).

## v0.79.0 — 2026-07-28

npm-publish: basic auth for private registries.

### Added

- **npm-publish plugin — basic auth (#195).** The plugin now publishes to
  npm-compatible **private** registries that use username/password — Nexus,
  Artifactory, Verdaccio, GitHub Packages — not just token registries. New
  `auth` (`auto`|`token`|`basic`), `username`, `password` inputs (`auto` picks
  basic when a username+password are set, else token). The credential is
  base64'd into a user-scoped `.npmrc` (never argv/workspace, `chmod 600`), and
  a registry URL with embedded `user:pass@host` is rejected fail-closed so it
  can't leak into logs/argv. Monorepos fan out with a `parallel.matrix` over the
  package dirs.

## v0.78.0 — 2026-07-28

Observability phase 2 — reclaim, drain, and gRPC metrics.

### Added

- **Job reclaim metrics (#191).** `gocdnext_jobs_reclaimed_total{reason,outcome}`
  (reason `stale`|`register_fence`; outcome `requeued`|`failed_max`|`skipped`|`error`)
  and `gocdnext_job_reclaim_sweeps_total{reason,outcome}` (counted once per sweep,
  so a top-level sweep failure — a DB blip before any per-job result — is visible
  where the per-job counter can't be). Requeue churn from the reaper and the
  register-fence is now observable.
- **Agent drain metrics (#191).** `gocdnext_agent_drain_total{outcome}` (`clean`|
  `abandoned`) and `gocdnext_agent_drain_duration_seconds{outcome}`, emitted
  server-side at stream close — so a `helm upgrade` / scale-down drain (#178) is no
  longer a black box. `clean` means no in-flight jobs were left; `abandoned` means
  jobs were still running and got requeued.
- **gRPC server metrics (#191).** `gocdnext_grpc_server_started_total`,
  `gocdnext_grpc_server_handled_total{grpc_method,code}`, and (unary-only)
  `gocdnext_grpc_server_handling_seconds`. Hand-rolled interceptors so the Connect
  bidi stream — the log-line firehose — pays **no per-message cost** (the stream
  interceptor records once at open/close and never wraps RecvMsg/SendMsg).
- **Dashboard panels (#191).** The starter Grafana dashboard gains a Fleet &
  Autoscaling row (queue depth incl. `dispatchable`, the KEDA signal → desired
  replicas, fleet saturation) and a gRPC & job-lifecycle row (reclaim + sweep
  errors, drain outcomes, gRPC rate/errors/latency).

## v0.77.0 — 2026-07-27

A queue-depth signal for agent-fleet autoscaling.

### Added

- **`gocdnext_queue_depth{stage_status="dispatchable"}` (#185).** A new value on
  the queue-depth gauge counting jobs that can be handed to an agent *right now* —
  queued, in their run's active (lowest-ordinal non-terminal) stage, unassigned,
  not an approval gate, and not held behind a `concurrency: serial` gate. Unlike
  `queued` (runs) and `pending` (queued+running jobs across all stages) it
  excludes future-stage, running, and serial-gated work, so an HPA/KEDA agent
  scaler can target it — `ceil((dispatchable + running) / capacity)` — without
  over-provisioning for jobs that can't run yet. Fed each scheduler tick from a
  bounded aggregate (drives from the partial `idx_runs_status`, no schema change).
  The graceful drain (#178) is what makes the scale-down it unlocks safe. Ships
  with an opt-in KEDA `ScaledObject` in the platform Helm chart.

## v0.76.1 — 2026-07-27

A parser round-trip fix.

### Fixed

- **`deploy:` block survives a YAML round-trip (#171).** `parser.Emit` (the
  reconstruction behind `GET /api/v1/pipelines/{id}/yaml`) never emitted the
  `deploy:` block, so re-applying the emitted YAML silently demoted a deploy job
  to an ordinary one — no deployment revision recorded, and no native deploy if
  the environment had a registered target. `jobToDef` now emits it (environment
  + version + revision + native target), mirroring the parse side.

## v0.76.0 — 2026-07-27

GitHub PR checks that link straight to the run.

### Added

- **Commit status alongside the check run.** For each pipeline gocdnext now posts
  BOTH a check run (`gocdnext / <pipeline>` — the rich, GitHub-hosted view) AND a
  commit status (`ci/gocdnext/<project>/<pipeline>` — a plain row whose link goes straight
  to the run, the UX teams migrating from Woodpecker/GoCD expect). The commit
  status is best-effort: it needs the App's **`Commit statuses: write`**
  permission (separate from `Checks: write`); without it the status is skipped
  with a WARN and the run never fails. Either identifier can be required via a
  branch ruleset.

## v0.75.0 — 2026-07-25

Graceful agent drain: a `helm upgrade`, scale-down, or pod delete no longer
SIGKILLs in-flight jobs. On `SIGTERM` the agent stops taking new work, keeps its
running jobs and stream alive until they finish or a bounded budget expires,
flushes their results, then exits. Jobs that outlive the budget are requeued by
the existing reaper exactly once. This is also the prerequisite that makes
HPA/KEDA scale-down safe.

### Added

- **Graceful agent drain on SIGTERM (#178).** SIGTERM is now a drain *trigger*,
  not a hard cancel. The agent:
  - stops accepting new dispatch and tells the server (a new `Draining` wire
    signal) so it stops routing work to a departing agent;
  - keeps the gRPC stream + heartbeats alive and waits for in-flight jobs up to
    `GOCDNEXT_DRAIN_BUDGET` (default `5m`; `<=0` opts out of the wait);
  - on a clean finish, flushes buffered results and waits for the server EOF —
    proof every `JobResult` was processed (`CompleteJob`) — before teardown;
  - on budget expiry, aborts the still-running jobs (preserving any whose result
    already crossed the wire), suppresses their late output, and leaves them to
    the reaper. `GOCDNEXT_DRAIN_FLUSH_TIMEOUT` (default `45s`) bounds the whole
    flush.
  A second SIGTERM force-exits. The Helm chart adds `terminationGracePeriodSeconds`
  and a render-time guard so k8s can't SIGKILL mid-drain.
- **Server `ready` gate for agent sessions (#178).** A just-registered session is
  no longer schedulable until its `Connect` stream is live (a two-phase
  `ClaimConnect`→`MarkReady` CAS), closing a latent window where a job could be
  dispatched to a session with no consumer. A second `Connect` on the same
  session is rejected; `AgentsOnline` counts only ready, non-revoked sessions.
- **`attempt` (requeue generation) in the run-detail API (#178).** Each job now
  reports `attempt` (0 on first dispatch, +1 per reaper requeue) via
  `GET /api/v1/runs/{id}`, so a retried job — including one requeued by a drain
  timeout — is visible to clients. Required field; `0` is emitted on the wire.

### Fixed

- **Coverage rows are cleared on requeue and manual rerun (#178).** A requeued or
  re-run job no longer inherits stale `coverage_reports` (logs, test results and
  artifacts were already cleared; coverage was the gap).
- **Server-side duplicate-dispatch guard (#178).** Re-recording the same
  `(job, attempt)` is a no-op — no second frame, no double capacity decrement.

## v0.74.0 — 2026-07-24

Agent performance for production: the job clone is bounded, and the agent now
exports metrics — including the phase timing that measures the clone win.

### Added

- **Agent Prometheus `/metrics` endpoint (#176).** The agent exported nothing;
  log-line loss under backpressure was a WARN every 30s and fleet saturation was
  only visible indirectly. New series:
  - `gocdnext_agent_log_lines_dropped_total` — log lines the agent dropped
    because the outbound buffer was full (dropping is deliberate; blocking would
    deadlock the job). The only signal that a truncated build log is loss, not
    silence.
  - `gocdnext_agent_job_duration_seconds{phase}` — wall-clock per phase
    (`prep`, `task`, `post_job`), observed even on failure/cancel so the
    histogram is not biased to successful runs. **`{phase="prep"}` is how you
    measure the #177 clone win** — compare it before and after adopting the
    bounded clone.
  - `gocdnext_agent_jobs_running{agent}` / `gocdnext_agent_capacity{agent}` —
    per-agent running vs configured capacity, collected server-side from the live
    session registry (no agent scrape needed). The fleet-saturation signal;
    alert on the ratio.

  The endpoint is off by default and gated by `GOCDNEXT_METRICS_ADDR` (unset →
  loopback, empty → disabled, value → that address). It is unauthenticated, like
  the server's `/metrics`; restrict it with a NetworkPolicy before enabling on a
  shared cluster (the chart ships one).

### Changed

- **The per-job git clone is bounded with `--filter=blob:none` (#177).** In
  isolated mode jobs do not share a workspace, so the clone is paid once per job,
  not per run — a fan-out of N jobs on one commit was N concurrent full clones of
  the same repo, and on a mature repo the clone dominates startup. The partial
  clone stops transferring whole-repo blob history (blobs fetch lazily at
  checkout) while keeping every ref, so an off-branch revision still resolves
  exactly as before. `--no-checkout` avoids hydrating the default branch's tip
  when a revision is pinned. On a remote without partial-clone support it falls
  back once to a full clone, and a credential embedded in a material URL is now
  scrubbed from the clone's logs, streamed git output and errors.

### Security

- A credentialed material URL (an injected bearer) no longer reaches the prep
  init-container log, the streamed git output, the returned error or
  `JobResult.Error` — a pre-existing leak, closed while unifying the clone path
  (#177). `--` precedes the clone positionals so a hostile URL like
  `--upload-pack=…` is treated as a path, never a git option.

## v0.73.0 — 2026-07-22

Adopting native ArgoCD deploys no longer costs you your release label, and a team
can describe its own deploy target in the repo.

### Added

- **`deploy.revision` — the correlation anchor, separated from the ledger label
  (#169).** `deploy.version` carried two jobs: the version shown on the Environments
  card, and the anchor the native watch matches against the SHA ArgoCD reports. Native
  therefore demanded the string *be* a SHA, so a release label like
  `1.${{ CI_UPSTREAM_RUN_COUNTER }}.${{ CI_COMMIT_SHORT_SHA }}` — explicitly valid for a
  tracking-layer deploy — failed terminally.

  The anchor is now resolved as a ladder: an explicit `revision:` wins, else a
  SHA-shaped `version` stays a deliberate pin (unchanged), else the run's own commit. A
  non-SHA `version` no longer fails. The ladder carries a post-condition on its
  **output** — the anchor is a full 40-hex SHA or a terminal error — which also closes a
  latent hole: the previous code returned the run's commit *unvalidated*, so a non-git
  material could pin the watch to a tag or a UUID and stall until the deadline.

  Note the fallback assumes the run's commit is the Application's **source** revision.
  If your manifests live elsewhere (a separate GitOps repo, a chart, a monorepo path),
  pin `revision:` — otherwise the watch waits for a revision that never arrives.

- **`deploy.target` — declare the native deploy target in the pipeline.** The pipeline
  owns the ArgoCD base target (`cluster`, `application`, `namespace`, `sync_mode`) and
  nothing else: the approval gate is never expressible from YAML, and rollout routing is
  preserved rather than cleared by a value the file cannot describe. Applied at
  **dispatch** (the automatic apply path has no authenticated user), while apply still
  gates shape and cluster existence so a typo fails fast.

  Refused when it would be unsafe: a **gated** target (remove `deploy.target` or ask an
  admin to ungate), a change to the Application's identity on a target with **pinned**
  rollout routing (it would sync one Application while promoting another's Rollout), and
  **conflicting** declarations for one environment (the target is 1:1 with it, so two
  would flip it between runs — the apply fails naming both jobs).

- **`allow_declarative_targets` on a cluster (#174).** Self-service is a property of the
  cluster: an **open** cluster (empty `allowed_projects`) permits it, since any project
  could already target it; a **governed** one denies it by default, because an admin
  curated who may use it; the new flag opts a governed cluster in, still limited to the
  listed projects.

### Changed

- **Rollout control lives in one place — the Rollouts tab.** Gate Approve/Reject existed
  both there and on the Environments card, while direct Promote/Abort was tab-only. The
  card now reports and links to the exact rollout a gate pinned (cluster + namespace +
  name); the tab acts. **Approving therefore requires maintainer access** — the
  approve/reject API route stays viewer-level by design, so a viewer named as an
  approver can still vote via the API.
- The correlation revision is surfaced next to the version in the rollout, gate and
  degraded states, which previously replaced the chip text and hid it exactly when a
  stalled deploy needed debugging.

## v0.72.2 — 2026-07-22

### Fixed

- **A tracking-layer deploy is no longer judged by the native git-SHA rule.** The
  native takeover resolved the deploy marker — which enforces the native-only git-SHA
  correlation requirement — *before* settling whether the environment has a registered
  deploy target (it is `TakeOver` that reports "no target"). So a plain tracking-layer
  deploy whose `deploy.version` was not a commit SHA failed **terminally** at dispatch
  instead of falling through to the plugin/agent path — even with no target registered
  and no ArgoCD Application anywhere. That contradicted the documented default: an
  image tag or a semver is explicitly valid for a tracking-layer deploy, so a pipeline
  shipping a GoCD-style `1.<counter>.<short-sha>` tag broke on upgrade to v0.72.0. The
  scheduler now asks whether a target exists first; a registry/DB error still fails
  closed, so a native deploy is never silently downgraded to the plugin path.

## v0.72.1 — 2026-07-22

### Fixed

- **The Rollouts tab no longer shows on a project that has no rollout.** A service
  that ships a plain `Deployment` has no Argo `Rollout`, so the tab only ever led to
  a cluster/namespace form that could never return anything — it read as *"fill this
  in"* when the real answer was *"there is nothing here"*. The tab is now derived
  from the project's **rollout-aware deploy targets** (the same source the selector's
  quick-pick uses), fetched in parallel with the detail the layout already loads, so
  it costs no extra wall-clock. The deploy-targets read is maintainer-gated, so a
  viewer's `403` collapses to "no tab" — which matches the rollouts read being
  maintainer-gated too. The route stays reachable by URL, and for anyone who lands
  there the empty state now **explains itself** (why there is nothing, and where to
  register a rollout-aware target) instead of showing bare inputs.

## v0.72.0 — 2026-07-21

The **native ArgoCD deployment provider and gate-driven Argo Rollouts control**
(ADR-0001) — gocdnext observes and controls a delivery, ArgoCD stays the
reconciler. Server-managed (no agent), reached through the registered-cluster
transport.

### Added

- **Native ArgoCD deploy provider (Phase 1).** Register a deploy target per
  environment (`provider: argocd`, cluster/application/namespace, `sync_mode:
  trigger | observe`); the server observes the Application's sync/health, drives
  a manual sync in `trigger` mode, and tracks convergence through a **resumable,
  claim/lease-fenced watch loop** — a server restart mid-deploy reclaims the
  watch and continues. Maintainer-managed targets with a dialog; the Environments
  card surfaces the target and a **live in-flight deploy chip**; a role-sanitised
  `/deploy-watches` read backs it (#154, UI-1/2/3, #157).
- **Gate-driven Argo Rollouts control (Phase 2).** A canary paused at an
  indefinite `pause: {}` step maps to a gocdnext **approval gate** — approve →
  `Promote`, reject → `Abort` (**reverts traffic to the stable ReplicaSet, not a
  Git revert**). Reuses the hardened voting/quorum/groups engine. Each pause step
  arms a **fresh gate token** (a stale tab voting on a superseded step → 409); the
  deploy **never finalizes success while the Rollout is still progressing**
  (no-early-finalize); the deadline is suspended only while awaiting the human;
  control mode **fails closed** on an observe error (never App-health finalize);
  `governing_gate` and the rollout routing are **admin-only** to edit on a gated
  target (separation of duties). Promote/Abort act on the **pinned** Rollout
  identity resolved at arm time, never a re-discovery (#158).
- **Rollouts dashboard** (`/projects/{slug}/rollouts`). Live canary and
  blue-green panels — steps timeline, traffic split, revision strip, AnalysisRun
  panel, and blue-green active/preview blocks. Gate correlation surfaces
  **Approve/Reject** on the exact Rollout a gate governs; **direct Promote/Abort**
  for non-gated rollouts (fail-closed with a 409 when a gate is armed — a gated
  decision must flow through the audited vote path). A **quick-pick** of the
  project's configured rollout targets removes the guess-the-namespace trap (the
  Rollout CR lives in the workload namespace, not the `argo-rollouts` controller
  ns) (#162, #163, #164, #165, #166).
- **Rollouts read API** — list + rich observe (steps, current step, phase/message,
  stable/pod hashes, image, analysis), role-sanitised (#162).
- **AnalysisRun state** surfaced read-only on observed rollouts (Phase 2c, #159).
- **Admin-only environment hard-delete.** Removes the environment and its deploy
  history; refuses with **409** while a deploy is active. Environments are lazy,
  so a later deploy to the same name re-creates it empty (#161).

### Fixed

- **Fail loud when a cluster API response exceeds 4 MiB** instead of silently
  truncating the read (#160).
- **Manual ArgoCD sync inherits the Application's `syncOptions`** — a triggered
  sync no longer drops options the App declares (#152).
- **Collapse the cluster existence/authorization oracle** across resolution
  flows so a caller can't distinguish "no such cluster" from "not authorized"
  (#155, #156).

### Docs

- Document the native ArgoCD deploy provider and the gate-driven rollout model,
  including **Reject = abort (traffic → stable), not a Git revert** (#153).

## v0.71.1 — 2026-07-04

### Fixed

- **Pipelines toolbar no longer wraps/misaligns at narrower widths (e.g. a
  MacBook's default resolution).** The DURATION trend pill plus a fixed-width
  search formed an `ml-auto` cluster inside a wrapping flex row, so below a certain
  content width the whole cluster dropped to a second, right-aligned line. The
  cluster now flexes into the row and the search is elastic (shrinks, capped at
  16rem), keeping the toolbar on one line; wide screens and mobile are unchanged.

## v0.71.0 — 2026-07-03

### Added

- **Latest-wins supersede for approval-gated pipelines (#97).** Opt-in per
  pipeline via `supersede: off | branch | pipeline` (default `off`). With
  `concurrency: parallel`, N triggers used to pile N runs up at an approval gate
  — and approving an older one could deploy a stale revision over a newer. Now,
  when a newer run in a lane becomes a pending contender at a gate, older pending
  runs in that lane are cleared (canceled + `superseded_by`, rendered as a muted
  "superseded by #N" badge that links to the winner). A **lane** is
  `(pipeline, ref)` for `branch` and `(pipeline)` for `pipeline`
  (tag/manual → per-pipeline), so feature branches are independent lanes. The
  supersede is env-aware: a newer run at the *staging* gate does not clear an
  older run pending the *prod* gate.

  The hard guarantee is at dispatch — a **backstop** makes it impossible to
  dispatch a stale deploy. At approve, a gate-pass marker is written per
  `(lane, environment)` under an advisory lock; at dispatch, a deploy is refused
  when a newer non-canceled run in the lane already cleared the gate for that
  environment. Fail-closed, drift-safe (the gate→env graph resolves against a
  definition snapshot on the run), and rollbacks are exempt. Superseded runs'
  effects — CancelJob frames, service cleanup, GitHub check close, a unified
  `run.superseded` audit — fire exactly-once via a durable claim/lease/replay.

  Service pods are generation-aware: `runs.service_generation` bumps on a
  same-`run_id` revive (RerunJob) and rides on each pod's name + label, and every
  cleanup carries the generation it was decided at (captured atomically with the
  supersede/cancel/completion). A revived run therefore builds fresh
  higher-generation pods that a stale cleanup cannot tear down.

  Three low-cardinality metrics land alongside: `gocdnext_runs_superseded_total`,
  `gocdnext_supersede_backstop_errors_total`, `gocdnext_supersede_lock_busy_total`.

## v0.70.1 — 2026-07-01

### Fixed

- **Security dashboard now ingests real artifacts — gzipped-tar SARIF (#148).**
  The agent stores every artifact as a gzipped tar (`runner.TarGzPath`), but the
  server fed the still-compressed object straight to the SARIF JSON decoder, so a
  real scan's report failed with `sarif: decode: invalid character '\x1f'` (the
  gzip magic byte) and nothing was ever ingested — the dashboard only worked in
  tests that seeded raw bytes. Ingestion now gunzips + untars and parses every
  `*.sarif` entry (a non-gzip stream is still handled as a raw SARIF), with
  bounded reads. This was masked until `artifacts.when` (v0.70.0) let a blocking
  scan publish its SARIF on a red job.

## v0.70.0 — 2026-07-01

### Fixed

- **`artifacts.when` is now honored — blocking scanners can publish SARIF
  (#146).** The field (`on_success` | `on_failure` | `always`) was documented
  and parsed but never wired: it was dropped at parse, never reached the agent,
  and the agent uploaded artifacts only when every task succeeded. So a blocking
  scanner (`exit-code: 1` on a finding) failed the job and its SARIF never
  uploaded — the Security dashboard only ever saw clean scans, never the
  findings that failed the build. Plumbed end-to-end (domain → parser → proto
  `JobAssignment` → scheduler → agent) and evaluated in both exec paths
  (shared + isolated), including the task-error, non-zero-exit, and coverage
  `fail_under` failure branches. Use `artifacts.when: always` on a blocking
  scanner so it fails the job **and** feeds the dashboard.
- **Compliance no longer forces `push` onto `pull_request`-only pipelines
  (#147).** A governed project unioned a `push` trigger onto every pipeline, so
  a `when.event: [pull_request]` pipeline (e.g. a PR-check pipeline) also fired
  on every push to the default branch. Now only pipelines that already fire on
  push get the non-suppressible hardening (path/branch narrowing stripped);
  PR-only / tag / manual pipelines are left untouched, and the synthetic
  `_compliance` pipeline is created to carry push enforcement whenever no user
  pipeline fires on push. Enforcement is preserved; PR-only pipelines keep their
  semantics.

## v0.69.0 — 2026-06-30

### Added

- **DAST baseline scanner plugin — `nuclei` (#70).** Scans a *running* target (an
  ephemeral app via `services:`, or a deployed env) and emits SARIF straight into
  the Security dashboard, closing the last scan-type gap (SAST/SCA/secret/image/IaC
  were covered, DAST wasn't). v1 is an unauthenticated baseline + API-spec-driven
  scan, **hardened by default**: no auth/header input (no secret on argv), OAST
  off, HTTP redirects off, HTTP templates only, templates pinned + baked (never
  updated at runtime); a `spec:` has its base URL (incl. nested OpenAPI `servers`)
  rewritten to the target so it can't redirect the scan to prod; a preflight
  refuses to record a false "clean" against a target that never came up. Ships
  with a deploy-then-scan recipe (`services:` / k8s ephemeral env / `_compliance_dast`).

### Fixed

- **osv-scanner: "No package sources found" is a clean pass (#142).** A blanket
  `_compliance_sca` over a polyglot fleet no longer fails on repos without a
  lockfile at the scanned path — it's treated as nothing-to-scan (clean) and
  emits an empty SARIF so the dashboard records a clean scan; real scan errors
  still fail loud. New `fail-on-no-sources` input for the strict case.
- **web: pipeline names no longer crushed/covered by badges at laptop width
  (#140).** The name+badges header now wraps the badge cluster to a second line
  and the name keeps a readable min width, instead of collapsing to `d…` at
  MacBook-class widths.

## v0.68.0 — 2026-06-30

### Added

- **Security dashboard v3 — org rollup + shift-left on PRs (#71, closes the
  epic).** Completes the security dashboard with visibility beyond a single
  project:
  - **Org/label rollup** on the Analytics page: open vulnerabilities across every
    project, grouped by a project label (team, tier, …), with per-severity counts,
    accepted shown separately, and a clear distinction between a scanned-clean
    group (`0 open`) and a never-scanned one. Counts are by finding **identity**,
    not raw SARIF occurrences.
  - **"New in this change" on PR runs**: the run's Security tab headlines findings
    introduced versus the **base branch** — diffed per scanner series against the
    base's latest reconciled scan. "No comparable base scan" is shown as distinct
    from "0 new", and a scanner the PR adds is reported as unbaselined rather than
    inflated into new. Dismissed/false-positive never count as new; accepted is
    separate.
  - **GitHub check-run summary**: the same posture as a one-line check summary
    (e.g. `Security — 2 critical, 5 high open · 1 accepted · 3 new vs base`). It
    **self-heals** — because SARIF is ingested asynchronously, if the scan lands
    after the check completed, gocdnext re-patches the check so GitHub converges.
  - Identity severity now uses **worst-severity-wins** within a scan, keeping the
    rollup, run view, and check summary coherent.

## v0.67.0 — 2026-06-30

### Added

- **Security dashboard v2 — cross-run dedup + finding triage state (#71).**
  The per-project Security tab now tracks findings *over time*, not just within a
  single scan:
  - **New / existing / fixed.** Each finding has a persistent identity
    (pipeline + scanner + matrix cell + tool + fingerprint). A finding first seen
    in a run is badged **New**; one gone from the scanner's latest scan shows
    under a collapsible **"✓ N fixed since last scan"** summary (rendered from a
    snapshot, since its occurrence is gone). Fixed is tracked per scanner — a job
    that drops a tool entirely correctly retires that tool's old findings.
  - **Triage state.** Mark a finding **dismissed**, **false positive**, or
    **accepted** (acknowledged risk) from a per-row menu. Open + accepted stay
    visible (accepted badged); dismissed + false-positive are hidden behind a
    **Show resolved** toggle. State **persists by identity across runs** — a
    dismissal sticks when the finding reappears — and re-ingestion never clobbers
    it. Severity counts cover open only; accepted is a separate count.
  - **RBAC + audit.** Changing state requires the maintainer role; every change
    is audited with actor, new state, and reason (the UI warns the reason is
    audit-visible). `PUT /api/v1/projects/{slug}/finding-states/{id}/state`,
    project-scoped.
  - New **Security dashboard** concept page in the docs.

## v0.66.0 — 2026-06-29

### Added

- **Security vulnerability dashboard (v1).** Scanner SARIF (semgrep / trivy /
  osv-scanner / gitleaks) is now ingested on job completion — parsed server-side
  from the uploaded artifact, normalized into a `security_findings` table — and
  surfaced in a per-project **Security tab**: severity-count header + filterable
  (severity / tool / rule), paginated list. Severity is resolved across the SARIF
  result and its rule descriptor (CVSS → level → rule defaults). Findings are
  tracked per (pipeline, scanner job, matrix cell) with a reconciliation marker,
  so a clean scan is distinct from "not scanned", a failed/in-flight scan never
  hides a prior run's known vulnerabilities, and a stale rerun can't clobber the
  current attempt. Ingest + list only; cross-run dedup + finding state are v2. (#71)

### Fixed

- **Project-card author avatar** uses the brand light-green tint
  (`bg-primary/15`), matching the sidebar avatar fallback. (#134)

## v0.65.0 — 2026-06-29

### Added

- **Analytics — compliance posture.** A new section on the Analytics page: per
  label-value group, framework adoption — how many of the group's projects are
  bound to each compliance framework, with a coverage % and a toned bar. Current
  state (no window/environment), low cardinality, so a live aggregation. (#107
  phase 4 / #132)

### Fixed

- **Project-card author avatar uses design-system tokens.** Replaced the raw
  amber gradient with `bg-muted` / `text-muted-foreground` — matching the
  project-row author chip and the sidebar avatar fallback, consistent across
  card and list views. (#133)

## v0.64.0 — 2026-06-29

### Added

- **Analytics — throughput & reliability.** A new section on the Analytics page,
  run-based (vs the deploy-based DORA rollup): **throughput by group** (run
  volume, runs/day, success rate, queue-wait & duration p50) and **reliability
  hotspots** (the pipelines that fail most among labelled projects, worst-first,
  with a ≥5-run floor). No environment filter — runs aren't environment-scoped.
  (#107 phase 3 / #127)

### Changed

- **Analytics — materialized daily rollups.** Run and deploy outcomes are now
  rolled up into daily per-pipeline / per-environment tables (`analytics_run_daily`,
  `analytics_deploy_daily`), refreshed incrementally with a periodic full rebuild
  under a shared advisory lock. The dashboard's count metrics (throughput,
  success rate, deploy frequency, change-failure rate, the daily series) read the
  rollup — additive, O(days) — instead of scanning run/deploy history on every
  load; lead time + MTTR stay live (percentiles can't be summed across buckets).
  All windows share one calendar-day definition so counts and percentiles always
  cover the same days. (#128 phases 1 & 1b / #129, #131)

## v0.63.0 — 2026-06-28

### Added

- **Analytics — lead-time bottleneck card.** A "Where lead time is lost" card
  decomposes commit→production into four stages (Coding, Review, Release wait,
  Deploy) as a stacked bar + legend, flags the biggest stage as the top lever,
  and footnotes the sample (PR-correlated deploys, excluded count, Review
  sample). Completes the DORA dashboard's handoff. Requires the GitHub PR
  lifecycle webhooks (Pull requests + Pull request reviews) for correlation;
  rollbacks and uncorrelated deploys are kept out of the medians. (#112)

- **VCS pull-request lifecycle tracking (GitHub).** gocdnext now persists the
  first-commit / opened / first-approved / merged timestamps (+ merge commit
  SHA) of GitHub pull requests from `pull_request` and `pull_request_review`
  webhooks, into a new `vcs_pull_requests` table (idempotent upserts keyed by
  the authenticated repo identity; events may arrive in any order, earliest
  timestamp wins). The first-commit time (Coding-stage start) is fetched from
  the GitHub commits API when a PR opens, best-effort. This is the data
  foundation for decomposing DORA lead time into Coding / Review stages (the
  Analytics "where lead time is lost" card, #112) — no user-facing change yet.
  Enable the **Pull request reviews** event on your GitHub webhook to capture
  approvals.

- **Analytics — highlights / movers (phase 3).** A "Highlights" section surfaces
  the window's biggest improvement, biggest regression, and a watch item
  (stalled cadence), derived per-group from the current vs. the prior window —
  e.g. "payments improved from Medium to High", "card change failure rose to
  67%", "growth only shipped 1 deploy". Captions are data-derived (tier moves,
  lead-time/CFR deltas), not editorial. Backed by a new `teams_prior` per-group
  prior-window rollup on the overview endpoint. (#111)

- **Analytics — environment filter.** The Analytics toolbar gains an
  **Environment** selector (All / per environment); the whole dashboard (org
  rollup, deltas, daily series, leaderboard) recomputes for the chosen deploy
  environment. Backed by an `environment` query param threaded through every
  DORA aggregation query (empty = all) and a new
  `GET /api/v1/analytics/environments` listing the available environments for
  the active group-by key. (#111)

- **Analytics — deploy-frequency chart (phase 2).** The Analytics page gains a
  "Trend" section: deploys per day over the window as stacked bars (successful
  teal, change failures — `status='failed'` or rollback, matching CFR — red on
  top), with the window average and a "N change failures in M deploys" summary.
  Reads the daily series already returned by the overview endpoint. (#111)

### Changed

- **Canonical color system.** `web/app/globals.css` now follows the design
  handoff's single source of truth: a blue-tinted dark-first theme (replacing
  the neutral-gray dark) with the exact teal brand accent (`#45c8d4`), three
  status colors, and a cool-paper light theme. Canonical anchors carry the
  literal handoff hex; the brand scale, **DORA tier aliases** (`--tier-*`,
  exposed as `text-tier-elite` / `bg-tier-low-bg` utilities), shadcn tokens and
  status tokens all reference those anchors via `var()` so a recolor is one
  edit and the theme flips automatically. The analytics dashboard's tier colors
  now reference the tokens instead of hard-coded hex. (Fonts and the remaining
  raw-hex sweep in older components are follow-ups.)

- **Analytics DORA dashboard — manager-grade redesign (phase 1).** The org
  Analytics page is rebuilt into a hierarchy: an **org rollup** (the four DORA
  metrics with performance tier, a delta vs. the prior window, a sparkline, and
  the Elite benchmark), a **sortable team leaderboard** ranked across all four
  metrics, and a **DORA benchmark reference** table. Tiers follow the standard
  thresholds (Elite/High/Medium/Low) and a group is graded by its weakest
  metric; metrics without a sample read "sem dados" rather than a misleading
  Elite. Grouping works by any project-label key (team, tier, domain). Backed by
  a single `/api/v1/analytics/dora/overview` read. Deploy-frequency chart,
  lead-time bottleneck and highlights land in later phases. (#113)

## v0.62.0 — 2026-06-28

### Added

- **Project labels** (#106) — free-form `key:value` grouping tags on projects
  (`team:payments`, `tier:critical`). Manage them in *Project → Settings*; filter
  the projects list by a label chip. The grouping primitive the analytics epic
  builds on.

- **Cross-project analytics — DORA** (#107). A new *Analytics* view rolls up the
  four DORA metrics — deployment frequency, lead time for changes, change-failure
  rate, and time-to-restore (MTTR) — **grouped by a project label** (team, tier,
  domain) over a 7/30/90-day window. Server-side aggregation over deploy markers
  + run history (`/api/v1/analytics/dora`), so the dashboard is a cheap read.
  Metric semantics: lead time = `deploy.finished_at − run.started_at` (excludes
  queue wait); change-failure rate counts failed **or** rolled-back deploys;
  MTTR = a failed deploy to the next success in the same environment. The new
  endpoints and the `labels` field are documented in the OpenAPI spec. (#110)

## v0.61.0 — 2026-06-27

### Added

- **Duration trend as a toolbar sparkline pill.** The pipelines toolbar carries
  a compact `DURATION` pill — sparkline + median + a window-over-window delta
  badge (↑ red slower / ↓ green faster) — that expands a per-run histogram
  popover on click (zero vertical footprint until opened; closes on Escape /
  outside click). The per-pipeline overview sheet swaps its bar chart for the
  same sparkline + fastest/median/slowest stats. The sparkline runs teal →
  amber → red from the point a series regresses past median × 1.15. (#109)

## v0.60.1 — 2026-06-27

### Fixed

- **Compliance policy sheet crashed on "Start from template".** The template
  picker was a dropdown menu opened nested inside the sheet's dialog, which
  threw at runtime — the whole compliance page rendered "This page couldn't
  load". Replaced with inline template chips in the Definition section (no
  portal/menu inside the dialog); template behaviour is unchanged. (#108)

### Changed

- **Removed the full-width project-wide run-duration card** from the pipelines
  page — it spent too much vertical space for one number. The per-pipeline
  trend in the overview sheet stays; a compact toolbar sparkline replaces the
  project-wide view in a follow-up. (#108)

## v0.60.0 — 2026-06-27

### Added

- **Run-duration trend charts.** A duration trend (bars + median line, latest
  run accented) so a slowdown reads at a glance — per pipeline in the overview
  sheet, and project-wide above the pipeline list (every pipeline's runs
  together, ordered by finish time). Client-side from data already loaded. (#102)
- **"Start from template" for compliance policies.** A library of ready-to-tweak
  templates (SAST/semgrep, dependency scan/osv-scanner, secrets/gitleaks,
  signing/cosign, sign-off/approval) pre-fills the schema-aware editor; templates
  always start as `inject`, never inheriting a toggled override. (#72)

### Changed

- **Cause-aware trigger badge on pipeline rows + overview sheet.** The PR / tag /
  manual / schedule / upstream icon now shows on the pipelines list and the
  overview sheet (driven by `run.cause`, so manual/no-git runs show it too), not
  just the branch. (#49)

## v0.59.0 — 2026-06-26

### Added

- **Pipeline spec JSON Schema + editor IntelliSense.** A JSON Schema generated
  from the parser structs (`make schema`, drift-guarded in CI) powers
  autocomplete, hover docs (from the spec's own comments), and inline validation
  for `.gocdnext/*.yaml` in any editor with a YAML Language Server — see the
  "Editor IntelliSense" section of the YAML reference. (#98, #99)
- **Schema-aware compliance policy editor.** The policy `config_yaml` field is a
  CodeMirror 6 editor fed the generated policy-fragment schema (autocomplete,
  hover docs, inline validation including the `_compliance_` prefix rule),
  replacing the plain textarea. (#72, #99)
- **Two-pane New Policy sheet with live merge preview.** The compliance policy
  sheet is redesigned into a 5-section form (Identity / Behavior / Scope /
  Placement / Definition) beside a live preview that shows where the policy's
  stage lands in a **real** project's pipeline — computed server-side by the
  actual merge engine (`ApplyPolicies`), never a JS reimplementation. Adds a
  segmented mode control, priority stepper, framework chips, and a placement
  rail. (#100)

### Changed

- **Consistent tab styling across the app.** Compliance, run detail, project
  nav, settings nav, and the storage backend selector now share one tab
  language — a teal-tinted active pill with section icons.

## v0.58.2 — 2026-06-26

### Fixed

- **Services connector edge aligned with the stage track.** The cluster's
  dashed connector used a different geometry from the stage-to-stage
  connectors, so it sat a few px high and thinner; it now matches them and
  the cluster column lines its bracket up with the job circles. (#96)

## v0.58.1 — 2026-06-26

### Fixed

- **Services cluster inline; running animation + status border restored.** The
  services cluster moved out of its fixed-width lane to sit inline before the
  jobs, so rows without services no longer carry an empty gap. Also restored
  two redesign regressions: running jobs animate again (spinner + a pulsing
  box) and every pipeline row gets a status-colored left edge
  (emerald/sky/red/amber; none when idle), not just failures. (#95)

## v0.58.0 — 2026-06-26

### Added

- **Services shown across the list and run detail.** A pipeline that declares
  a `services:` block now surfaces its environment containers (DB/cache/broker)
  as a violet cluster of per-tech tiles (postgres/redis/mongo/kafka + a generic
  fallback, brand-tinted) with a readiness dot in the Pipelines list, and as
  the run's Services band — per-tech tinted cards with image:tag, a live
  readiness badge (ready/booting/failed) and the pod. Services read as
  environment containers distinct from the teal jobs/stages; the list stays
  fetch-free (tech from the service name, readiness approximated from the run),
  the detail reuses the `/services` query. (#94)

## v0.57.1 — 2026-06-25

### Fixed

- **Services indicator visible again in the pipelines list.** v0.57.0 moved it
  into the identity badge row, where a narrow column plus the name/compliance/
  branch/bottleneck badges could push it off-screen. It now sits in a
  fixed-width lane at the start of the stage track — visible and naming the
  declared services — while the job circles stay aligned across rows. (#93)

## v0.57.0 — 2026-06-25

### Added

- **Service names in the pipelines list.** Runs now snapshot the names of the
  services they declared (`runs.service_names`, the name-granular companion to
  `has_services`), stamped at run-create from the same pipeline definition. The
  row's services badge names them — one service shows its name, several show
  "N services" with the full list on hover — without the per-card services
  fetch. (#92)

### Changed

- **Job nodes are circles and stage tracks line up.** The per-job status boxes
  in the Pipelines flow view are now circles (matching the rail + VSM nodes),
  and the stage track starts at the same x in every row (the metric/action
  columns are fixed-width, so the flexible columns resolve consistently). The
  services indicator moved from the stage track into the identity badges, so it
  no longer pushes a row's circles out of alignment. (#90)
- **gravitee plugin defaults to the klinux gio fork.** Upstream
  `graviteeio-cli` 0.4's schema rejects a Resource `configuration` object (the
  form real Gravitee definitions use). The plugin now defaults to the
  klinux-maintained fork (Apache-2.0, schema/pathlib/SSL fixes); override via
  `GRAVITEE_CLI_SPEC`. (#91)

### Fixed

- **Vault secret backend: empty mount = full-path mode.** An empty KV mount no
  longer defaults to `secret` (which double-prefixed a complete path and
  403'd); it now uses the secret's path verbatim as the full Vault logical
  path, detecting KV v1/v2 from the response. Set the mount for the relative
  `<mount>/data/<path>` behaviour. (#89)
- **Rotate pre-fills a secret's source/path/key.** Rotating a Vault-backed
  secret opened in "Stored value" with empty fields (and could silently
  repoint it to a db value); it now seeds the current source + path + key. (#89)

## v0.56.0 — 2026-06-25

### Added

- **gravitee plugin: `config_secrets` for credential substitution.** A
  Gravitee config can carry a credential placeholder — e.g. an
  OAuth2/Keycloak resource's client secret. `envsubst_vars` deliberately
  refuses credential-looking names, so `config_secrets` is the explicit
  opt-in: `NAME=value` pairs whose value is a `${{ secret }}` the agent
  masks. The value rides env scoped to the envsubst call only (never
  exported, never on argv); reserved names (`PATH`/`HOME`/`PLUGIN_*`/`GIO_*`/
  TLS/CA vars) are rejected; and the same placeholder maps to a
  per-environment secret across pipelines (stage vs prod). (#87)

## v0.55.0 — 2026-06-25

### Changed

- **Pipelines list + VSM reworked around the dependency graph.** The
  Pipelines tab groups pipelines into dependency **flows** (connected chains,
  topologically ordered) with a rail + per-edge artifact handoff; unconnected
  pipelines sit in an "Independent" section. Cards become dense rows (identity
  + PR/branch/C·A/compliance badges + bottleneck pill, a per-job stage track
  with the full job-action dropdown, metrics, services indicator), with a Flow
  ⇄ List toggle. The VSM tab replaces the 2D DAG with a **vertical value
  stream** per chain: lead-time spine, process cards (PT/throughput/C·A),
  handoff waits, bottleneck, per-stream summary (lead total · Σ process · flow
  efficiency · rolled %C·A), off-path pipelines, and a project-wide DORA
  rollup — all derived client-side from the existing data. Project/settings
  nav and content tabs share one segmented, filled-active style. (#85)

### Fixed

- **Secret backends: clearing an override resyncs the form.** Delete returned
  204, leaving the deleted override's values (incl. a stale
  `insecure_skip_verify` toggle) on screen to be re-saved by accident — it now
  returns the env-fallback DTO and the form resets to it. Long probe messages
  (TLS/x509/PEM) no longer overflow on narrow screens. (#86)

## v0.54.1 — 2026-06-25

### Fixed

- **Vault credentials are trimmed before use.** A `secret_id` / `token` /
  `role_id` pasted from a terminal or mounted from a k8s Secret often carries a
  trailing newline, which Vault rejected as `invalid secret id` (or `invalid
  token`) even though the value looked right. Credentials are now trimmed at the
  point of use in `authenticate()` (covering UI, env, and DB config) and on save
  in the secret-backend UI — every other Vault field was already trimmed. (#84)

## v0.54.0 — 2026-06-25

### Added

- **Vault secret backend: TLS for private/internal CAs.** The Vault external
  secret backend dialed with the SDK default TLS config, so a Vault behind an
  internal CA failed at login with `x509: certificate signed by unknown
  authority`. Two new knobs (Settings → Secret backends, hot-reloaded; also
  `GOCDNEXT_SECRET_VAULT_CACERT` / `GOCDNEXT_SECRET_VAULT_SKIP_VERIFY`):
  - **CA certificate (PEM)** — verify the server cert against an internal CA
    bundle; verification stays **on**. An unparseable PEM fails loud at client
    build. This is the recommended fix.
  - **Skip TLS verification** — explicit opt-in that disables verification for
    an internal Vault you control. Logged loudly (the `addr`, never a
    credential) and recorded in the audit trail as booleans (the PEM is never
    audited). Defaults stay secure: neither set → verification on. (#83)

## v0.53.1 — 2026-06-24

### Fixed

- **Gradle logs no longer leak terminal escapes.** The `gradle` plugin
  defaulted to `console: rich`, whose live progress area emits
  cursor/erase/redraw escapes (`[5A`, `[0K`, `│███│ EXECUTING`) that can't
  render in the append-only run log — they showed up as garbage. The default
  is now `console: plain` (rich/verbose stay opt-in for interactive
  terminals), and the log viewer colourises Gradle output by content instead:
  `BUILD SUCCESSFUL` green; `BUILD FAILED` / `FAILURE: Build failed…` /
  `> Task … FAILED` red; `Deprecated Gradle features…` amber — anchored so
  ordinary prose and passing task lines stay neutral. Maven is unaffected (it
  emits plain SGR, no cursor escapes). (#82)

## v0.53.0 — 2026-06-23

### Added

- **`CI_UPSTREAM_*` env vars on upstream-triggered runs.** A run created by an
  `upstream` material's fanout now gets `CI_UPSTREAM_PIPELINE`,
  `CI_UPSTREAM_RUN_COUNTER`, and `CI_UPSTREAM_STAGE` from the trigger metadata.
  Lets a downstream rebuild the exact version the upstream produced — e.g. a
  deploy uses `1.${CI_UPSTREAM_RUN_COUNTER}.${CI_COMMIT_SHORT_SHA}` to match
  the build's `1.${CI_RUN_COUNTER}.${CI_COMMIT_SHORT_SHA}` (run counters are
  per-pipeline, so the deploy's own counter wouldn't line up). (#81)

### Fixed

- **Wrong `CI_COMMIT_SHA` on upstream-triggered runs.** Such a run carries the
  git checkout *and* the upstream material, whose "revision" is the upstream
  run's UUID with an empty branch. The CI-var builder could pick that UUID, so
  `CI_COMMIT_SHA`/`CI_COMMIT_SHORT_SHA` became the first bytes of a UUID — a
  deploy then templated an image tag that was never built (ImagePullBackOff).
  It now prefers the material that carries a branch (the git checkout). (#81)

## v0.52.0 — 2026-06-23

### Added

- **JaCoCo coverage reports.** `coverage_report.format` now accepts `jacoco`
  alongside `go-cover`, `lcov`, and `cobertura` — so JVM/Kotlin builds
  (Gradle/Maven) get a parsed coverage summary (per-package breakdown,
  delta-vs-main, `fail_under` gate, check-run line), not just a raw artifact.
  Counts come from each `<package>`'s aggregate `<counter type="LINE">`
  (JaCoCo's own "Lines" metric); nested class/sourcefile counters are not
  double-counted, the root must be `<report>`, and the DOCTYPE is parsed
  without fetching the external DTD (no XXE). With this, the four major
  ecosystems are covered: Go (`go-cover`), JS/TS (`lcov`), Python/.NET
  (`cobertura`), JVM (`jacoco`). (#80)

## v0.51.1 — 2026-06-23

### Fixed

- **Rerun re-reports the GitHub check as running.** Re-running a run (or a
  single job) left the PR check stuck on its prior result until the rerun
  finished — GitHub treats a check run's `completed_at` as set-once, so
  reopening a completed check to `in_progress` doesn't take. A rerun of a
  completed check now creates a fresh check run (clean `in_progress`) and
  re-points the run→check link; the per-run lock serialises concurrent
  job-reruns so none is orphaned. A migration backfills the new
  `completed` flag for already-terminal runs. (#78)
- **Pipeline cards keep a consistent footer height.** Cards whose footer
  carried a relationship pill (`deploy →`) rendered taller than metrics-only
  cards, leaving rows ragged. The footer now reserves a fixed height on every
  card (chrome only drawn when there's content) and is locked to a single
  line, so cards in a row line up. (#79)

## v0.51.0 — 2026-06-23

### Added

- **Coloured Java build logs.** The `gradle` and `maven` plugins now force
  ANSI colour by default so `BUILD SUCCESSFUL`/`FAILED` and stack traces are
  no longer flat white in CI (which has no TTY). Gradle gains a `console`
  input (`rich` default; `auto`/`plain`/`verbose`); Maven a `color` input
  (`true` default; `false`/`auto`). `-Dstyle.color=always` overrides
  `--batch-mode`'s implicit off. (#75)
- **PR reference on cards.** A `pull_request`-triggered run now shows a PR
  badge ("PR #N" + a pull-request icon) instead of a branch chip on the
  pipeline and project cards, so a PR run reads differently from a push at a
  glance — the branch moves to the tooltip. The JSON→int cast for the PR
  number is guarded (regex + `CASE`) so a malformed value can't error the
  cards. (#77)

### Fixed

- **Rerun re-opens the GitHub check.** Re-running a run (or a single job)
  left the GitHub check stuck red while the rerun executed. It now reports
  the check back to `in_progress` on rerun and completes it with the final
  status, serialised per run so a concurrent completion can't leave it hung.
  (#74)
- **Pod eviction/preemption reported clearly.** When a job pod is evicted,
  preempted, or its node shuts down, the agent surfaced a cryptic "container
  not found" with exit 143. It now detects the disruption (pod gone,
  `Evicted`/`NodeShutdown`/…, or `ContainerStatusUnknown`) and reports
  "job pod terminated externally … likely node preemption/eviction or
  cancellation; rerun to retry", dropping the misleading scan noise. A
  healthy exit 143 (real cancellation) still runs the normal scans. (#76)

## v0.50.0 — 2026-06-22

### Added

- **`kustomize` plugin — structured deploy.** Grows the plugin from
  render+apply into a complete deploy step (backward-compatible — every new
  input is optional):
  - **`images`** pins one or more image tags/digests (`kustomize edit set
    image`) before render, so a job deploys the image it just built without
    committing the tag.
  - **`envsubst`** substitutes `${VAR}` placeholders from the (masked) job
    env in place, *before* build — the recommended way to inject a project
    secret into a manifest without committing it. Only set variables are
    substituted (an unset `${...}` survives); a listed-but-unset var fails
    loud. With `action=apply` the rendered manifest is **not** echoed to the
    log while envsubst is on, so a resolved secret can't leak there.
  - **`wait` / `wait_timeout`** run `kubectl rollout status` on each
    Deployment/StatefulSet/DaemonSet (parsed offline from the rendered
    manifests, each in the namespace it was applied to) so deploy-success
    means *rolled out*, not *submitted*.
  - **`action: validate`** (server dry-run), **`ensure_namespace`**,
    **`server_side`**, and **`enable_helm`**.

### Fixed

- **Plugin CI:** the `changed` job that picks which plugins to rebuild died
  with `bad object` when a PR branch was force-pushed (amend/rebase) — the
  recorded base SHA became unreachable. It now falls back to the merge-base
  with `main` when the base is missing.

## v0.49.0 — 2026-06-22

### Added

- **Compliance pipelines — visibility (Phase 3).** See what enforced compliance
  actually adds to a project, without running anything (builds on the Phase 1/2
  enforcement shipped in v0.48.0):
  - **Effective-pipeline preview (API + UI).** A read-only admin endpoint,
    `GET /api/v1/admin/projects/{slug}/effective-pipeline`, returns each
    pipeline's pre-policy (`raw`) and post-merge (`effective`) definition.
    `?frameworks=a,b` previews a hypothetical framework set ("what-if") without
    persisting anything (refused when that governance couldn't be enforced, e.g.
    no SCM source). Surfaced as an *Effective pipeline preview* card on a
    project's Settings page with a what-if toggle.
  - **Enforced / synthetic badges.** Policy-injected jobs are badged *enforced*
    in the run view (job card + pipeline canvas), and the server-managed
    synthetic `_compliance` pipeline is badged in the pipeline list — so
    developers can tell mandatory steps apart from their own.
  - **Docs.** New *Compliance pipelines* concept page (frameworks, policies,
    inject/override, enforcement guarantees, authoring) with a worked how-to,
    and the compliance admin REST API documented in the OpenAPI spec.
  - **CLI.** Read-only `gocdnext compliance frameworks list`,
    `gocdnext compliance policies list`, and
    `gocdnext compliance effective-pipeline <slug> [--frameworks …]`.

### Fixed

- **Secret backends UI:** a backend saved with no credential (e.g. GCP with a
  project but no service-account JSON) returned `credential_keys` as JSON `null`,
  crashing the *Settings → Secret backends* panel. The panel now treats a null
  credential list as "none".
- **Artifact storage UI:** the same null `credential_keys` crash on the
  *Settings → Storage* panel for a DB override saved without a credential.

## v0.48.0 — 2026-06-21

### Added

- **Compliance pipelines — admin UI** (*Admin → Compliance*). Manage compliance
  **frameworks** and **policies** from the web: a policies tab (YAML editor, mode
  inject/override, priority, applies-to-all, framework targeting, stage
  positioning, enable/disable) and a frameworks tab (with a delete guard that
  surfaces "in use" conflicts). Per-project framework assignment lives on the
  project **Settings** page (admin-only). Built on shadcn/Base UI (adds a `Switch`
  component). Phase 2 of the compliance feature.

- **Compliance pipelines (backend + enforcement)** — GitLab-style, framework-scoped
  mandatory pipeline policies. Admins define **compliance frameworks** (labels) and
  assign them to projects, plus **compliance policies** (authored in the normal
  pipeline YAML schema) that target frameworks. The server **merges** a policy's
  stages/jobs/approval-gates into a project's *effective* pipeline definition at
  apply time, so mandatory steps run on every targeted project and **repo authors
  cannot remove or bypass them**. Modes: `inject` (append) and `override` (replace);
  injected stages can be positioned `before`/`after` an existing stage (default:
  prepend). Enforced via a reserved `_compliance_` namespace the repo YAML may not
  use, with the merge done server-side after parsing the repo. Admin-only
  (separation of duties) and fully audited. New REST endpoints under
  `/api/v1/admin/compliance/*` and `/api/v1/admin/projects/{slug}/frameworks`.
  Zero per-run overhead (the effective definition is materialised in the DB and read
  fresh by every replica). UI lands in a follow-up.

  Enforcement hardening (closes bypasses found in review):
  - **Always runs** — a governed project that ships no pipeline of its own gets a
    server-owned synthetic `_compliance` pipeline (policy jobs as its definition),
    created/torn-down as governance changes on both the apply and admin paths, so
    policies run even with no repo CI. A governed project with neither a pipeline
    nor a repo binding is refused rather than left toothless.
  - **Non-suppressible trigger** — every governed pipeline gets a compliance-owned
    default-branch push material; the override is MERGED onto any existing repo
    material so credentials (`secret_ref`), poll interval and extra events (`tag`,
    `pull_request`) survive while path/branch narrowing of the compliance push is
    dropped. A repo's `when.event/branch/paths` can't stop enforcement from
    firing; `[skip ci]` is likewise ignored on a governed project (fail-closed if
    governance can't be determined). Governance requires a registered SCM source —
    a governed project without one is refused rather than left unenforceable.
  - **No shadowing** — the reserved `_compliance_` namespace is sanitised on every
    merge path (apply *and* recompute, covering legacy backfilled rows); the
    `_compliance` pipeline name is reserved from repo configs; policy-vs-policy
    name collisions are rejected at create/update.
  - **Isolation** — compliance jobs run without the repo's pipeline variables or
    services.
  - **Consistency** — a global compliance **advisory lock** (shared on apply /
    exclusive on policy & framework mutations) closes the apply-vs-mutation race
    that could persist a stale effective definition.

  Known follow-up: batched/generation-based recompute for very large
  `applies_to_all` fleets (today the recompute is synchronous under the lock).

## v0.47.0 — 2026-06-20

### Changed

- **All dropdowns now use the shadcn Select component.** Every screen that
  had a native `<select>` (secrets source, secret-backend auth method,
  toleration operator/effect, user role + role filter, new-user role, group
  add-member, notification trigger, project SCM provider, auth-provider kind,
  cluster auth type — 13 in total) was migrated to the shadcn `Select` built
  on `@base-ui/react`. This makes them theme-aware (no more white-on-white in
  dark mode), keyboard-accessible, and visually consistent with the rest of
  the UI. The standalone dark-mode fix from v0.46.1 is now covered by the
  shared component.

### Added

- **`components/ui/select.tsx`** — the shadcn Select primitive, plus a shared
  test helper (`test/select.ts`) that drives it via `@testing-library/user-event`.

### Fixed

- **Select popup alignment.** The base-ui overlay (selected item lands on top
  of the trigger) is aligned by matching the item and trigger horizontal
  padding, so the popup no longer opens offset from the field.

## v0.46.1 — 2026-06-20

### Fixed

- **Secret backends form: dark-mode select.** The Vault "Auth method"
  dropdown used a transparent background, which a native `<select>` renders
  default-white in dark mode (text invisible). Now uses the theme token
  (`bg-background`), matching the cluster/secret-dialog selects.

### Changed

- **In-app `/docs` now serves the maintained docs site content.** The
  in-product docs page previously rendered a separate, stale set of top-level
  `docs/*.md` design notes (last meaningfully updated months ago, missing most
  shipped features). It now reads the same Markdown as the public docs site
  (`docs/src/content/docs/**`) — a single source of truth that can't drift —
  grouped by section, with frontmatter/asides/internal-links normalised for the
  in-app renderer. The seven orphaned legacy design notes were removed (their
  public-facing content is covered, more completely, by the docs site; the
  internal design/roadmap notes remain in git history).

### Added

- **Manage external secret backends from the UI** (*Settings → Secret
  backends*) — Vault, GCP Secret Manager, and AWS Secrets Manager can now be
  enabled/configured in the admin UI instead of only via environment
  variables. Config is stored encrypted in the database (Vault `secret_id`/
  `token` sealed with the server cipher, never returned on read) and **takes
  effect immediately, no restart** — including rotating a Vault AppRole
  `secret_id`. Each backend has a **Test connection** button, and the
  per-secret source selector lights up the moment a backend is enabled. This
  removes the need to wire the backend env vars into the Helm chart.
  - **Hot-reload**: a `SecretBackendRegistry` holds the live config (env
    baseline overlaid by the database), caches each backend client by a
    config **fingerprint** (rotating a credential rebuilds the client and
    releases the old one), and converges across replicas via Postgres
    `LISTEN/NOTIFY` (a short TTL is the backstop). The fingerprint is folded
    into the resolver's value-cache key, so a config change can't serve a
    value cached from the old backend.
  - **Test connection** validates reachability + credentials: Vault
    `auth/token/lookup-self`, AWS STS `GetCallerIdentity` (needs no Secrets
    Manager permission, so a least-privilege policy doesn't false-negative),
    GCP secret list. The credential never appears in the result.
  - **Env stays the baseline**: env-configured backends still work (and still
    fail-fast at boot); a UI entry overlays env per backend, and deleting it
    falls back to env. Saving a database override requires (re-)entering the
    credential — an env credential can't be copied into the database — and the
    persisted credential is validated against the selected auth method
    (switching Vault auth without supplying the matching credential is
    rejected; switching to `kubernetes` clears the now-unused credential).

## v0.45.0 — 2026-06-19

### Added

- **External secret backends: HashiCorp Vault, GCP Secret Manager, AWS
  Secrets Manager** (#54) — a project (or global) secret can now be a
  **reference** to an external secret manager instead of a value stored
  in gocdnext. A secret gains a `source` (`db` | `vault` | `gcp` | `aws`);
  `db` keeps the encrypted value (unchanged), an external source stores
  only a `{path, key}` pointer and **no value** — the value lives in the
  backend and is fetched at dispatch by a composite resolver. Pipelines
  are unchanged: `secrets: [NAME]` resolves the same way regardless of
  source, and a resolved external value is masked in logs exactly like a
  db-stored one. db-stored and externally-referenced secrets coexist in
  the same project; a project secret still shadows a global of the same
  name.
  - **Vault** — AppRole (primary), kubernetes (pod ServiceAccount, keyless),
    or token auth; KV v1/v2 auto-detected; re-auth + retry once on 403.
  - **GCP Secret Manager** — Application Default Credentials / workload
    identity; `path` is a bare secret id or a full resource name, with
    `_PROJECT` enforced as a tenancy boundary (a cross-project reference
    is rejected).
  - **AWS Secrets Manager** — default credential chain / IRSA; whole-secret
    or JSON-field extraction; region required at boot; a binary secret is
    a loud error, not a silent miss.
  - **Security/availability**: fail-closed (an unconfigured-backend
    reference, a db row without a cipher, or any decrypt/fetch error fails
    loud citing the secret **name**, never a value); a genuinely-absent
    secret is treated as "not set" (the existing missing-secret diff).
    Lookups are cached briefly (`GOCDNEXT_SECRET_CACHE_TTL`, default 60s,
    `0` disables), concurrent cold-cache misses are collapsed via
    singleflight, and each lookup is bounded by a per-fetch timeout
    (`GOCDNEXT_SECRET_FETCH_TIMEOUT`, default 10s) so a hung backend can't
    stall dispatch. Invalid duration env vars fail fast at boot.
- **Pagination on the secrets pages** — *Settings → Secrets* and a project's
  *Secrets* tab now paginate (`?limit&offset`, default 50, cap 200), the
  audit/webhooks convention. The inherited-globals panel filters against
  **all** of a project's local names, not just the current page.

### Changed

- The secrets API list responses now report `configured_sources` — the
  sources a write may pick on this deployment (db only when a cipher is
  configured, plus each enabled external backend) — and the UI source
  selector is gated to exactly that set.

## v0.44.0 — 2026-06-18

### Added

- **Cluster registry: "Test connection"** (#52) — an on-demand button in
  *Settings → Clusters* probes a registered deploy target from the
  control plane (`GET <api_server>/version` with the stored credential)
  and reports ok / unauthorized / unreachable / skipped, so an operator
  can validate a cluster's reachability + credential **before** a deploy
  runs. The credential is resolved inside the store and never crosses the
  API boundary or appears in the result. Hardening: the probe never
  follows a redirect (a 3xx is an error — no replaying a bearer/client
  cert to another host); the server URL must be `https://` with a host
  and no userinfo (re-checked at probe time, defence in depth for legacy
  rows); a kubeconfig is parsed strictly (current-context must resolve;
  exec auth, file-path certs/CA/token, and credential-less configs are
  rejected with a clear message rather than a misleading result); and
  `in_cluster` is reported as skipped (the agent pod's ServiceAccount
  isn't reachable from the control plane). The button is a credential/CA
  check, not an end-to-end network proof — a deploy runs from the agent,
  whose network path may differ.

### Added

- **Gravitee plugin: open-method / missing-auth gates** (#53) — two
  opt-in security checks on the rendered path-based definition, run
  before anything is written to the Management API. Under the keyless
  default plan a method that matches no rule falls through to the backend
  unauthenticated, so: `method_policy` (off|warn|block, default **warn**)
  flags an enabled path rule with no explicit `methods` (applies to all
  by default), a path with no enabled rules, an empty rule list, or a
  non-list value; `auth_policy` (off|warn|block, default **off** —
  heuristic, intentionally-public paths may flag) flags a method served
  with no auth policy (`auth_policies`, default `oauth2,jwt,api-key`),
  treating `mock` rules as terminating/safe. Disabled rules
  (`enabled: false`) are ignored by both checks. `block` fails the run;
  `warn` logs and proceeds. Implemented as a stdlib-only Python validator
  (the rendered YAML is converted via `yq -o=json`).

### Added

- **Gravitee API gateway plugin** (#53) — `uses: ghcr.io/klinux/gocdnext-plugin-gravitee@v1`
  configures a Gravitee.io API definition through the graviteeio-cli
  (`gio`): merges a base values file with the per-API values, renders the
  Jinja template, lints, then create-or-updates the API on the Management
  API (idempotent by name) and optionally deploys it — replacing the
  hand-rolled GoCD Makefile (`yq` merge + `envsubst` + `gio`) with one
  step. `defaults`/`template` are path-or-URL (pin a tag + `config_token`
  for a private base-config repo); `mode` is `merge`/`overwrite`.
  Security posture: the bearer token rides `GIO_APIM_TOKEN` in the env,
  never argv or the echoed command; env substitution is ALLOWLIST-only
  (`envsubst_vars`, default just `${API_NAME}`) so a job secret can't leak
  into the payload, and credential-looking var names are refused; `url`
  and any fetch URL must be `https://` with a host and no userinfo;
  `config_token` rides a `0600` `curl --config` file (never argv, no
  redirect-follow); a duplicate API name is refused rather than updating
  the wrong one; and `manage_plans_on_update` defaults **false** so an
  update never reconciles plans (which could break active subscriptions)
  — enabling it warns loudly. The image pins gio + a checksum-verified
  yq; a fork can be supplied at build time via `--build-arg
  GRAVITEE_CLI_SPEC` without leaking its URL into the public manifest.

## v0.41.0 — 2026-06-18

### Added

- **Cluster registry — register a Kubernetes deploy target once, reference
  it by name** (#52) — an admin registers a deploy-target cluster (name,
  auth, governance) in *Settings → Clusters*; a job names it with
  `cluster: prod-gke` and the scheduler injects that cluster's kubeconfig
  as `PLUGIN_KUBECONFIG` at dispatch (masked in logs), so kubectl / helm /
  kustomize jobs authenticate with no pasted kubeconfig and no
  per-pipeline `*_KUBECONFIG_B64` secret — retiring the GoCD
  kubeconfig-in-the-step antipattern. Three auth types: `kubeconfig` (full
  kubeconfig, injected verbatim), `token` (bearer token + `api_server` +
  `ca_cert`, from which a kubeconfig is synthesised), and `in_cluster` (no
  stored credential — the job pod's mounted agent-namespace ServiceAccount
  is used; Kubernetes isolated runtime only). Governance: admin-only to
  register/rotate/delete (every mutation audited), plus a per-cluster
  `allowed_projects` allow-list of project IDs (empty = any project).
  Existence is validated at apply (fail-loud, naming the cluster);
  authorization (`allowed_projects`) is enforced at dispatch.

  Security posture (hardened in review):
  - **Credentials are write-only**; the CA cert (a public certificate) is
    echoed back so the editor prefills it on edit. The resolved kubeconfig
    is masked the moment it's injected, and — because the agent redacts
    logs line-by-line — the mask set also carries every **sensitive scalar
    extracted recursively** from the kubeconfig (bearer token,
    `client-key-data`, `password`, `client-secret`,
    `auth-provider.config.{access,refresh,id}-token`, at any depth) plus
    the raw `token`-auth bearer token, deduplicated.
  - **`token` auth requires a `ca_cert`** — never an
    `insecure-skip-tls-verify` fallback — and `api_server` must be a
    parseable `https://` URL with a host and no embedded userinfo (a typo
    or `http://` can't ship the token in cleartext).
  - **`cluster:` is the single source** of `PLUGIN_KUBECONFIG`: the parser
    rejects a job that also sets `with.kubeconfig` or defines
    `PLUGIN_KUBECONFIG` via `variables` / `secrets` / `id_tokens` / a
    `parallel.matrix` dimension, and an `approval` gate can't declare
    `cluster:`.
  - **The cluster name is immutable** (it's the dispatch-time identity of
    every reference — rename = delete + recreate, guarded by the
    usage-check), and **exec-auth kubeconfigs are rejected at registration**
    (the auth binaries aren't shipped and `exec` can hide secrets in
    argv/env beyond the masker's reach).

  Docs: [Cluster registry](docs/src/content/docs/concepts/clusters.md) +
  `cluster:` in the [YAML
  reference](docs/src/content/docs/pipelines/yaml-reference.md).

## v0.40.0 — 2026-06-16

### Added

- **Cause-aware run badge** (#49) — run lists and the run-detail header now
  show *how* a run was triggered with a distinct icon + label per cause
  (PR / Push / Tag / Manual / Schedule / Poll / Upstream) instead of the
  bare `cause` string, so a pull-request run reads differently from a push
  at a glance. `webhook` (the stored branch-push cause) and `poll` render
  as Push/Poll; unknown causes fall back to the raw string.

### Fixed

- **Approval gate: match approvers by email, not just display name** (#51)
  — the allow-list compared the user's display Name (email only as a
  fallback when Name was empty). Under OIDC the `name` claim is always set,
  so a gate listing the stable email never matched and was silently
  unapprovable (403, no audit event). Each `approvers:` entry now matches
  the deciding user's name OR email; `approver_groups` (matched by user id)
  stays the most robust path. Backward-compatible.

## v0.39.3 — 2026-06-15

### Fixed

- **Re-running a tag/PR run lost its CI vars (`CI_TAG_NAME` etc.)**
  (HIGH): `RerunRun` hardcoded `cause="manual"` with only `rerun_of` in
  cause_detail, discarding the original run's `tag_name` / PR metadata.
  On rerun `addTagVars`/`addPullRequestVars` then emitted nothing, so a
  `deploy.version: ${CI_TAG_NAME}` (or any `${CI_*}` shell reference)
  failed to resolve at dispatch — `deploy.version could not be resolved
  for this run: unresolved ${CI_*} shell reference`. Rerun now carries
  the original `cause` + the semantic cause_detail keys
  (`tag_name`/`tag_message`/`tagger`, `pr_number`/`pr_labels`, …)
  forward, stamping `rerun_of` and refilling fresh
  provider/delivery/material/modification bookkeeping. A manual *Run*
  (not Rerun) of a tag pipeline still has no tag context by design —
  use Rerun to reproduce a tagged release.

## v0.39.2 — 2026-06-15

### Fixed

- **Re-running a failed job left downstream approval gates stuck
  `canceled`** (HIGH): when a stage fails, the cascade fail-fast-cancels
  every queued downstream stage/job — including awaiting approval gates
  and the production stage behind them. `RerunJob` reopened only the
  rerun job's own stage + the run, so a successful rerun re-finalized
  the run as `success` with the gate dead in `canceled` and production
  silently skipped. (Hit live: a release whose `deploy-stage` failed on
  a missing `ARGOCD_SERVER` secret, was fixed and rerun, completed
  green with the prod gate unreachable.) `RerunJob` now revives the
  system-canceled downstream — non-gate jobs back to `queued`, gates
  back to `awaiting_approval` (re-stamping `awaiting_since`) — scoped to
  stages after the rerun job and skipping rows a user explicitly
  cancel-killed (`cancel_requested_at` set). The needs-gate re-culls any
  revived job whose upstream is still failed.
- **`argocd` plugin deploy step produced no log output** (LOW): `argocd
  app set` is silent on success, so a CMP deploy finished in seconds
  with nothing in the log — reading as "it talked to nothing". The
  plugin now echoes the resolved `==> argocd …` invocation before
  running it (auth token stays in the env, never on argv). Additive
  (stays `v1`).

## v0.39.1 — 2026-06-15

### Fixed

- **`tag` plugin failed to push on private repos** (HIGH): the agent
  clones private repos with a token embedded in the origin URL, and the
  tag plugin prepended a second `user:token@` instead of stripping the
  existing creds — producing `https://user:TOKEN@x-access-token:CLONE@host/…`
  that git parses as `host:port` ("Port number was not a decimal
  number"), failing the tag push (exit 128). Now strips any embedded
  `user:token@` and pushes the clean URL, authenticating via
  `GIT_ASKPASS` (token off argv) — same pattern as `release-pr`.

## v0.39.0 — 2026-06-15

### Added

- **`trivy` plugin: `skip-dirs` input** — forwards a comma-separated
  dir/glob list as trivy's `--skip-dirs` on fs/repo scans. Lets a
  source scan exclude build-time dependency trees
  (`skip-dirs: "node_modules,vendor"`) that never reach the runtime
  image, so their CVEs don't fail the gate; pair with a
  `scan-type: image` job to cover what actually ships. Additive
  (stays `v1`).

## v0.38.1 — 2026-06-15

### Fixed

- **Branch push fanned out to non-push pipelines** (HIGH): a webhook
  branch push triggered every pipeline whose implicit material matched
  the repo+branch fingerprint, without checking `when.event`. A
  pipeline declaring `when.event: [tag]` or `[manual]` keeps an
  implicit material on the default branch, so it fired on every
  unrelated push — breaking the anti-loop contract of the
  tag-driven release flow. The branch-push path now filters materials
  by `events` containing `"push"`, symmetric with the tag-push and
  pull_request paths, in both the GitHub (`handler.go`) and
  GitLab/Bitbucket (`multi.go` `persistPush`) handlers. The filter runs
  after drift (config sync still observes the push) and before
  `when.paths`. A `manual`-only pipeline now never fires from any
  webhook event. Empty `events` defaults to `["push"]` (back-compat).

## v0.38.0 — 2026-06-15

### Added

- **`release-pr` plugin**: opens (or updates) a curated release PR for
  a gated delivery flow. Bumps a `VERSION` file on a `release/<ver>`
  branch cut from the base, opens the PR via `gh` for peer sign-off;
  merging it (which touches `VERSION`) is the signal a downstream tag
  pipeline keys on. Version selection stays in `semver-bump` upstream;
  curation + approval stay in git/GitHub. Hardened on review: SemVer
  validation (bare or `v`-prefixed), path guards on the version/notes
  files (a `notes_file` like `/proc/self/environ` can't leak the
  token into the PR body), branch cut from base (never the triggering
  checkout), `GIT_ASKPASS` auth (token never on argv), and
  `--force-with-lease` pinned to the remote sha so a concurrent cut
  fails loud instead of clobbering.

### Changed

- **`argocd` plugin: `plugin_env` input** for Argo apps backed by a
  config-management plugin. It forwards a single `--plugin-env
  NAME=value` as one argument, so a multi-token Helm CMP value
  (`HELM_ARGS=--set image.tag=X -f values.yaml`) survives intact — the
  free-form `command` word-split it before. Additive (stays `v1`).
  Also corrected the `&&`-chained `app set` example, which never
  worked (`exec` passes `&&` as a literal arg, not a shell operator).
- Plugin CI (`plugins.yml`) now runs each plugin's `entrypoint_test.sh`
  (a mock-PATH shell unit test, no new dependency) before the image
  build.

## v0.37.0 — 2026-06-14

### Added

- **Log viewer phase folding** (#48): the job log now folds into
  collapsible sections on the agent's `── ` phase markers, with each
  phase's duration and status on its header. Successful phases collapse
  by default; the running phase, failed phases, and any section holding
  a search match or `#L<seq>` permalink stay open. Auto-collapse on
  completion respects a paused operator — a phase you're reading while
  follow is off isn't yanked shut. Search and permalinks force-open the
  containing section before scrolling. Pure client work over the
  existing log markers; no pipeline or contract change.

### Changed

- **Lint debt zeroed** (#46): golangci-lint (default linters) now
  reports clean across server/agent/cli — including two tests that
  looked like they tested but didn't (`Hash(body) != Hash(body)`,
  an empty `if` branch) and a `tar.TypeRegA` deprecation. All
  behaviour-preserving; server/agent are functionally identical to
  v0.36.0.

### Docs

- Deployment primitive (#39) + matrix decompose built-in (#42) finally
  documented; new plugin versioning & pinning policy (#47).

## v0.36.0 — 2026-06-14

Internal refactor — no behavioural change to pipelines.

### Changed

- **Reference substitution unified into one package** (#44): the
  strict `${{ NAME }}` / soft `${VAR}` substitution — which the CLI's
  `run-local` simulator carried as a byte-for-byte copy of the
  scheduler's — now lives in a single `server/pkg/refs`, imported by
  both. Removes the drift risk between what `run-local` previews and
  what the server actually dispatches. The "unresolved reference"
  error now folds the run-local hint inline; resolution behaviour is
  otherwise identical. The needs-output (`${{ needs.X.outputs.Y }}`)
  and deploy-version refs stay in the scheduler — they need
  dispatch-only context the run-local path doesn't have.
- **Oversized source files split** (#43): `parse.go`,
  `scheduler.go`, `assignment.go` and `runner.go` (each 800–1170
  lines) were split along cohesive seams — needs-resolution,
  deploy-version resolution, job sub-steps, runner lifecycle — to the
  ~400-line budget. Three files stay just above it because each is a
  single irreducible function (`toJob`, `BuildAssignment`,
  `dispatchRun`); splitting those would be a logic refactor, out of
  scope here.

### Removed

- Dead `notificationAtIndex` helper, long superseded by
  `effectiveNotificationAtIndex` (which adds the project-list
  fallback precedence) — flagged by `staticcheck` during the split.

## v0.35.0 — 2026-06-14

### Added

- **Matrix dimensions decompose into per-job env vars** (#42): a
  `parallel.matrix:` job now sees each dimension as its own variable —
  `OS: [linux]` exposes `$OS=linux` to `script:`, so
  `GOOS=$OS GOARCH=$ARCH go build` works directly. The combined
  `GOCDNEXT_MATRIX="ARCH=amd64,OS=linux"` key stays for back-compat.
  A dimension is also referenceable as `${{ OS }}` in plugin `with:`
  (not in `image:`, which is sent verbatim, nor in another
  `variables:` entry). The parser rejects, at apply time, a dimension
  whose name isn't a valid env identifier, uses the reserved
  `CI_`/`GOCDNEXT_` prefix, or collides with a `variables:` /
  `secrets:` / `id_tokens:` name; dimension values can't contain `,`
  or `=` (the matrix-key separators).

## v0.34.0 — 2026-06-13

Deployment rollback (#39, phase 3) — the operational half of the
deployment primitive.

### Added

- **One-click rollback** from the Environments tab: each successful
  deploy in an environment's history gets a roll-back action (offered
  only while its run still exists). It re-runs the deploy job of that
  run — whose outputs are immutable, so `${{ needs.*.outputs.* }}`
  re-resolves the SAME version and the deploy ships it again — and
  records a fresh revision flagged `is_rollback=true`. No version
  override, no snapshot: the old version "freezes" for free.
- `POST /api/v1/projects/{slug}/environments/{id}/rollback`
  (`{to_revision_id}`), maintainer+, audited as `deploy.rollback`.
  Returns 202 — the re-dispatch is async; follow the run to see it
  land. Rejects a rollback to a non-successful deploy or to one whose
  run was garbage-collected.

### Fixed

- **Concurrent rerun/rollback race**: `RerunJob` read a job's status
  and reset it in separate statements, so two concurrent calls could
  both reset a terminal job — at worst flipping a job another caller
  had already redispatched (`running` → `queued`) and orphaning the
  live attempt's in-progress deploy revision. The reset now takes a
  `SELECT … FOR UPDATE` row lock, serializing the check-then-reset:
  exactly one caller wins, the rest get "job still active".

## v0.33.0 — 2026-06-13

First-class deployment tracking (#39, phases 1–2). A `deploy:` marker
turns "some job ran a plugin" into "version X shipped to environment
Y" — gocdnext records the deploy; your plugin (Argo/Helm/kubectl)
still performs it.

### Added

- **`deploy:` marker on a job**: `deploy: {environment: <name>,
  version: <string>}` on an executable job (mutually exclusive with
  `approval:`). `version` is optional (defaults to the commit short
  sha) and opaque — image tag, chart version, app revision, whatever
  identifies what shipped. It only accepts `${{ needs.*.outputs.* }}`
  and `${{ CI_* }}` refs (never secrets/variables — the version is
  persisted and shown in the UI); anything else is rejected at apply.
- **Environments registry + deployment history**: an environment is
  lazy-created the first time a job deploys to it. Each successful
  deploy records a revision (version, who, when, which run); the
  current version is the newest successful revision. Deploy records
  survive run retention as an audit fact.
- **Environments tab** (per project): a card per environment showing
  what's deployed now — version, status, deployer, run link — with a
  lazily-loaded per-environment history timeline. Read-only in this
  release; one-click rollback is phase 3.
- **Read API**: `GET /api/v1/projects/{slug}/environments` and
  `.../environments/{id}/deployments` (scope-guarded per project).

### Notes

- The promote-then-deploy pattern is two jobs: an `approval:` gate and
  a separate executable job carrying `deploy:` with
  `needs: [<gate>]`. The approval gate stays a pure gate (it executes
  nothing); the deploy job is where the revision is recorded.
- Retries/reaper-requeues are tracked per `(job_run, attempt)`, so a
  retried deploy never produces a duplicate "current" or a ghost
  in-progress entry.

## v0.32.2 — 2026-06-13

### Changed

- **Cache store reports progress and size instead of going silent**:
  a large cache store (tar + upload of a multi-hundred-MB GOCACHE)
  ran for minutes with no log output, so a green job read as "stuck"
  (operator-reported 2m51s gap). Each store now announces its start
  (`cache "go-lint": storing 1 path(s)…`) and reports the size +
  duration on completion (`cache "go-lint": stored (234.5 MB in
  2m51s)`), in both shared and isolated mode. Sizes are decimal
  (1000-based) to match cloud-console object sizes.

## v0.32.1 — 2026-06-12

### Fixed

- **Cold-archival no longer eats a job's final log lines**
  (operator-reported "post-job …" with no "done" marker, and the
  cache-store output missing): the archiver was enqueued straight
  from the JobResult handler, which fired BEFORE the 200ms log
  batcher had flushed the job's trailing lines. The archiver then
  snapshotted `log_lines` without them, uploaded that incomplete
  archive, and deleted the rows — the late flush landed as orphan
  rows the archive-first read path never shows. A job with a long
  silent tail (e.g. a 2m51s cache store) was the perfect trigger:
  the only lines in flight at completion were the trailing phase
  markers, guaranteed to be in the unflushed window. The archive
  submit now rides a FIFO barrier through the same log batcher
  (`AfterFlush`), so it only reads `log_lines` once those final
  lines are durable — no timing assumption, no grace window. As a
  side effect the prior divergence between the UI (archive-first)
  and the `log.txt` download (log_lines-first) for a freshly
  archived job is gone.

## v0.32.0 — 2026-06-12

CLI authentication (#38) and an honest parser (#40): the two
highest-leverage items from the improvement review.

### Added

- **CLI Bearer-token auth** (#38): `gocdnext login --server <url>`
  reads an API token from stdin/file/TTY (never argv — same
  contract as `secret set`), validates it against
  `GET /api/v1/me`, and stores it in
  `~/.config/gocdnext/config.json` (0600), keyed by server URL so
  multiple servers coexist. Every server-facing command (`apply`,
  `secret set/list/rm`) now sends `Authorization: Bearer`.
  `GOCDNEXT_TOKEN` overrides the file for CI/bots. `gocdnext
  logout` removes the local copy (revocation stays in the web UI).
  A 401 from any command prints a hint pointing back at `login`.
  No token configured → no header, so `auth.enabled=false`
  deployments keep working unchanged. OAuth2 device flow stays a
  phase-2 follow-up on #38.

### Changed

- **BREAKING — unenforced YAML keys are now parse errors** (#40):
  `rules:` on a job, job-level `when:`, and pipeline-level
  `when.status` were accepted by the schema but enforced by
  nothing — a silent broken promise (a `rules:` block that gates
  NOTHING almost shipped as a migration safety rail). The parser
  now rejects them with errors naming the working alternative:
  `when.paths` for change-based triggering, `approval:` for
  promotion gates, `notifications:` for status-conditioned
  delivery. Already-persisted definitions are unaffected (the keys
  did nothing); only re-applying a file that declares them fails.
  The repo's own examples taught two of these keys — fixed.

## v0.31.1 — 2026-06-12

### Fixed

- **Job drawer log area no longer leaves dead space**
  (operator-reported): the LogPane capped its scroll area at a
  fixed height while the drawer hands it the full remaining
  height — short logs left a large blank band inside the bordered
  container. The pane root now owns the height budget (default cap
  unchanged for run-page cards; fill-height consumers override)
  and the scroll area stretches with flex. The drawer's old
  jump-to-top/bottom buttons — which scrolled a wrapper that no
  longer scrolls — were removed in favor of the pane's own.

## v0.31.0 — 2026-06-12

The log experience train: where the time went, and a viewer that
behaves like a tool instead of a wall of text (#37).

### Added

- **Phase-boundary markers in job logs**: the agent prints `──`
  markers with elapsed time at every post-task boundary — "tasks
  completed in 1m12s", "cache store (1 entry) … done in 34s",
  "artifact upload done in 8s", "post-job (artifacts + caches)
  done in 41s" (isolated). The operator-reported "job stuck for 4
  minutes" was a green build whose silent phases printed nothing;
  the UI's per-line elapsed column now attributes every gap.
  Markers are gated on the same conditions as the work (an agent
  without a cache client stays byte-silent about caches).
- **Interactive log pane** (run page job cards + the job drawer):
  smart follow — tail -f pinned to the bottom while the job runs,
  auto-pausing when you scroll up and resuming at the bottom;
  jump to top/bottom; in-log search with match count and
  Enter/Shift-Enter navigation (line-level highlight); copy
  (head + omission note + tail); **download of the FULL log** via
  the new `GET /runs/{id}/jobs/{jobId}/log.txt` endpoint (streamed
  from the DB row by row, scope-checked against the run in the
  URL); `#L<seq>` permalinks — line numbers are anchors you can
  paste in a PR comment or incident channel.

### Fixed

- **Misleading isolated-mode cache message**: a still-templated key
  at store time means the fetch-phase EXPANSION failed (expansion
  stamps the resolved key in place on success) — the message now
  points there instead of claiming templated keys are unsupported.

## v0.30.0 — 2026-06-12

Coverage phase 2 — the actionable half of #36: the delta a PR
reviewer reads, and the gate an operator opts into.

### Added

- **Delta vs main**: `/runs/{id}/coverage` rows now carry the
  latest push-run measurement of the same (job, matrix) series as
  `baseline`; the Coverage tab shows a `±N.Npp vs main` chip and
  the GitHub check-run summary lists per-series percentages with
  the same delta. Self-exclusion guaranteed: a push run never
  baselines against itself. Baseline lookup is enrichment — a
  failure degrades to "no delta", never an error.
- **`coverage_report.fail_under` (opt-in gate, default off)**:
  when set, the agent fails the job if total coverage lands below
  the threshold (at-threshold passes). Bypass-proof by design:
  with the gate set, a missing/oversized/unparsable coverage file
  fails the job too — deleting the profile must not turn the gate
  green. Gate failure skips cache store and artifact upload,
  mirroring task-failure semantics in both workspace modes.

## v0.29.0 — 2026-06-12

Coverage lands in the UI (#36) — the Tests tab's sibling. A
`coverage-unit.out` used to be an artifact nobody opened; now it's
a number you can watch move.

### Added

- **`coverage_report:` on jobs**: one file + format (`go-cover` |
  `lcov` | `cobertura`), parsed by the AGENT after tasks complete
  (failure included — red test runs still produce valid profiles).
  Only the summary crosses the wire: lines covered/total + a
  per-package breakdown capped at 200 (worst-first, loud
  truncation, exact totals). go-cover counts statements with
  duplicate-block merging; lcov prefers LH/LF with DA fallback;
  cobertura sums exact `<line>` elements, never the float rates.
- **Coverage tab on the run page**: per-job percentage (same
  100×covered/total formula the agent logs — UI and job log can
  never disagree), tri-color bar, collapsible package breakdown,
  and a per-job trend sparkline over the pipeline's recent runs —
  series are keyed by (job, matrix cell), never blended across
  jobs. Tab badge shows the run-wide line-weighted percentage.
- **API**: `GET /runs/{id}/coverage` + `GET
  /pipelines/{id}/coverage-trend?limit=`.
- Persistence mirrors test_results end to end: snapshot-CAS write
  (stale agent/attempt drops loudly, reruns upsert the same row),
  revoked-session drops on the stream, migration 00045 with the
  trend index.

## v0.28.0 — 2026-06-12

The CLI grows its local loop (#32) — the push → webhook → wait
cycle was the tax on every pipeline iteration this far.

### Added

- **`gocdnext validate`**: parses `.gocdnext/*.yaml` with the real
  server parser (extracted to `server/pkg/parser` in v0.27.2
  precisely for this). One line per file, every file checked even
  after a failure, exit 1 on any. No server, no Docker.
- **`gocdnext run-local`**: executes a pipeline against the local
  Docker daemon — stages in order, `needs` topology, matrix cells,
  `services:` on a per-run network reachable by name, shared
  workspace at `/workspace`, agent-identical `PLUGIN_*` env
  transform, `CI_*` synthesized from local git. Secrets come from
  `--env-file` and fail loud when missing; approval gates
  auto-skip with a warning. Deliberate boundaries (caches,
  artifact backend, id_tokens, profiles) documented in the CLI
  reference.

## v0.27.2 — 2026-06-12

### Fixed

- **Cache store dying with exit 137 on big caches**
  (operator-reported): the housekeeper sidecar — where the
  cache/artifact `tar -czf` actually runs — shipped with minimal
  requests and NO limits, sized for idling. A cluster LimitRange
  then defaults the container to a pathological cap, and the tar
  exec gets OOM-killed/CPU-starved exactly when a cache first
  becomes big enough to be worth keeping (a freshly-populated Go
  module+build cache). Limits are now explicit: 1 CPU / 512Mi,
  requests stay minimal. The job itself was never failed by this
  (cache store degrades gracefully), but every run rebuilt cold.

## v0.27.1 — 2026-06-12

### Fixed

- **Reject confirmation is a real dialog** (operator-reported): the
  stage-dropdown Reject shipped with a native `confirm()`, which
  reads as a browser artifact instead of product UI. Now a proper
  destructive Dialog (shadcn) spelling out the blast radius — the
  run fails permanently and downstream stages are skipped.

## v0.27.0 — 2026-06-12

Monorepo ergonomics train: `when.paths` (#34) + buildx registry
mirror (#35) — the two remaining platform gaps the Woodpecker→
gocdnext port exposed — plus approve/reject straight from the
project page.

### Added

- **`when.paths` — path-filtered triggers (#34)**: the pipeline
  fires only when a changed file of the triggering push/PR matches
  one of its globs (doublestar, repo-relative, validated at apply).
  Changed files come from the push payload (GitHub/GitLab) or the
  PR files API (GitHub, paginated to 3000 files, credentials via
  the same PAT/App resolution config sync uses — fetched lazily,
  only when a matched pipeline actually declares paths). The
  semantics are FAIL OPEN everywhere the set can't be known
  completely (Bitbucket pushes, >20-commit payloads, files-API
  errors, GitLab/Bitbucket PRs pending adapters): extra runs are
  noise, silently missing CI is an incident. Fully-filtered
  deliveries are acknowledged with `filtered_by_paths` and create
  no run rows.
- **buildx `mirror:` input (#35)**: routes docker.io base-image
  pulls through a pull-through mirror (path prefixes supported)
  via a generated buildkitd.toml, with automatic fallback to the
  Hub on miss — kills the anonymous-rate-limit roulette on shared
  NAT egress. Optional `mirror-username`/`mirror-password` for
  authenticated mirrors; mirror value is charset-validated before
  TOML interpolation.
- **Approve/Reject in the project page**: the stage strip's job
  dropdown now offers Approve and Reject when the job is awaiting
  approval — no more drilling into the run to act on a gate.
  Reject confirms first (it permanently fails the run); the server
  still enforces role + quorum, the menu is convenience.

## v0.26.0 — 2026-06-12

`[skip ci]` support (#33) — the missing piece for GitOps-style
pipelines that commit back to their own repo: without it, an
image-tag bump job pushing to main retriggers itself forever (the
run counter mints a new tag each lap, so the loop never converges).

### Added

- **Commit-message CI skip**: branch and tag pushes whose
  head-commit message contains `[skip ci]`, `[ci skip]` or
  `[no ci]` (case-insensitive, anywhere in the message) create no
  runs. All three providers (GitHub, GitLab, Bitbucket — the
  GitLab/Bitbucket path shares one dispatch routine). Deliveries
  get a distinct `skipped` status — filterable in
  Settings → Webhooks — so "intentionally skipped" never reads as
  "didn't match anything", and the 200 response body carries the
  matched marker for the provider's redelivery view.
- Boundaries, on purpose: `pull_request` events NEVER honor the
  markers (a contributor must not be able to bypass PR validation
  from their own commit message); annotated tags can't be skipped
  (no commit message in the payload — GHA has the same caveat);
  config drift still observes skipped pushes, so a `[skip ci]`
  commit editing `.gocdnext/` syncs pipelines without running them.

### Fixed

- **Plugins CI: contract tag from the manifest** — the workflow
  hardcoded `:v1` for every plugin while the node manifest declared
  `image_tag: v2`, so the docs catalog rendered `node@v2` examples
  against a tag that was never published (operator-reported
  ImagePullBackOff). The matrix now reads `image_tag:` from each
  plugin.yaml and publishes it alongside `v1` (same digest — v1
  keeps tracking the current contract since pinned consumers have
  been getting v2 semantics under the v1 tag since the v0.4.39
  rewrite anyway).

## v0.25.0 — 2026-06-11

OIDC signing-key management lands in the web UI — `/settings/oidc`.
Until now rotation was API-only, which made the emergency runbook
(key compromise at 3am) a curl-from-memory exercise.

### Added

- **/settings/oidc** (admin-only, new "OIDC issuer" tab): discovery
  endpoint links (relative hrefs — they resolve on the public host
  in the standard single-ingress deployment) and the signing-key
  lifecycle table (active / retired-in-JWKS / revoked, newest
  first). Key material never reaches the page — the admin API only
  serves lifecycle metadata; the JWKS stays the sole public-key
  surface.
- **Rotate key** (graceful): one confirm — the old key keeps
  verifying in the JWKS until in-flight tokens expire, zero impact
  on running jobs.
- **Emergency rotate**: destructive dialog that requires typing the
  active kid to arm the button, with the blast radius spelled out
  (already-issued tokens stop verifying immediately; verifiers may
  cache the old JWKS up to 5 minutes). The server action's mode is
  a closed Zod enum — a typo'd mode is rejected client-side rather
  than silently degrading to graceful (the server treats an empty
  mode as graceful, so this guard matters).

No backend change — the admin endpoints shipped in v0.20.0.

## v0.24.0 — 2026-06-11

Twelve plugins closing the remaining catalog-gap issues in one
sweep — #25 (static deploys), #26 (registry publishing), #27
(language toolchains), #29 (release observability). The catalog
reaches 65 plugins.

### Toolchains (#27)

- **php**: php:8.3-cli + composer 2; auto `composer install`
  (no-install opt-out), COMPOSER_CACHE_DIR in the workspace.
- **ruby**: ruby:3.3 with build-base + headers (native gems:
  nokogiri/pg/ffi compile out of the box); auto `bundle install`,
  BUNDLE_PATH=vendor/bundle for cache + artifact reuse.

### Registry publishing (#26)

- **npm-publish**: token via user-scoped .npmrc (never argv,
  never the workspace); `if-exists: skip` for idempotent retried
  releases; tokenless --dry-run for PRs.
- **pypi-publish**: uploads pre-built dist/ via twine; `twine
  check` always runs first (a broken long_description otherwise
  fails AFTER the version is burned); check-only is the no-token
  PR preflight; --skip-existing for retries. Trusted-publishing
  note: PyPI's OIDC exchange allowlists issuers (GitHub/GitLab/
  Google/ActiveState) — custom issuers not accepted yet.
- **crates-publish**: CARGO_REGISTRY_TOKEN via cargo's native
  env; --dry-run packages + verifies without a token.
- **maven-central-publish**: uploads a pre-built bundle to the
  Sonatype Central Portal API and polls validation to a terminal
  state (AUTOMATIC | USER_MANAGED). GPG signing deliberately
  stays in the build job — this container never sees key
  material.

### Static deploys (#25)

- **gh-pages**: fresh orphan commit force-pushed per deploy
  (pages history is noise that bloats clones); remote derived
  from the workspace origin with embedded credentials STRIPPED —
  pushes use the operator's GIT_TOKEN via GIT_ASKPASS — the push
  URL stays credential-free, so the token never reaches argv
  (`/proc`-visible) nor git's URL-embedding error output;
  .nojekyll automatic, cname: input. A failed push fails the job
  (no pipe on the push — it would mask git's exit code).
- **netlify** / **cloudflare-pages**: thin pinned-CLI wrappers
  (netlify-cli 17, wrangler 3); tokens ride each CLI's native env
  contract; preview-vs-prod + PR-alias inputs.
- **vercel** (pinned CLI 37): the Vercel CLI has no env-var auth
  and `--token` would expose the secret on argv — the plugin
  writes the CLI's own auth.json into a 0700 temp dir and points
  `--global-config` at it, keeping argv clean (verified by argv
  sentinel sweep in E2E).

### Release observability (#29)

- **sentry-release**: create → set-commits (--auto, degrading
  gracefully on shallow clones) → sourcemaps → finalize → deploy
  marker. Version defaults CI_TAG_NAME → CI_COMMIT_SHA.
- **deploy-marker**: Datadog events / Grafana annotations behind
  one `provider:` switch; title/text default from run context.

### Fixed

- **Plugins CI: registry build cache** — the goose image failed
  both the v0.22.0 and v0.23.0 tag runs with "blob … not found"
  at cache import: full-catalog rebuilds blow through the Actions
  cache's 10 GB per-repo cap every release, LRU eviction leaves
  per-scope indexes pointing at deleted blobs, and buildkit fails
  the import instead of treating it as a miss. The plugins
  workflow now caches to GHCR (`gocdnext-plugin-buildcache:<name>`,
  no size cap, no eviction race); fork PRs read the public cache
  but never write. No artifact impact — goose:v1 from the v0.21.0
  run is byte-equivalent (identical Dockerfile).

### Validation

Every plugin built; E2E against real tools where hermetic: php
composer-install + run, ruby bundle + rake, npm pack --dry-run,
twine check on a real wheel, cargo publish --dry-run (package +
verify), gh-pages content push to a local bare repo (branch
carries .nojekyll/CNAME/site), maven-central upload + status
polling against a mock portal, deploy-marker against mock
Datadog/Grafana APIs. CLI wrappers (netlify/vercel/wrangler/
sentry-cli) validated for input contracts + pinned CLI presence.

## v0.23.0 — 2026-06-11

SAST/SCA plugins — `semgrep` + `osv-scanner` (issue #28) — plus
two operator-reported fixes: the ingress was 404ing the OIDC
discovery endpoints, and two concept pages were missing from the
docs sidebar.

### Plugins

- **semgrep** (SAST): registry packs (`p/golang`,
  `p/owasp-top-ten`) or local rules. The FULL report (every
  severity) is always written as SARIF — the `fail-on` threshold
  (error | warning | info | none) only decides the exit code, so
  the artifact never loses findings to the gate. Severity is
  resolved per the SARIF spec from each rule's
  `defaultConfiguration.level` (semgrep doesn't stamp levels on
  results — naive `.level` reads count everything as info).
  Telemetry off by default. `baseline-commit` reports only
  findings introduced since a commit — the PR pattern that keeps
  legacy debt from blocking new work.
- **osv-scanner** (SCA): lockfile-level scanning across
  ecosystems against OSV.dev, complementing trivy's image/fs
  focus. Built from the pinned module version (`go install
  @v2.0.0`, checksum-db verified). `fail-on: none` converts ONLY
  the findings-exit into success — scan errors (broken lockfile,
  network, no lockfiles found) stay loud, so report-only mode can
  never fake a clean scan. Ignores/baseline via
  `osv-scanner.toml` with per-entry reasons.

Both E2E-tested in real images: semgrep against a local-rule
fixture (severity gating across error/warning/none, clean-repo
pass, paths narrowing); osv-scanner against a go.mod with known
CVEs (53 findings → exit 1; report-only; lockfile-less dir fails
loud even with fail-on: none).

### Fixed

- **Ingress 404 on `/.well-known/*`** — v0.20.0 shipped the OIDC
  issuer + the chart env var but not the ingress route: requests
  fell through to the web catch-all. `/.well-known` added to the
  default `serverPaths` (Ingress and Gateway API both). Operators
  with a custom `serverPaths` override need to add it manually.
- **Docs sidebar** — the "OIDC id_tokens" and "Database
  migrations" concept pages were reachable only via search;
  both now listed under Concepts.

53 plugins in the catalog.

## v0.22.0 — 2026-06-11

New `pr-comment` plugin (issue #24) — post or update-in-place a
comment on the PR/MR that triggered the run. Closes the feedback
loop the webhook trio opened: terraform plans, migration DDL
previews and coverage diffs now land INSIDE the review, not just
in the CI log.

- **Zero-config targeting**: provider + repo + number resolved
  from `CI_PULL_REQUEST_URL` (stamped by all three webhook
  providers) via path shape — `/pull/` GitHub, `/-/merge_requests/`
  GitLab, `/pull-requests/` Bitbucket. Self-hosted GitHub
  Enterprise (`/api/v3`) and GitLab (`/api/v4`) derived from the
  URL host; GitLab subgroup paths URL-encoded correctly.
- **Upsert by default**: a hidden HTML-comment marker
  (default `gocdnext/pr-comment:<job>`) lets the plugin find and
  edit its own previous comment — successive pushes update one
  comment instead of stacking duplicates. `mode: create` opts
  out; distinct markers coexist.
- **Non-PR runs are a loud success no-op** so
  `on: [push, pull_request]` pipelines don't fail their push leg.
- Bodies over 60 KB truncated with an explicit notice (GitHub's
  cap is 65536 chars — silent 422s on big terraform plans help
  nobody). Tokens via `secrets:` ride a curl config file, never
  argv. `dry-run` + `api-base` inputs for preflight and proxies.
- Auth: `GITHUB_TOKEN` / `GITLAB_TOKEN` / `BITBUCKET_TOKEN` (or
  username + app password). Automatic GitHub App token injection
  is a possible follow-up.

Validated end-to-end against a mock API: create → upsert-edit
(single comment, no duplicates) → distinct-marker coexistence →
mode:create, plus 401 fail-loud with the API body in the log, and
URL-shape parsing for github.com / GHE / GitLab subgroups /
Bitbucket. 51 plugins in the catalog.

## v0.21.0 — 2026-06-11

Database migration plugins — `flyway`, `liquibase` and `goose`
(issue #30, plus goose for the Go ecosystem / dogfooding) — and a
new **"Database migrations in pipelines"** concept page covering
what actually makes a migration safe under canary / blue-green.

### Plugins

Shared contract across the three:

- **Connection material via `secrets:` only** — each plugin reads
  its tool's native env (`FLYWAY_*`, `LIQUIBASE_COMMAND_*`,
  `GOOSE_DBSTRING`); there are no url/user/password inputs on
  purpose, because `with:` values land in the persisted pipeline
  definition and credentials never belong there. Values also never
  touch argv.
- **Forward-only enforced**: `down` / `rollback*` / `redo` /
  `reset` / `repair` are rejected with an explanatory error —
  rollback in pipelines is a corrective forward migration.
- **Validate-on-PR / apply-gated convention** baked into every
  example: `validate` (+ `info` / `update-sql` / `status`) on PR
  pipelines, the mutating command only on the protected branch,
  ideally behind an approval gate, always BEFORE the deploy.

Per-tool:

- **flyway**: `info | validate | migrate`. Postgres lock hygiene
  ON BY DEFAULT — `lock_timeout 5s` + `statement_timeout 15min`
  injected via initSql, so a DDL that can't take its lock fails
  fast instead of queueing production traffic behind it.
  Overridable per-job; `init-sql` input for full control.
- **liquibase**: `status | validate | update-sql | update` —
  `update-sql` is the real dry-run, printing the exact DDL in the
  job log for the PR reviewer.
- **goose**: `status | validate | up`, built from the pinned
  module version (`go install …@v3.27.0`, checksum-db verified)
  rather than trusting a registry image tag.

All three validated end-to-end against a real Postgres: migrate /
update / up applied and schema asserted, dry-run output checked,
blocked commands and missing-secret paths fail loud.

### Docs

New concept page: expand/contract as the one rule, the
**prohibition table** (rename-in-place, in-place type change,
unqualified NOT NULL, drop-still-read — and what to do instead),
why an aborted canary is the stress test, forward-only rationale,
Postgres lock hygiene (`lock_timeout`, `CREATE INDEX
CONCURRENTLY` + non-transactional caveats), the
migrate-before-canary DAG pattern, and a pre-merge checklist.
Cross-linked with the trunk-based-release prerequisite #3.

50 plugins in the catalog.

## v0.20.0 — 2026-06-11

OIDC token issuer for jobs — `id_tokens:` (keyless cloud auth).
The server is now an OIDC identity provider: jobs opt in via
YAML and receive short-lived RS256 JWTs as env vars, which GCP
Workload Identity Federation, AWS IAM OIDC, Azure federated
credentials and Vault JWT auth exchange for real credentials.
The long-lived service account key in `secrets:` disappears.
Parity with GHA `id-token: write` / GitLab `id_tokens:` (the
YAML shape follows GitLab).

### YAML

```yaml
jobs:
  deploy:
    id_tokens:
      GCP_ID_TOKEN:
        aud: https://iam.googleapis.com/projects/.../providers/x
      VAULT_JWT:
        aud: [https://vault.example.com, https://vault-dr.example.com]
```

`aud` required (scalar or list, no default — deliberate);
multiple tokens per job; env names validated (POSIX charset,
`CI_`/`GOCDNEXT_` reserved, collisions with variables/secrets
rejected at apply).

### Security design

- `sub` grammar is the policy surface:
  `project:{slug}:pipeline:{name}:ref_type:branch:ref:{branch}`
  (tags analogous). **PR runs mint a ref-less sub**
  (`...:pull_request`) — the attacker-controlled head ref never
  enters the sub, so branch-pinned cloud policies exclude PRs by
  construction. `:` rejected in pipeline names + percent-encoded
  in segments (grammar can't be impersonated).
- RSA-2048 signing key generated on first boot, sealed with the
  server's AES-256-GCM cipher in Postgres. Multi-replica boot
  race resolved at the database (partial unique index + ON
  CONFLICT); proven by an 8-goroutine race test.
- Signing is hand-rolled stdlib RS256 (the repo's GitHub App JWT
  pattern) — we never parse or verify untrusted tokens, which is
  where the JWT-library CVE class lives. Interop proven by
  verifying minted tokens with coreos/go-oidc end-to-end over
  HTTP discovery.
- Every JWT lands in LogMasks — bearer tokens never reach log
  streams. Minted fresh per dispatch (rerun = new jti/exp).
- Issuer disabled (no publicBase/secretKey) + job declaring
  tokens → job fails loud at dispatch. Never a silent dispatch
  without the token, never a wrong `iss`.

### Endpoints

- `GET /.well-known/openid-configuration` + `/.well-known/jwks.json`
  (public, served from memory, `max-age=300`).
- `POST /api/v1/admin/oidc/keys/rotate` — `graceful` (old key
  verifies until in-flight tokens expire) or `emergency`
  (compromise: out of the JWKS immediately). Audit-logged.
- `GET /api/v1/admin/oidc/keys` — lifecycle metadata, never
  material.

### Config

- `GOCDNEXT_OIDC_TOKEN_TTL` (chart: `server.oidc.tokenTTL`),
  default 1h, clamp [5m, 24h]. Tokens are minted at dispatch —
  exchange early in long builds.
- Feature gates on `GOCDNEXT_PUBLIC_BASE` (the `iss`; HTTPS
  required by clouds) + `GOCDNEXT_SECRET_KEY`.

### Compatibility

No proto change — tokens ride the existing assignment env +
log_masks fields, so old agents work unmodified. Migration
00044 (forward-only) adds `oidc_signing_keys`. New docs concept
page with per-provider trust snippets + key-compromise runbook;
example pipeline in `examples/oidc-deploy/`.

## v0.19.0 — 2026-06-10

New `dotnet` toolchain plugin — the first language gap closed
from the competitive catalog review (GHA / GitLab CI /
Woodpecker).

### Plugin

- Single image ships the **8.0 and 10.0 LTS SDKs side-by-side**
  (jdk-base pattern: multi-stage COPY of `sdk/`, `shared/`,
  `packs/`, `sdk-manifests/`, `templates/`, `metadata/`; the
  10.0 `host/fxr` muxer stays and runs both). LTS-only by
  policy — .NET 9 (STS, in support until 2026-11-10) is
  intentionally absent, same stance as jdk-base.
- `packs/` is load-bearing: with it, net8.0 ref packs resolve
  locally under a pinned SDK 8 — `dotnet build --no-restore`
  works fully offline. Building net8.0 under the default SDK 10
  fetches a newer ref-pack patch from NuGet once (inherent .NET
  roll-forward, same as GHA setup-dotnet; documented).
- `sdk:` input pins the major (8/10) for repos without a
  `global.json`, by writing one at the **workspace root** with
  the exact installed version + a provenance marker key:
  - conflict detection mirrors the muxer's upward walk from
    `working-dir`, so a repo-root `global.json` is caught even
    when the task runs in a subdir;
  - re-entry by a later task of the same job is idempotent
    (marker + byte-identical = ours);
  - two tasks pinning different majors fail loud — one job,
    one SDK pin, enforced structurally by root placement;
  - a repo file that merely *coincides* with our content (no
    marker) still fails loud, so an image-side SDK patch can't
    convert a silent pass into a surprise failure later.
- `NUGET_PACKAGES` redirected into the workspace
  (`.nuget-packages/`) for the native `cache:` block; same
  Testcontainers socket auto-config as the go plugin.

### Catalog

47 plugins. Nine issues opened for the remaining competitive
gaps (GitLab/Bitbucket commit status, pr-comment, OIDC job
tokens, static deploys, public registry publishing, php/ruby,
semgrep/osv-scanner, sentry/deploy-markers, flyway/liquibase).

## v0.18.1 — 2026-06-10

UI surface for the v0.15.1 deferred-cancel contract. When the
operator hits Cancel on a running job and the agent hasn't
acknowledged yet, the job card now renders a "Canceling…"
badge so the request is visible IN-page (the badge persists
through polling — not just a transient toast). Mirrors the
`cancel_requested_at` column the server already stamped.

### Changes

- `JobDetail.cancel_requested_at` is exposed on
  `GET /api/v1/runs/{id}` (sqlc query extended; field added to
  the wire shape with `omitempty`). Sibling jobs without an
  intent never carry the field.
- Web: amber "Canceling…" badge with a `Ban` icon and
  hover-title showing the request timestamp. Renders on
  `status ∈ {running, queued, assigning}` AND
  `cancel_requested_at != null`; hidden on terminal jobs.
- Toasts updated to reflect the deferred contract:
  - Run-level Cancel → "Cancel requested — running jobs will
    stop when the agent acknowledges. Queued jobs are canceled
    immediately."
  - Per-job Cancel → "Canceling X" with a description that
    distinguishes signaled (dispatch reached the agent) from
    deferred (agent session churning; Register replay or
    reaper finalises).

### Compatibility

No schema, proto, or migration change. The
`cancel_requested_at` column has existed since v0.15.1; this
release just teaches the read path and the UI about it.

## v0.18.0 — 2026-06-10

Bitbucket Cloud pull request webhook support (issue #12). Now
all three SCM providers fan out through the same dispatch path
— GitHub `pull_request`, GitLab `Merge Request Hook`, and
Bitbucket Cloud `pullrequest:*` all land in materials that
declare `on: [pull_request]`. Same `cause='pull_request'`, same
`cause_detail` shape, same `CI_PULL_REQUEST_*` env vars.

### Behaviour

- Triggerable subset: `pullrequest:created` /
  `pullrequest:updated` (the action verb is the X-Event-Key
  tail, since Bitbucket doesn't restate it inside the body).
  `pullrequest:fulfilled` (merged), `pullrequest:rejected`
  (declined), and the approval / comment events return 204.
- Defence-in-depth: `state == "MERGED"` short-circuits even
  when the action is a normally-triggerable verb — Bitbucket
  has been observed sending a trailing `updated` after merge.
- Repository label in logs prefers
  `destination.repository.full_name` (e.g. `acme/demo`) over
  the raw clone URL — same defensive rationale as the gitlab
  side.
- `pr_labels` stays absent in `cause_detail` for Bitbucket
  deliveries — Bitbucket Cloud has no PR label primitive, so
  `quorum_by_label` overrides never satisfy on this provider
  (correct: no labels declared ⇒ default quorum applies).

### Scope

- Bitbucket **Cloud** only (the SaaS, bitbucket.org). Bitbucket
  Data Center / Server emits `pr:opened` instead of
  `pullrequest:created` and has a different payload shape —
  out of scope for this release.

### Compatibility

No proto, schema, or migration change. The new branch on
`HandleBitbucket` is strictly additive on the `pullrequest:*`
event family; existing push webhooks (`repo:push`) are
untouched.

## v0.17.0 — 2026-06-10

GitLab Merge Request webhook support (issue #11). Materials
that declare `on: [pull_request]` now react to both GitHub PR
webhooks AND GitLab MR webhooks — the SCM webhook is the
provider boundary, the `pull_request` keyword stays uniform.
Same `cause='pull_request'` + same `cause_detail` shape
(`pr_number`, `pr_head_sha`, `pr_labels`, …) so the
`CI_PULL_REQUEST_*` env vars and `quorum_by_label` work
identically on either provider.

### Behaviour

- Triggerable MR actions: `open` / `update` / `reopen`. `close`
  and `merge` return 204 — the subsequent push to
  `target_branch` already covers that path.
- Defence-in-depth: if `state == "merged"` somehow arrives with
  a normally-triggerable action verb (some self-hosted installs
  emit a trailing `update` after the merge), the dispatch
  still bails out.
- MR labels lowercased + deduped, same contract as the GitHub
  side. `quorum_by_label` and the env-var path see the same
  shape regardless of provider.
- Project label in logs prefers `project.path_with_namespace`
  (e.g. `group/demo`) over the raw clone URL, since the URL CAN
  carry credentials in unusual self-hosted setups.

### Compatibility

No proto, schema, or migration change. Existing GitLab push
webhooks continue to work unchanged — the new branch is
strictly additive on the `Merge Request Hook` event header.

Bitbucket PR webhook parity is still tracked in issue #12.

## v0.16.0 — 2026-06-10

Matrix-selector resolution on job outputs (issue #21). A
downstream job can now pick a specific row of a matrix-expanded
upstream via `${{ needs.X.matrix[KEY].outputs.Y }}` instead of
the v0.11.0–v0.15.x error-loud-on-matrix behaviour. The bare
form `${{ needs.X.outputs.Y }}` still errors loud against a
matrix upstream — the selector is mandatory when the operator
declared `strategy.matrix`.

### YAML

Three selector forms accepted, picked by the upstream's
declared dimensions:

```yaml
jobs:
  bump:
    strategy:
      matrix:
        shard: [apac, emea, us]
    uses: ghcr.io/klinux/gocdnext-plugin-semver-bump@v1
    outputs:
      next: NEXT

  publish-apac:
    needs: [bump]
    variables:
      # 1-dim shortcut (shard is the only dim)
      TAG: ${{ needs.bump.matrix[apac].outputs.next }}
    image: alpine:3.20
    script:
      - git tag "$TAG"
```

| Form | When |
|---|---|
| `matrix[VALUE]` | 1-dim shortcut. Only valid when the upstream has exactly one matrix dimension. |
| `matrix[K=V]` | Explicit 1-dim. Stable shape if a second dim might be added later. |
| `matrix[K1=V1,K2=V2]` | Multi-dim. Order doesn't matter — selector and stored matrix_key are both lex-sorted before comparison. |

### Failure modes (all loud at dispatch)

- 1-dim shortcut against a multi-dim upstream → "use the explicit form matrix[k=v,...]"
- Unknown dimension in selector → cites declared dimensions
- Selector value matches no row → cites available canonical keys
- Selector against a non-matrix upstream → "drop the matrix[...] selector and use the bare form"
- Bare ref against a matrix upstream → "use the explicit per-row selector"

### Parser hardening (review-driven)

- `parallel.matrix: [{}]`, `shard: []`, and `shard: [apac, apac]`
  now reject at parse time. Each shape used to slip past
  validation and produce a row that violated the routing
  invariants (empty-key row from a matrix-declared job,
  duplicate canonical keys overwriting each other in the
  lookup table). The matrix-declared invariant the
  substitution layer relies on is now enforced loud at apply.
- Per-entry, post-flatten, and per-dimension checks layered so
  a malformed matrix is rejected at the closest point to the
  YAML cause.

### Scheduler / dispatch

- `groupNeedsOutputs` routes by `matrix_key`: empty string →
  bare-ref `NeedsOutputs` table; non-empty → selector-ref
  `MatrixNeedsOutputs` table keyed by canonical k=v form.
  Duplicate canonical keys within one upstream refuse loud
  (defence in depth — parser already prevents the data shape).
- `BuildAssignment` threads both tables + `MatrixDimNames` (the
  lex-sorted dim names per matrix upstream) into the
  substitution layer so the 1-dim shortcut can canonicalize
  against the declared dim. Heuristic auto-mask + opt-in mask
  walk matrix outputs too so selector-uncertainty doesn't leak
  unmasked values.

### Tests

- Unit: 7 new `TestSubstituteNeedsRefs_Matrix*` cases in
  refs_test.go covering all selector shapes and error
  classifications.
- Store/parser: empty entry, empty dim, duplicate value
  rejections.
- Scheduler: duplicate canonical key guard.
- E2E: `TestE2E_MatrixSelectorResolvesPerRow` drives the full
  path through ApplyProject → matrix expansion → CompleteJob
  per row → BuildAssignment → resolved env.

### Out of scope (separate follow-ups if demand surfaces)

- Aggregation across matrix rows
  (`${{ needs.X.outputs.next[*] }}`).
- Reduce expressions piped through `join(",")` or similar.

## v0.15.3 — 2026-06-10

Opt-in masking on job outputs (issue #22). An upstream job can
now flag a declared output as sensitive so the resolved value is
added to the downstream job's LogMasks regardless of the
8+-char heuristic the scheduler applies to unmarked outputs.
The agent's 4-char floor still applies; opt-in is a log-scrubbing
contract only — no UI surface changes in this release.

### YAML

Two forms for `outputs:` entries; the short form is unchanged:

```yaml
outputs:
  next: NEXT                  # short form — same as v0.11.0
  release-token:               # object form — opt-in masking
    env: RELEASE_TOKEN
    masked: true
```

Object-form keys are validated strictly. A typo (`mask:` missing
`e`, or `env_var:` instead of `env:`) fails parse with an
"unknown key" error rather than silently landing as
`masked=false`.

### Honest scope

- Bypasses the SCHEDULER's 8-char auto-mask heuristic for the
  flagged value at dispatch.
- Inherits the AGENT's 4-char floor in `runner.go:applyMasks` —
  values shorter than 4 chars are not scrubbed in log streams
  either way. `secrets:` hits the same floor when echoed; the
  recommendation for short-and-sensitive values is to NOT
  treat them as build outputs at all.
- Substitution scope: `env:` / `variables:` / plugin `with:`.
  Raw `script:` lines are not pre-substituted (shell resolves
  `${VAR}` at runtime from the env we ship), so masked values
  don't leak via script body verbatim — they only land in env
  exported into the container, which the agent log replacer
  scrubs.
- The persisted output value still propagates verbatim to
  downstream `${{ needs.X.outputs.Y }}` substitutions.

### Tests

- `TestParse_JobOutputs_ObjectFormCarriesMaskedFlag` — schema
  accepts both forms; `OutputMasks` populated for the object
  form.
- `TestParse_JobOutputs_ObjectFormRejectsUnknownKeys` — three
  typos (`mask:`, `env_var:`, `secret:`) fail loud with
  "unknown key" errors.
- `TestBuildAssignment_MasksOptInOutputsBypassesEightCharHeuristic`
  — opt-in value (6-char) bypasses the heuristic; non-masked
  6-char value is correctly skipped.

## v0.15.2 — 2026-06-10

Logs of a previous attempt would surface in the UI of a rerun job:
`RerunJob`, `ReclaimJobForRetry` (reaper-driven retry) and
`UnassignJob` (scheduler dispatch rollback) all reset rows back
to `queued`, but none cleared `logs_archive_uri` /
`logs_archived_at`. Once `log_lines` were deleted by the same
reset, the read path's cold-archive fallback in
`reads.go:GetRunDetail` consulted the stale URI and served the
prior attempt's archived logs to the UI.

### Fix

- `RerunJob`, `ReclaimJobForRetry`, `UnassignJob` UPDATE lists
  now include `logs_archive_uri = NULL` and
  `logs_archived_at = NULL`. Mirrors the same defensive-clear
  pattern the v0.15.1 round 3 review applied to
  `cancel_requested_at`.
- New test `TestRerunJob_ClearsLogArchivePointers` locks in the
  central case (a previously-archived row reruns; reads must
  fall back to live `log_lines` until the archiver runs again).
- Build green across `server/...`, `agent/...`, `cli/...`,
  `proto/...`, `plugins/slack/...`.

## v0.15.1 — 2026-06-09

Cancel job/run survives Revoke→Register churn: persists the cancel
intent in the DB so it lands via Register-replay or reaper-
finalisation even when the gRPC dispatch hits an empty
`latestByAg` window. Closes the operator-visible bug where
clicking Cancel on a running job returned `503 could not deliver
cancel to the agent: grpcsrv: no active session for agent` while
both agents showed `online` in the dashboard.

### What changed

- New column `job_runs.cancel_requested_at TIMESTAMPTZ` + partial
  index pinned to (agent_id, status='running', cancel_requested_at
  NOT NULL). Migration 00043, forward-only.
- `CancelJobRun` and `CancelRun` stamp `cancel_requested_at` in
  the same tx that returns the dispatch target. The stamp survives
  even if the subsequent gRPC dispatch fails because of a session
  recycle (Revoke→Register race during a pod restart).
- New `Register` handler step (`agent_service.Register`): after
  `CreateSession`, the server queries `ListPendingCancelsForAgent`
  and enqueues a `CancelJob` frame onto `sess.out` for each
  pending row. The agent's brand-new Connect stream drains the
  cancels as if they had arrived through the normal handler path.
  Zero proto change; the existing `CancelJob` semantics serve both
  paths.
- New reaper Phase 0 (`ReclaimPendingCancelsForOfflineAgent`)
  runs before the existing `ReclaimStaleJobs`. Finalises pending
  cancels as `canceled` (with cascade into stage/run completion)
  when the owning agent is offline OR `last_seen_at` is past the
  grace window OR `last_seen_at` is NULL — the same liveness
  signal the reaper main path uses.
- Handler contract change: a Dispatch failure for a running job
  now returns `202 status="canceling" signaled=false` instead of
  `503 dispatch_failed`. The intent is persisted, the operator's
  click is not wasted, and `canceling` is the honest intermediate
  state until the agent or reaper finalises. The
  no-agent-yet edge stays at `503` (intent can't be persisted
  without an agent_id).
- Audit entries gain a `deferred` field alongside `signaled` so
  forensic queries can tell "landed via gRPC this turn" from
  "deferred to replay/reaper". The two fields are kept in sync
  with the response envelope so the audit trail matches what the
  operator saw.

### Defenses against state drift

- `ListRunningJobsForAgent` (used by the register-fence reclaim)
  now excludes rows with `cancel_requested_at IS NOT NULL` — those
  belong to the replay path, not the requeue path. Without the
  guard, a register-fence would drop the cancel intent back to
  `queued` (agent_id NULL) and the cancel would be invisible to
  every subsequent path.
- `RerunJob`, `UnassignJob` and `ReclaimJobForRetry` all clear
  `cancel_requested_at = NULL` when they reset a row to `queued`.
  A rerun-click on a previously-canceled row produces a fresh
  attempt the next Register can't mistake for the prior cancel.

### Tests

- `TestCancelJob_DispatchFailureDefersToReplayPath` — the rewrite
  of the 503 test; asserts 202 canceling + `cancel_requested_at`
  stamped.
- `TestReclaimPendingCancelsForOfflineAgent_FinalisesWhenAgentGone`
  / `_SkipsOnlineAgent` / `_RespectsGrace` /
  `_FinalisesStaleHeartbeatOnline` / `_CascadesToStageAndRun` —
  Phase 0 sweep paths.
- `TestListPendingCancelsForAgent_ReturnsOnlyOwnedAndPending` —
  the replay query is scoped to one agent.
- `TestReclaimAgentJobs_SkipsPendingCancels` — register-fence
  doesn't steal cancels from the replay path.
- `TestRerunJob_ClearsCancelRequestedAt` — rerun produces a fresh
  attempt without inheriting the prior cancel intent.

## v0.15.0 — 2026-06-09

JVM plugin family converges on a single image per tool with
runtime JDK selection. Pre-v0.15 each JVM plugin (`gradle`,
`maven`) shipped pinned to JDK 21 — a project on JDK 11 had no
plugin variant to point at, with the maven Dockerfile's own
comment admitting the workaround was "override via `image:` on
the step". This release closes that gap via a shared base image
and a per-step `jdk:` input.

### Convention

- New shared base image `ghcr.io/klinux/gocdnext-plugin-jdk-base:v1`
  ships Temurin **11, 17, 21, 25** at `/opt/java/jdk-N/` plus a
  `select-jdk.sh` helper. JVM plugins `FROM` it and `source` the
  helper from their entrypoint, so the operator's `jdk:` input
  (mapped to `PLUGIN_JDK`) sets `JAVA_HOME` + `PATH` before any
  JVM tool is spawned. Typos fail loud (exit 2) — `jdk: "211"`
  doesn't silently fall through to the default.
- `gradle` and `maven` honour `jdk: "11"|"17"|"21"|"25"`,
  default **"21"** (zero-config compat with every pre-v0.15
  pipeline). Card-style pipelines on JDK 21 keep their YAML
  unchanged; legacy apps on JDK 11/17 add one input line.

### Why single image + input vs. per-JDK tags

- **Layer cache at the K8s node**: a node running both a gradle
  job (JDK 21) and a maven job (JDK 11) pulls the JDK layers
  ONCE because both plugin images share the same `jdk-base`
  parent. Per-JDK tags would force a separate pull per variant.
- **Operator UX**: `uses: ...@v1` stays stable across plugin
  bumps; `jdk:` varies per pipeline. With per-JDK tags, every
  plugin bump means rewriting `uses:` across every pipeline.
- **Convention**: future JVM plugins (sbt, ant, kotlin-cli)
  inherit `jdk-base` and gain the same selector for free.

### Implementation

- `plugins/jdk-base/Dockerfile` — multi-stage from
  `eclipse-temurin:{11,17,21,25}-jdk` into `debian:bookworm-slim`.
  ~880 MB image, default `JAVA_HOME=/opt/java/jdk-21`.
- `plugins/jdk-base/select-jdk.sh` — sourceable helper. Strips
  any prior `/opt/java/jdk-N/bin` from `PATH` before prepending
  the new one, so re-sourcing doesn't accrete duplicates.
- `plugins/gradle/Dockerfile` and `plugins/maven/Dockerfile` —
  `FROM ${BASE_IMAGE}` (default `gocdnext-plugin-jdk-base:v1`,
  overridden by the workflow to pin against the exact base
  built in the same workflow run). Gradle CLI fallback
  (8.10) pinned by SHA-256; Maven CLI (3.9.9) pinned by
  SHA-512, pulled from `archive.apache.org/dist` (NOT
  `dlcdn`, which rotates older 3.9.x releases out as new
  ones land — 2026-06 only carries 3.9.16).
- `.github/workflows/plugins.yml` — new `base` job builds
  `jdk-base` BEFORE the consumer matrix and emits its tag as a
  job output. Consumer matrix derives `BASE_IMAGE` per step with
  PR-first precedence to avoid `FROM`-ing an image that wasn't
  pushed: `PR → :v1`, then `ref-from-base → main push that
  rebuilt base → :main → :v1`.

### Accepted risk

A PR that simultaneously modifies `jdk-base` and a consumer
(`gradle`/`maven`) tests the consumer against the LAST RELEASED
base (`:v1`), not the PR's base. CI on `main` then exercises
the real combination. Tracked in [issue TBD]
(`workflow: integrate jdk-base + consumer in one PR via
PR-scoped registry push`).

### Operator-visible

- Pipelines on JDK 21 (the default): zero YAML change.
- Pipelines on JDK 11/17/25 add `jdk: "<version>"` under
  `with:`:

  ```yaml
  uses: ghcr.io/klinux/gocdnext-plugin-gradle@v1
  with:
    command: test
    jdk: "11"
  ```

## v0.14.11 — 2026-06-09

Cache fetch anchor: isolated-mode templated-cache fetch now untars
at the task's working directory, matching the post-job store
anchor. Pre-fix, fetch untarred at the PVC mount root while store
tarred from workDir, so any job with a `target_dir:` (the implicit
project material uses `src/<hash>/`) restored `.gradle-home/...`
to `<mountPath>/.gradle-home/` while the task expected
`<workDir>/.gradle-home/`. Cache HIT logs were honest — the bytes
arrived — but the task never saw them. Exposed by the Card
pipeline: a 925 MB Gradle cache restored cleanly and the build
re-downloaded every plugin from scratch.

### Fix

- `agent/internal/runner/cache_isolated.go`: templated-cache fetch
  now passes `workDir` (the task CWD) to `streamCacheIntoPod`
  instead of `mountPath`. Same anchor as `postjob.go`'s
  `cfg.PodWorkDir`, so the tarball round-trips: store tars from
  workDir → fetch untars at workDir → paths declared by the
  operator (`.gradle-home/caches`, `node_modules`, `.cargo/registry`)
  end up exactly where the next run's task looks for them.
- Literal-key fetch (init-container `prep` path) was already
  correct (`scriptWorkDir`) — only the templated path was wrong.

### Affected configurations

- Any job that combines `cache:` with templated keys (`{{ hash
  "..." }}`) AND has a checkout writing to a subdirectory (the
  default for implicit project materials). Pure-key caches on
  bare `/workspace` checkouts were unaffected.

## v0.14.10 — 2026-06-09

Isolated-mode DinD: swap default Docker transport from TCP-on-
localhost to a shared Unix domain socket. Material follow-up to
v0.14.9 (testcontainers env-var bridge): even with the bridge,
testcontainers calls dockerd via `DOCKER_HOST`, and the TCP
transport carries IP stack overhead + Nagle delays + retransmit
pathologies that AF_UNIX sockets simply don't. Material in
Kafka/integration testcontainers workloads where the variance —
not just the mean — matters; the same race the Card pipeline's
`BusinessCancelConsumerIntegrationTest` exposes lives in that
variance budget.

### Implementation

- New `dind-socket` emptyDir volume on isolated pods that declare
  `docker: true`. tmpfs-backed (`Medium: Memory`) since sockets
  are file-system entries but the bytes through them are kernel
  buffers — disk-backed emptyDir would be a tax for nothing.
- DinD sidecar mounts the volume at `/run/dind` and gains a third
  `--host` arg: `--host=unix:///run/dind/docker.sock`. The TCP
  listener on `:2375` and the internal `unix:///var/run/docker.sock`
  stay — operators who set `DOCKER_HOST=tcp://localhost:2375`
  explicitly continue to work; DinD's own `docker` CLI inside the
  sidecar still has its private socket.
- DinD container gains a `lifecycle.postStart` hook that polls for
  the socket to appear (~1-3s after dockerd binds) and `chmod 666`
  it. Default mode is `0660 root:docker`; without loosening it the
  task container (most plugin images run as user 1000 — `gradle`,
  `node`, `python` etc.) would hit EPERM on connect. The trust
  boundary here is the pod, not the socket layer (existing TCP
  path had no auth either), so 666 is appropriate.
- Task container mounts the same volume at `/run/dind` and its
  `DOCKER_HOST` env (set by the engine) points at
  `unix:///run/dind/docker.sock`. Testcontainers' default resolver
  picks this up; no operator config needed.

### Architecture

- `dindHostIsolated = "unix://" + dindSharedSocketPath` is the
  ISOLATED-mode constant. Shared mode (`ReadWriteMany`,
  pre-v0.5.0 default) keeps the old `dindHost = "tcp://localhost:2375"`
  constant — operators on shared mode have working DinD via TCP
  and the cost/benefit of touching that path doesn't justify the
  regression risk. The two modes can carry different defaults.
- `buildIsolatedVolumes(workspace, assignment, spec)` materialises
  the volume list with the socket volume conditionally appended.
  Keeps the assembly inside the engine package, parallel to
  `buildIsolatedInitContainers`.

### Tests

- `TestBuildIsolatedJobPodSpec_DockerSocketShared` — asserts the
  full plumbing: tmpfs volume present, DinD `--host=unix://…`
  arg, DinD mount at `/run/dind`, postStart `chmod 666` hook,
  task `DOCKER_HOST=unix://…`, task mount, AND TCP listener
  preserved.
- `TestBuildIsolatedJobPodSpec_NoDockerNoSocketVolume` —
  `docker:false` pods stay minimal; no volume, no DinD, no extra
  mounts.

### Operator impact

None. The plugin images (gradle/node/python/etc.) read
`DOCKER_HOST` from env; the engine sets it to the socket path
automatically when `docker: true`. Testcontainers reads the same
env var. Operators who customised `DOCKER_HOST` in their
profile env get their explicit value (engine env append, not
override).

## v0.14.9 — 2026-06-09

Gradle plugin only. Cures the `TESTCONTAINERS_*` env vars not
reaching test forks under DinD — observed live on the Card
pipeline where `BusinessCancelConsumerIntegrationTest` was flaky
in gocdnext but stable on GoCD with the same code.

### Feature — TESTCONTAINERS_* env → JAVA_TOOL_OPTIONS bridge

Operators set `TESTCONTAINERS_RYUK_DISABLED=true` and
`TESTCONTAINERS_REUSE_ENABLE=true` on the runner profile so every
job inherits the testcontainers tuning. Those env vars reach the
Gradle LAUNCHER JVM correctly, but Gradle forks separate JVMs to
actually run tests (`test.maxParallelForks=3` is the common case),
and **forks don't inherit env vars from the launcher** — they only
see what `JAVA_TOOL_OPTIONS` carries OR what the project's
`build.gradle` explicitly declares via `systemProperty`.

GoCD's `docker_test` Makefile sidesteps this with REUSE + RYUK
already-active inside its host-mounted docker.sock environment;
gocdnext's DinD timing is tighter and exposes the race the test
has anyway. Operators don't think to add `systemProperty
'testcontainers.ryuk.disabled', 'true'` in build.gradle because
the env var "is already set on the profile" — that's the
muddiness this bridge clears.

After: the plugin entrypoint walks env vars at startup and
translates anything matching `TESTCONTAINERS_*` into the
equivalent `-Dtestcontainers.<lowercased>` system property,
appending it to `JAVA_TOOL_OPTIONS`. JVM bootstrap honours
`JAVA_TOOL_OPTIONS` at process startup — launcher, Gradle daemon,
Kotlin compiler daemon, and every test fork all see the
properties without any build.gradle change.

Examples:

- `TESTCONTAINERS_RYUK_DISABLED=true` → `-Dtestcontainers.ryuk.disabled=true`
- `TESTCONTAINERS_REUSE_ENABLE=true` → `-Dtestcontainers.reuse.enable=true`
- `TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE=…` → `-Dtestcontainers.docker.socket.override=…`

### Scope

- Only `TESTCONTAINERS_*` env vars. Auto-promoting arbitrary env
  vars to `-D` flags would leak secrets (NEXUS_PASSWORD,
  GITHUB_USER_TOKEN, etc.) into `ps auxww` output.
- Empty-valued env vars are skipped.
- Existing `JAVA_TOOL_OPTIONS` from the operator (custom
  truststore, locale, etc.) is preserved; bridge args append at
  the end.

### Action for operators

For Card and similar Kotlin/Gradle test pipelines that already
have `TESTCONTAINERS_*` env vars on their gocdnext runner profile
(or runner-profile env block), nothing to change. Next push will
have the env vars reach the forks via JAVA_TOOL_OPTIONS, and the
flaky `Iterable should not be empty` Kafka integration tests will
land in the "stable" timing window where the GoCD pipeline already
lived.

The flaky test pattern itself (assume-immediate-arrival on
`consume()` poll) is still a race that Card team should fix with
Awaitility — gocdnext just stops exposing it as frequently.

## v0.14.8 — 2026-06-09

Two operator-visible noise fixes observed in v0.14.7 production runs:

### Fix — Cache probe no longer fakes failure on cold start

`agent/internal/rpc/cache.go::probeCachePaths` execs a shell
script inside the housekeeper to list which declared cache paths
actually exist post-task. The script's exit status was implicitly
the LAST `[ -e "$p" ]` test's status — when NONE of the declared
paths existed (cache-miss-first-run scenario: operator added a
`cache:` block, Gradle/pnpm hasn't populated `.gradle-home/` or
`node_modules/` yet), every test returned 1 and the script exited
1. The caller then wrapped that as:

```
cache "gradle-XYZ": store failed (probe paths: …: command terminated with exit code 1)
```

Alarming noise for what is functionally "nothing to tar, store
empty cache row". After the fix, the script ends with `exit 0` —
stdout carries the (possibly empty) list, exit reflects "probe
ran cleanly", and the caller routes via the existing empty-list
branch (`storeEmptyCacheBlob`) without a fake error.

`cd "$1" || exit 1` at the start is preserved: an unreachable
workDir (typo, race with workspace cleanup) is a real failure
that should keep its non-zero exit so the caller surfaces it.

### Fix — Optional artifact zero-match no longer says "failed"

When a declared OPTIONAL artifact path (Card's Jacoco coverage
XML, screenshots a test didn't take) glob-resolved to zero files,
`PostJob` emitted:

```
optional artifact upload failed (continuing): artifact path "build/reports/jacoco/coverage/*.xml" matched zero files in workspace
```

The word **failed** for an OPTIONAL declaration ("if it's not
there, no problem") scared operators reading the log. The
underlying flow was correct (the error was swallowed, the job
continued), but the wording made every operator pause to verify.

After: the optional branch distinguishes `*podfs.PathsMissingError`
from real transport failures via `errors.As`. The former routes to
a NEUTRAL stdout line — `optional artifact: no files matched <glob>`.
Real transport failures (agent disconnected mid-upload, network
glitch, RPC error) keep the alarming wording because they ARE
something the operator might want to know.

The required path is unchanged — required zero-match still fails
the job loud (v0.14.6 HIGH-3 fix preserved).

### Architecture — `ArtifactPathsMissingError` moves to `podfs`

To let `runner.PostJob` type-check via `errors.As` without
creating an import cycle (`runner` → `rpc` → `runner` would
break), the error type relocated from `agent/internal/rpc` to
`agent/internal/podfs` as `PathsMissingError`. The legacy
`rpc.ArtifactPathsMissingError` survives as a type alias for
backward compat with any external consumers; the alias is a
v0.15 follow-up to clean up.

### Tests

- `TestCacheProbeScript_AllPathsMissingExitsZero` runs the real
  shell script against a tmpdir with NO matching files and
  asserts exit 0 + empty stdout (the regression that produced
  the alarming log was exit 1).
- `TestCacheProbeScript_SomePathsExistEmitsOnlyThose` covers the
  happy path: only existing paths in stdout.
- `TestCacheProbeScript_LeadingDashDefanged` ensures the
  `case "$p" in -*) p="./$p" ;;` defang still works post-fix.
- `TestCacheProbeScript_BadWorkDirFailsLoud` confirms an
  unreachable workDir still exits non-zero — the fix narrowed
  the "always exit 0" only to the loop, not the prelude.
- `TestPostJob_OptionalZeroMatchNeutralWording` asserts the
  log goes to stdout with "no files matched" wording and no
  "failed" anywhere.
- `TestPostJob_OptionalRealFailureStaysAlarming` asserts a
  real transport failure on the optional path keeps the
  alarming "failed (continuing)" wording.

## v0.14.7 — 2026-06-09

Closes [#18](https://github.com/klinux/gocdnext/issues/18). The
run detail page no longer hides the START of long jobs.

### Feature — head + tail log render

Before v0.14.7, the run detail page's log fetch returned only the
TAIL (last 200 lines by default, capped at 2000). A 23k-line
build — Card's `check` job, for example — showed only lines
~22,800 → 23,000. Everything before (Gradle daemon startup,
Nexus dependency resolution, JDK toolchain selection,
`--enable-native-access` warnings, classpath assembly) was
invisible from the UI; `kubectl logs` was the operator's only
recourse for diagnosing dependency-resolution failures or
toolchain issues.

After: the API accepts `?head=N` alongside the existing `?logs=N`
(tail). Both capped at 2000. The response carries `logs_head`,
`logs` (the tail), and `logs_omitted` per job. The UI renders the
head section, a `· · · X lines omitted · · ·` divider, then the
tail — so a 23k-line build now shows the operator the first 500
lines AND the last 200, with the verbose middle elided.

Defaults: UI requests `?logs=200&head=500` by default — operator
gets the startup phase (where dep / toolchain errors live) plus
the tail (where the failure stack lives), without changing the
URL.

### Implementation

- New SQL: `HeadLogLinesByJob` (first N by seq) and
  `CountLogLinesByJob` (total line count for the divider).
- New store API: `Store.GetRunDetailWithLogs(LogWindow{Tail, Head,
  Since})`. Legacy `GetRunDetail(_, logsPerJob, since)` kept and
  delegates — the three pre-existing call sites (checks reporter,
  test_results handler, default run detail when no head requested)
  stay on the legacy signature.
- Archive-aware: cold-archived jobs read both head AND tail from
  the artifact archive via the existing `LogArchiveSource`. New
  `archivedHead` helper mirrors `archivedTail`'s shape and returns
  `(lines, total)` so the omitted count comes off a single
  archive read.
- Cursor-driven polling (the SSE companion path) skips the head
  fetch — the head doesn't move, no point re-shipping it on every
  tick. Cursor mode keeps the existing delta semantics.
- Dedupe when head + tail overlap: short jobs whose total fits in
  head + tail get the head trimmed against tail's seq set so the
  operator sees each line exactly once, with `logs_omitted = 0`.

### Tests

- `TestGetRunDetailWithLogs_HeadAndTailRendersStartAndEnd` —
  100-line job, head=5, tail=5 → 90 omitted, head=[1..5],
  tail=[96..100].
- `TestGetRunDetailWithLogs_HeadTailOverlapDedupes` — 5-line job,
  head=10, tail=10 → head empty after dedupe, tail=5, omitted=0.
- `TestGetRunDetailWithLogs_CursorSkipsHead` — cursor-driven fetch
  skips the head + omitted entirely.

## v0.14.6 — 2026-06-09

Closes [#16](https://github.com/klinux/gocdnext/issues/16) and
[#17](https://github.com/klinux/gocdnext/issues/17). Two related
gaps in isolated workspace mode that quietly broke real Gradle /
Maven / pytest pipelines.

### Feature — artifact upload expands globs (closes #16)

Before v0.14.6, declaring an artifact path with glob characters in
isolated mode silently lost the artefact. The agent invoked
`tar -czf - -- <declared-path>` via `PodExecutor.Exec` — no shell,
no glob expansion. tar received the literal string
`dist/*.tar.gz`, found no file by that name, errored, and the run
either failed (required path) or silently dropped the upload
(optional path — exactly the Card project's Jacoco coverage
scenario).

After: `UploadFromPod` enumerates the workspace once via `find -type f`
(through the new `agent/internal/podfs` helper) and runs each
declared pattern through `doublestar.PathMatch`. Each declared
path's resolved file list flows into a single `tar` invocation as
separate operands — operator-typed `dist/*.tar.gz` becomes
`tar -czf - -C <workDir> -- dist/a.tar.gz dist/b.tar.gz`, one
archive per declared path matching the operator's mental model.

Literal paths (no glob characters) short-circuit the `find` round-
trip. Zero-match globs skip the ticket request entirely — caller's
required/optional logic decides what to do.

### Feature — cache key templates resolve in isolated mode (closes #17)

Before v0.14.6, cache keys carrying `{{ hash "..." }}` tokens were
skipped in isolated mode with a warn line telling the operator to
switch back to `ReadWriteMany`. The agent host has no workspace
files to hash; prep init container has the files but no gRPC
session to call `RequestCacheGet`. The first cut of the design
considered shipping a new HTTP endpoint + job-scoped JWT + DNS /
NetworkPolicy plumbing to give prep that capability. The actual
fix turned out much smaller.

After: the engine appends a second init container (`cache-fetch`,
alpine image, ~10m CPU / 16Mi mem) when the assignment declares
any templated cache entry. It runs AFTER prep so the workspace is
materialised, and waits on a marker file (`/workspace/.gocdnext/cache-done`)
the agent touches. While it waits, the agent — which already has
the gRPC session and the K8s exec capability — orchestrates:

1. `find /workspace -type f` via exec into `cache-fetch`.
2. Compute hashes via `cat` + sha256 (new `podHashResolver`,
   mirroring `workspaceHashResolver` from shared mode for
   determinism: sorted match list, per-file
   `relPath + "\n" + content + "\n"`, 12-hex output).
3. `tpl.Expand(podHashResolver)` rewrites the key in place.
4. `RequestCacheGet(resolved_key)` via the existing gRPC session.
5. On hit: HTTP GET the signed URL on the agent host, stream the
   body via exec stdin to `tar -xzf - -C <workDir>` inside
   `cache-fetch`. sha256 verified on the fly.
6. Touch the marker — `cache-fetch` exits, K8s starts the main
   containers, task runs with caches in place.

Best-effort throughout: any failure (exec, RPC, sha mismatch)
logs and continues with the marker still touched, so the task
isn't stranded waiting for an init container that never exits.
Same posture as shared mode's cache path — caches are
acceleration, not correctness.

### Architecture — new `agent/internal/podfs` helper package

Lifted `ListFiles`, `MatchGlobs`, `MatchSingleGlob`, `CappedBuffer`,
and `HasGlobChars` out of `agent/internal/runner` into a shared
package so the artifact uploader (in `agent/internal/rpc`) and the
test_reports collector (in `agent/internal/runner`) can both reach
them without creating circular imports.

### Tests

- `cachekey_pod_resolver_test.go`: 5 tests covering determinism
  across listing order, content sensitivity, zero-match fail-loud,
  `**` recursion, and listing reuse across multiple `hash(...)`
  tokens in the same template.
- `uploader_test.go`: 3 new tests — glob expansion before tar,
  literal-path fast-path skipping `find`, zero-match skipping the
  ticket request.
- `prep_test.go`: updated `TestPrep_SilentOnTemplatedKey` to
  assert the OLD warning is gone (agent handles it now).

### Compatibility

Shared-mode (`ReadWriteMany`) behaviour unchanged: `expandCacheKeys`
still walks the host filesystem via `workspaceHashResolver` and the
artifact uploader's `Upload` method still uses `TarGzPath` against
the agent's local workspace. Only the isolated paths gained the
new resolver / glob expansion.

### Honesty guarantees — review-driven

Four windows from the first cut, closed before the tag landed:

1. **Marker path no longer desyncs with target_dir.** The init
   container's wait loop and the agent's touch now both go through
   `engine.CacheFetchMarkerPath(mountPath)`. Pre-fix the agent
   computed the marker from `scriptWorkDir` (which dives into
   `target_dir`) while the init container hardcoded `/workspace/…`
   — a job declaring `target_dir: src` with a templated cache
   would have the agent touch `/workspace/src/.gocdnext/cache-done`
   and the init container would block on
   `/workspace/.gocdnext/cache-done` until the job-level timeout.
   Marker lives at the PVC root, not at scriptWorkDir — caches are
   workspace-global, only the hash resolver's enumeration root is
   `target_dir`-aware.
2. **Shell injection on marker touch closed.** Previous shape did
   `sh -c "mkdir -p $(dirname " + marker + ") && touch " + marker"` —
   operator-controlled `mountPath` was string-pasted into a shell
   script. Replaced with two argv-form execs (`mkdir -p <dir>` +
   `touch <file>`), no shell, no metacharacter interpretation,
   paths with spaces work. The init container's wait shell was
   tightened the same way (marker arrives via `$1`, properly
   quoted, instead of string-pasted).
3. **Required artifact with zero-match no longer passes silently.**
   `UploadFromPod` previously returned `(nil, nil)` when every
   declared path resolved to zero files. PostJob's required path
   then succeeded with NO artefact — a regression vs the pre-glob
   shape where a missing literal triggered `os.Stat` errors and
   failed the job. After: typed `*ArtifactPathsMissingError`
   carries the missing patterns; PostJob's required branch bubbles
   it (job fails loud), optional branch swallows it (matches the
   acceleration posture). Tests cover both the full-zero-match
   and partial-zero-match scenarios.
4. **`podfs.ListFiles` fails loud on listing truncation.**
   `CappedBuffer` now exposes `Truncated()` and `ListFiles`
   surfaces a typed error when `find`'s output exceeds the 16 MiB
   cap. Critical for cache-key hashing: silently consuming a
   partial listing would compute a key over an incomplete file
   set and successfully restore the WRONG content from cache next
   run. Better a hard error here than corruption downstream.

Regression coverage:
- `TestCappedBuffer_TruncationFlag`,
  `TestListFiles_OverflowReturnsError`.
- `TestTouchMarker_UsesArgvFormNotShellConcat`,
  `TestTouchMarker_PathDerivesFromMountPathNotWorkDir`.
- `TestUploadFromPod_ZeroMatchesErrorsLoud`,
  `TestUploadFromPod_PartialMatchStillBubblesErrorForMissing`.

## v0.14.5 — 2026-06-09

Closes [#14](https://github.com/klinux/gocdnext/issues/14): the per-
job Cancel button no longer tears down the whole run.

### Feature — job-scoped cancel

New `POST /api/v1/job_runs/{id}/cancel` cancels exactly one
job_run, leaving siblings (and the run itself) untouched. Behaviour
by current status:

- **`queued`** → flipped to `canceled` directly in the same tx. If
  this was the last unfinished job in the stage / run, the existing
  `cascadeAfterJobCompletion` helper promotes the stage and run as
  it would on any normal completion. A `pg_notify` then wakes the
  scheduler so downstream jobs that referenced this one in `needs:`
  re-evaluate: `needsSatisfied` already treats `canceled` as
  `UpstreamTerminal=true` → the dependents get failed via
  `failJobNeedsUnmet`, same path that has existed since the
  approval rejection cascade. No new scheduler code.
- **`running`** → the row stays `running` in the DB; a single
  `CancelJob` gRPC frame is pushed to the owning agent. The
  agent's runner ctx cancels (v0.14.2 wiring), the container
  terminates, and the resulting `JobResult` finalises the row
  through the usual `CompleteJob` cascade. Audit-trail honest:
  `finished_at` reflects when the container actually stopped.
- **terminal (`success` / `failed` / `canceled`)** → `409` (HTTP).
- **unknown id** → `404`.

The response body returns `{ job_run_id, run_id, job_name, status,
signaled }` — `signaled=true` when an agent received the gRPC
frame, `false` when the cancel was a DB-only (queued) flip.

### UI — disambiguation

The per-job dropdown gained two destructive items:

- **Cancel job** — calls the new job-scoped endpoint. Use this for
  "stop just this one and let the others keep running."
- **Cancel whole run** — calls the run-scoped endpoint (the old
  behaviour). Use this when you actually want to tear everything
  down.

The toast on success now also tells the operator whether the
cancel was signaled to an agent (running case) or applied as a
DB-only flip (queued case).

### Tests

- `TestCancelJob_QueuedFlipsAndCascades` — queued path + cascade
  to terminal when it's the only job in the stage.
- `TestCancelJob_RunningPushesCancelJobFrame` — running path:
  exactly one CancelJob frame dispatched, DB stays `running`,
  parent run stays non-terminal.
- `TestCancelJob_NotFound` / `TestCancelJob_AlreadyTerminal` —
  404 / 409 mapping.

### New audit action

`AuditActionJobCancel = "job.cancel"`. Distinct from the existing
`AuditActionRunCancel`; the audit log now distinguishes per-job
from per-run cancellations.

### Honesty guarantees — review-driven

Two race / semantic windows from the first cut, closed before tag:

1. **Dispatch failure no longer reports success.** When the cancel
   target is a running job, the cancel only takes effect after the
   `CancelJob` gRPC frame lands on the agent's session. If the
   dispatch errors (agent disconnected, session busy, dispatcher
   not wired), the row is still `running` and the container is still
   burning. Previously the handler returned `202 status=canceled
   signaled=false` regardless — a lie. Now: `503 status=dispatch_failed`
   with the operator-facing reason in the response body. The audit
   event is still emitted (the attempt is part of the trail) but
   with `signaled=false`, distinguishing "tried, didn't land" from
   "landed, cancel pending agent ack". Same envelope for the
   running-but-agent_id-not-yet-set transient (no one to push to).

2. **Race between cancel and dispatch can no longer flip 409.**
   `GetJobRunForCancel` now uses `SELECT … FOR UPDATE`, serialising
   against the scheduler's `AssignJob` for the targeted row. If the
   scheduler claims the row between our `SELECT` and our `UPDATE`,
   our `SELECT FOR UPDATE` blocks until the scheduler commits; we
   then read the post-commit state (`running`) and route through
   the dispatch path instead of returning the misleading
   `409 already terminal`. Symmetric: if cancel acquires the lock
   first, the scheduler's `UPDATE WHERE status='queued'` blocks
   until our commit and then misses its predicate (status is now
   `canceled`), so nothing dispatches.

Both regressions are covered by tests
(`TestCancelJob_DispatchFailureReturns503`,
`TestCancelJob_RunningWithNoAgentReturns503`).

## v0.14.4 — 2026-06-09

Closes [#15](https://github.com/klinux/gocdnext/issues/15) and the
pre-existing `**` glob gap operators hit on Gradle/Maven layouts.

### Feature — test_reports parity in isolated workspace mode

Before this release, jobs running under
`agent.workspace.accessMode: ReadWriteOnce` (isolated mode, the
default since v0.5.0) emitted a warn line saying JUnit collection
was unsupported and the Tests tab would stay empty. The agent
couldn't walk the pod's ephemeral PVC from outside, so
`test_reports:` globs were silently dropped.

After v0.14.4, isolated mode collects test reports via the same
`PodExecutor.Exec` plumbing the outputs and artifact paths already
use:

1. `find <workDir> -type f` once inside the housekeeper sidecar.
2. Agent-side glob match against each declared YAML pattern.
3. `cat -- <path>` per match → bytes flow back through the SPDY
   stream and into the existing JUnit decoder.
4. Aggregated `TestResultBatch` ships through the same gRPC stream
   shared mode uses — UI's Tests tab renders identically.

Reports are scanned on both success and non-zero-exit paths,
matching shared mode (the Tests tab carries its highest signal
exactly when a build fails).

### Fix — `**` recursive glob now works in BOTH modes

`expandGlobs` previously used `filepath.Glob`, which treats `*` as
"any chars except path separator" — `**/build/test-results/test/*.xml`
silently matched zero files. The replacement
`doublestar.FilepathGlob(..., WithFilesOnly())` understands `**`
as "any number of path segments," lining up with the Gradle / Maven
/ pytest convention every CI tool already supports. Shared-mode
operators who configured `test_reports: ["**/…"]` and saw an empty
Tests tab will now see the reports they expected.

### New dependency

`github.com/bmatcuk/doublestar/v4` (agent only). Stdlib
`filepath.Glob` provides no `**` semantics and no plan to add it;
the canonical Go implementation is small, MIT, and used widely
across the ecosystem. Confined to `agent/internal/runner` so the
server's import surface is unchanged.

## v0.14.3 — 2026-06-09

Observability hotfix. Before this release, when a webhook push
landed but `applyDrift` decided to skip — either because the push
was on a non-default branch, or because the server had no
`ConfigFetcher` wired — the skip was **silent**. Operators
staring at "I pushed to my project's configured default and drift
didn't fire" had no signal whether the branch comparison,
fetcher wiring, or something later in the path was at fault.

### Fix

`server/internal/webhook.Handler.applyDrift` now emits an info
log on every skip:

- branch mismatch → logs `pushed_branch` AND the configured
  `default_branch` side-by-side, so a typo in either is obvious
  (e.g. project default = `gocdnext-tests`, push on `main` →
  the diagnostic surfaces both values without needing DB
  inspection).
- no fetcher wired → logs the missing dependency explicitly.

Regression coverage on the branch-mismatch path asserts both
field names appear in the log; the configured default and the
pushed branch both surface so a grep on `drift skipped` after a
push lands the answer immediately.

## v0.14.2 — 2026-06-08

Hotfix on v0.14.1. Closes a silent gap where ApplyProject from the
Sync handler (UI / CLI re-fetch) and the Drift handler (webhook
push) ran **without** calling `ResolveProfiles` first. Only the
CLI Apply handler did. Result: a job declaring
`agent.profile: foo` had its `resources` left zeroed in the
persisted `pipelines.definition` JSONB even when the `foo` profile
had bounds configured — the scheduler then materialised pods with
no `resources:` block, the kubelet did its own thing, and the
operator chased "why didn't my profile apply?" after editing a
profile and clicking Sync (or after a webhook push triggered a
drift re-apply).

### Fix

`server/internal/api/projects.Handler.Sync` and
`server/internal/webhook.Handler.applyDrift` now call
`store.ResolveProfiles(ctx, parsed)` immediately before
`ApplyProject`, mirroring the CLI apply path. The persisted
definition now carries the resolved bounds (and, where the YAML
omits them, the profile's `node_selector` / `tolerations` too —
same fill-step as Apply).

Regression coverage: integration tests on both handlers seed a
`default` profile with bounds, run the path end-to-end, then
parse the persisted JSONB and assert `Requests` / `Limits` match
the profile — not just that the fetcher was invoked.

The drift handler keeps its default-branch guard intact:
broadening drift to non-default branches is gated on a separate
follow-up (only re-apply when the pushed branch is itself a
registered material for the project), so a feature branch can't
overwrite the project's global definition.

### Fix — Cancel actually kills the pod

Cancelling a running job (server-side CancelJob → Runner.Cancel →
job ctx canceled) no longer leaves the pod alive when the engine
runs with `CleanupOnFailure=false` (the default operators run).
Both the shared-mode `maybeCleanup` and the isolated-mode
`cleanupIsolatedPod` paths now detect `context.Canceled` and
force-delete the pod regardless of cleanup policy, using a fresh
background ctx (bounded by a 10s `cleanupPodDeleteTimeout`) for
the DELETE so the canceled run ctx doesn't abort the call and a
wedged apiserver can't pin the runner on the very path that's
supposed to free the slot. Cleanup policy still applies to
natural failures (non-zero exits, prep crashes) — those keep the
pod for debugging as before.

## v0.14.1 — 2026-06-08

Hotfix on v0.14.0. Closes the inconsistency where a job that
declared no `agent.profile:` inherited the `default` profile's
resource bounds at apply time (the v0.13.1 fallback) but did NOT
inherit its `node_selector` / `tolerations` at dispatch time —
the safety net stopped half-way and pods landed on the wrong
nodes despite the admin configuring `default`'s scheduling.

### Fix

`scheduler.resolveProfile` now falls back to the `default` profile
by name when the job declares no profile, mirroring the
apply-time bounds fallback. Missing `default` profile → no-op
(same behaviour as before the fallback existed). A job that DOES
declare a profile and that profile is missing still fails the
dispatch loud.

Result: jobs without an explicit profile now inherit the
`default`'s NodeSelector + Tolerations in addition to the bounds,
matching the contract operators reasonably expect when they
configured a single `default` profile to handle the fleet.

## v0.14.0 — 2026-06-08

Two related features that close the remaining footguns operators
hit when adopting profile-driven workloads: a `default`-profile
fallback for jobs that declare nothing, and full Kubernetes
scheduling hints (`node_selector` + `tolerations`) on every runner
profile. Together they unblock a canonical operator pain case —
Gradle multi-module builds that OOM-killed on unbounded pods and
landed Pending when the cluster pinned CI to tainted nodes.

### Feature — fallback to `default` profile bounds

When a job declares no `profile:` AND a profile named `default`
exists in the DB, the scheduler now auto-applies `default`'s
resource bounds at apply time. Only the bounds — image, tags, env,
secrets, caps stay strictly opt-in via explicit `profile: default`.
Closes the "missing profile reference produced unbounded pod →
OOM-killed by the namespace LimitRange" failure mode without
forcing every YAML to grow a profile reference.

Clusters with no `default` profile see no behaviour change — the
fallback is a no-op.

### Feature — `node_selector` + `tolerations` on runner profile

Profiles now carry Kubernetes scheduling hints:

```yaml
# admin UI / Helm runnerProfiles[]
name: gradle-heavy
engine: kubernetes
default_mem_request: 4Gi
default_mem_limit: 8Gi
node_selector:
  pool: gradle
tolerations:
  - key: gradle-only
    operator: Equal
    value: "true"
    effect: NoSchedule
```

A job referencing the profile lands on nodes labelled `pool=gradle`
and tolerates the `gradle-only=true:NoSchedule` taint. Honoured by
the Kubernetes engine only; Shell + Docker engines ignore.

**Merge contract**:

- `node_selector` merges with the agent-level baseline (Helm
  `agent.jobNodeSelector`). Profile values WIN on key collision
  — profile is more specific than agent default.
- `tolerations` concatenate: agent baseline first, profile entries
  appended. Kubelet ignores exact duplicates so dedup is not
  applied.
- Service pods (`services:` sidecars) inherit ONLY the agent
  baseline. Per-service profile-scoped scheduling is a separate
  follow-up.

**Validation** at admin write time uses the same
`k8svalidation.IsQualifiedName` / `IsValidLabelValue` the
apiserver applies at pod admission, so a misconfig surfaces as
HTTP 400 immediately, not as a Pending pod hours later. Toleration
invariants enforced: `Exists+value` rejected, empty operator
normalises to `Equal`, `toleration_seconds` only with
`effect: NoExecute`, key/value follow label rules.

### Chart values for the agent baseline

```yaml
# values.yaml
agent:
  jobNodeSelector:
    pool: ci
  jobTolerations:
    - key: ci-only
      operator: Equal
      value: "true"
      effect: NoSchedule
```

Empty defaults skip the env var entirely; the StatefulSet on an
unconfigured chart matches pre-v0.14 behaviour bit-for-bit.

### Admin UI

`/admin/profiles` editor grows a **Node selector** + **Tolerations**
section. Tolerations editor enforces cross-field invariants
client-side (operator=Exists disables value, effect≠NoExecute
disables `toleration_seconds`) so the form mirrors the server
rules. Profile-edit Sheet width responsive — full viewport on
mobile, 85vw on tablet, 50vw on desktop. Validation is intentionally
permissive client-side; the server returns the canonical k8s error
message.

### Audit + REST

- New audit action `runner_profile.scheduling_updated` is implicit
  in the existing `runner_profile.update` event — the metadata
  field captures the before/after of `node_selector` and
  `tolerations` so admins can reconstruct policy history.
- OpenAPI gains `Toleration` (read) and `TolerationWrite` (write)
  schemas. RunnerProfile + RunnerProfileWrite expose the two new
  fields with `always-present-on-read` semantics (`{}` / `[]`,
  never null).

### Internal hardening

- Tolerations deep-copy `*int64` `TolerationSeconds` at every
  proto↔engine↔store boundary so a future caller cache that reuses
  a slice can't mutate an already-shipped JobAssignment or pod
  spec.
- Service pods now receive the agent-level `Tolerations` baseline.
  Previously documented as "applies to all pods" but only wired
  for task pods — a cluster with NoSchedule taints would have left
  service pods Pending while the task pod scheduled fine.
- Profile seed loader runs the same validation gate as the admin
  HTTP handler so a Helm-managed profile and a UI-edited row are
  interchangeable across the audit + admin REST surfaces.

### Doc

New `concepts/runner-profiles` covers: engine scope, default + max
resources, the v0.13.1 fallback, tags, env + secrets, scheduling
hints with the agent-baseline-vs-profile merge contract, services
inheriting only the baseline, chart values for the baseline, and
seeding via Helm.

## v0.13.0 — 2026-06-08

Single feature: **PR-label-driven approval quorum** — the same
gate's quorum changes based on which labels the originating PR
carries. Closes a recurring "hotfix should need one approver, not
two" request without forking pipelines into a parallel hotfix
file.

### Feature — `approval.quorum_by_label`

```yaml
deploy-prod:
  approval:
    approver_groups: [release-approvers]
    required: 2            # baseline (push, manual, tag, …)
    quorum_by_label:
      hotfix: 1            # PR carrying `hotfix` → quorum 1
      breaking-change: 3   # PR carrying `breaking-change` → 3
```

**Semantics**:

- **PR cause only**. Push, manual, tag, upstream, schedule, poll
  all use the baseline `required:` — none of those carry labels.
- **Snapshot at run materialisation**. The PR's labels are read
  once when the run is created (from `runs.cause_detail.pr_labels`,
  itself stamped by the GitHub webhook handler). Relabeling the PR
  after the run is created does NOT recompute the gate; push a
  new head to re-materialise.
- **Multiple labels match → MAX wins**. PR carrying both `hotfix`
  (1) and `breaking-change` (3) lands at quorum 3. Two reasons
  to demand more approvers don't cancel each other.
- **Ties broken lexicographically**. When two labels override to
  the same value, the smallest-named label wins. Load-bearing
  for audit clarity and reproducible tests.
- **Fail-closed defaults**. Malformed `cause_detail` JSON,
  missing `pr_labels` key, or labels-not-array all silently fall
  back to baseline. Failing closed (strict default) is the safe
  direction; failing open would defeat the gate on a parse glitch.

### Validation

Parse-time (surfaces at `apply`, not runtime):

- Label charset: lowercased alphanumeric + `.` `_` `-` `/`.
  `HotFix` in YAML auto-lowers to match what the GitHub webhook
  normaliser stores.
- Override must be ≥ 1; ≤ approvers + approver_groups; cap 16
  entries per gate.
- Empty label keys and case-insensitive duplicate keys rejected.

### UI + audit

- Awaiting-approval card grows a small `label <name>` badge ONLY
  when an override actually fired. Tooltip surfaces "Quorum
  overridden to N by PR label X". No badge on regular gates.
- New audit event `approval.quorum_overridden` carries
  `{base_required, effective_required, label, cause}` metadata.
  Default-quorum gates produce no audit row — the log only
  records the policy events themselves.
- `JobDetail` response now exposes `approval_required` (the
  effective quorum, previously missing from the API entirely)
  and `approval_quorum_label` (omitted when no override fired).

### CI vars

- New `CI_PULL_REQUEST_LABELS` (CSV of the PR's lowercased
  labels) joins the rest of the `CI_PULL_REQUEST_*` family.
  Available in `env:` / `variables:` / plugin `with:`
  substitution; non-PR runs leave it unset so
  `${CI_PULL_REQUEST_LABELS}` reads as literal.

### Provider coverage

GitHub PRs only at v0.13.0. GitLab MR and Bitbucket PR webhooks
don't carry labels into gocdnext yet — those adapters today
process only push events. Follow-up issues track parity:
[#11 GitLab MR](https://github.com/klinux/gocdnext/issues/11),
[#12 Bitbucket PR](https://github.com/klinux/gocdnext/issues/12).

### Latent fix on the way in

Parser's YAML emitter (`/api/pipelines/{id}` "reconstructed YAML"
view) silently dropped `Required` + `ApproverGroups` on the
approval block before this release — the displayed form lost
quorum policy. Fixed in lockstep with the new
`QuorumByLabel` emit so the round-trip is faithful.

## v0.12.0 — 2026-06-07

Two features that close limitations the v0.11 cycle left open:
**isolated workspace mode now supports structured outputs** (an operator's
RWO deployment can finally use the feature), and a new
**`gocdnext/check-pipeline-run@v1` plugin** replaces the inline
`curl + jq` preflight in the trunk-based-release recipe.

### Feature — outputs parity in workspace isolated mode

The v0.11 cycle shipped `outputs:` + `${{ needs.X.outputs.Y }}`
substitution end-to-end for **shared workspace mode only**. Jobs
declaring `outputs:` against an agent in isolated mode
(`accessMode=ReadWriteOnce`) were rejected loud at dispatch with
"switch to ReadWriteMany or fall back to legacy `.gocdnext/*.env`".

That gap is closed. The implementation reuses the housekeeper
sidecar that artefact upload already runs inside:

- **Prep init container** mkdir + touch `.gocdnext/outputs/<jobID>.env`
  inside the pod's ephemeral PVC when `assignment.outputs` is
  non-empty. Permissions are `0o777` on `.gocdnext` and
  `.gocdnext/outputs`, `0o666` on the file, so distroless /
  non-root plugin images can write regardless of pod-level
  umask.
- **Engine** injects `GOCDNEXT_OUTPUT_FILE` on the task container
  via `IsolatedJobSpec.OutputsRelPath`. The path is anchored at
  `workDir` (= scriptWorkDir), not the PVC mount root — a
  checkout with `target_dir:` now writes and reads to the same
  nested path.
- **Agent** reads the file post-task via
  `PodExecutor.Exec("cat -- <abs path>")` inside the housekeeper
  sidecar, parses with the same 64KB cap + charset + dedupe
  pipeline shared mode uses, and ships `JobResult.outputs`
  exactly as before. A capped buffer (`outputsCapBytes+1`)
  defends against a misbehaving plugin OOMing the agent.

Fail-safe contract preserved: task failure short-circuits the
read (no outputs on failed jobs), artifact upload runs first
(operator sees the real root cause when both could fail), and
parse errors fail the job loud with the alias + line number,
never the value.

### Feature — `gocdnext/check-pipeline-run@v1` plugin

The trunk-based-release recipe's `prod.yaml` preflight job
previously embedded `apk add git + git rev-parse + (manual cosign
verify)` as inline shell. The new plugin replaces that with a
typed contract:

```yaml
preflight:
  stage: preflight
  needs: [approve-prod]
  secrets: [GOCDNEXT_API_TOKEN]
  uses: ghcr.io/klinux/gocdnext-plugin-check-pipeline-run@v1
  outputs:
    run_url: RUN_URL
  with:
    api-url: https://gocdnext.example.com
    api-token: ${{ GOCDNEXT_API_TOKEN }}
    project: acme-org
    pipeline: release
    tag: ${TAG}
    expected-status: success
    max-age: 7d
```

Queries the gocdnext REST API and confirms a target pipeline
produced a terminal-success run matching the operator's filter
(tag XOR revision). Fails the gate loud (exit 1) when no match —
the prod deploy chain stays red.

Exit codes split error vs. config so the runbook knows where to
look: `0` match, `1` no match (investigate upstream pipeline),
`2` input validation, `3` API unreachable / auth / shape anomaly
(investigate API/network). Optional `outputs:` ships the matched
run URL so post-deploy notifications audit-link prod promotion
back to the upstream release run that cleared the gate.

Defensive bits: API token in `curl --config` tempfile (never on
argv), token charset rejects whitespace/quote/backslash, tag
charset is Git-refname-derived (not OCI), output file fields
validated against UUID/int/hex/RFC3339 before being written
shell-sourceable, `runs-limit` capped at 100 mirroring the
server's `?runs=N` cap. 25-case smoke harness covers input
validation, API error surfacing, anomalies, and happy paths.

### Latent bug fixed — `target_dir` + outputs in shared K8s

The `workDir`-vs-`mountPath` anchoring fix that isolated mode
needed also applies to shared K8s mode (Docker bind-mount
geometry hid it on Docker). Without this fix, a checkout with
`target_dir: app` would write the outputs file at
`/workspace/app/.gocdnext/outputs/<short>.env` while the env
pointed the plugin at `/workspace/.gocdnext/outputs/<short>.env`,
failing with "No such file or directory" before the parser ran.
Fixed in lockstep so the producer / env / consumer all agree on
the nested path.

## v0.11.0 — 2026-06-07

The single feature of this release is **structured job outputs**
([issue #10](https://github.com/klinux/gocdnext/issues/10)). It
closes the gap that's been forcing downstream jobs to be
`image:` + `script:` with `source .gocdnext/foo.env` whenever
they need a runtime value from a prior job.

### Feature — `outputs:` + `${{ needs.X.outputs.Y }}` substitution

A job declares structured key/value outputs it promises to
produce:

```yaml
jobs:
  bump:
    uses: ghcr.io/klinux/gocdnext-plugin-semver-bump@v1
    outputs:
      next: NEXT       # alias → plugin env-var name
      kind: KIND

  publish:
    needs: [bump]
    uses: ghcr.io/klinux/gocdnext-plugin-buildx@v1
    with:
      image: ghcr.io/org/app
      tags: ${{ needs.bump.outputs.next }}    # resolved at dispatch
```

The agent injects `$GOCDNEXT_OUTPUT_FILE` (engine-aware path —
host for Shell, container `/workspace/<rel>` for Docker/K8s).
Plugins write `KEY=value` lines (same shape as `$GITHUB_OUTPUT`).
The agent parses, filters to the declared subset, rekeys to the
YAML alias, and ships `JobResult.outputs`. The server persists
in a JSONB column on `job_runs` written in the SAME UPDATE as
the success flip, so downstream `needs:`-gated dispatch always
sees the upstream's outputs atomically. The scheduler resolves
`${{ needs.X.outputs.Y }}` against the persisted snapshot at
dispatch time and substitutes into `env:` / `variables:` /
plugin `with:` before sending the JobAssignment.

### Validation + safety

- **Caps**: 64 entries per job (parser); 64KB total payload (sum
  of key+value bytes — enforced agent + server).
- **Alias regex**: `[a-z][a-zA-Z0-9_-]*` (case-sensitive
  end-to-end).
- **Env name regex**: `[A-Za-z_][A-Za-z0-9_]*` (POSIX env-var).
- **Contract**: declared outputs MUST be written by the plugin —
  missing key fails the job loud with the alias + env name in
  the error.
- **Matrix limitation**: a matrix job with >1 row is ambiguous —
  the scheduler errors LOUD listing the matrix keys. Explicit
  per-row selector is roadmap.
- **Kubernetes isolated mode**: declared outputs rejected at
  dispatch (the agent can't yet read `$GOCDNEXT_OUTPUT_FILE`
  from the ephemeral pod filesystem). Use shared
  workspace (`ReadWriteMany`) or fall back to the legacy
  `artifacts:` + `.gocdnext/*.env` pattern.
- **LogMasks**: resolved output values ≥ 8 chars are
  auto-added to the downstream's LogMasks list — defence in
  depth so a digest/token landed in outputs doesn't echo in
  plain text. Documented that outputs are NOT a secret channel;
  use `secrets:` for real credentials.
- **CAS**: outputs are part of the SAME UPDATE as status, so a
  stale `JobResult` rejected by the agent/attempt predicate
  CANNOT write outputs either — the protection is structural.
- **Custom agents**: validation independent of agent code
  rejects malformed outputs server-side (alias regex, UTF-8,
  caps).

### Substitution scope

`${{ needs.X.outputs.Y }}` substitution runs on `env:` /
`variables:` / plugin `with:` — **not** on raw `script:` lines
(so shell-side `${HOME}` etc. survives verbatim). When a
script needs an output value, land it via `variables:` and
reference as `$NAME` inside the script.

### Plugin migrations

- **`gocdnext/semver-bump@v1`** writes `.gocdnext/semver.env`
  (legacy, pre-v0.11 agents) AND `$GOCDNEXT_OUTPUT_FILE` in
  parallel. Operators can declare a subset of `next` / `kind` /
  `current` / `prev_sha`; extras are silently dropped.
- **`gocdnext/image-copy@v1`** same dual-write for
  `promoted_digest` / `source` / `target` / `backend`. New
  example shows the clean shape: cosign-sign stays as
  `uses: gocdnext-plugin-cosign@v1` with
  `image: ghcr.io/org/app@${{ needs.promote.outputs.digest }}`.

### Engine refactor (internal)

The `Engine` interface gained `ScriptSpec.OutputsHostPath` +
`ScriptSpec.OutputsRelPath` so each engine injects
`GOCDNEXT_OUTPUT_FILE` at the path the script will SEE — host
for Shell + Docker fallback, container `/workspace/<rel>` for
Docker containerized + Kubernetes. Fixes the Docker→Shell
fallback case where pre-baked container paths broke
host-execution jobs.

## v0.10.0 — 2026-06-07

The "release of one click" cut. Three features that together close
the trunk-based-release recipe's biggest gap — operator-typed TAG
variables, single-pipeline release+tag conflation, and multi-arch
scan-after-publish trade-offs.

### Feature — pipelines trigger on `event: [tag]` with `CI_TAG_*` env vars

Tag pushes now route to pipelines that declare `when.event: [tag]`
(or git materials with `on: [tag]`). The routing is URL-only —
tags don't carry a base branch (a tag points at a SHA that may
not be on any branch), so the URL+branch fingerprint used by the
branch-push path can't fire. The new path matches by URL,
filters by per-material Events list, and stamps `cause="tag"` +
`cause_detail={tag_name, tag_message, tag_sha, tagger}` on the
run.

The scheduler emits three env vars from `cause_detail` for any
run where `cause == "tag"`:

| Var | Source | Notes |
|---|---|---|
| `CI_TAG_NAME` | `pr_head_ref` equivalent — the tag name | Always present on tag runs |
| `CI_TAG_MESSAGE` | head commit message | Lightweight tags only; annotated tags omit |
| `CI_TAG_AUTHOR` | head commit author | Same nil-tolerance |

The git ref target SHA arrives via the existing `CI_COMMIT_SHA` —
NOT a separate `CI_TAG_SHA`, deliberately, so operators don't
misread it as an OCI image digest (which it isn't). For image
refs in cosign-sign and similar, use `${CI_TAG_NAME}` (cosign
resolves to the manifest digest at sign-time).

Parser now validates `when.event:` and git material `on:` against
the accepted enum — typos like `event: [tags]` (note the plural)
or `on: [tagg]` fail at apply-time with a clear error instead of
silently producing a pipeline that never fires.

### Feature — `gocdnext/semver-bump@v1` plugin

Auto-computes the next SemVer from Conventional Commits since the
prior tag. Writes a shell-sourceable `.gocdnext/semver.env` that
downstream `create-tag` jobs `source`. Combined with `event: [tag]`,
the release flow becomes "click Run on release.yaml →
semver-bump → create-tag → push; tag webhook auto-fires tag.yaml"
with no operator-typed TAG anywhere.

Bump rules: `feat!:` / `fix!:` (etc.) or `BREAKING CHANGE:` in
body → major; `feat:` → minor; else → patch. Special kinds:
`initial` (no prior tag, emits PLUGIN_INITIAL) and `none`
(NEXT=CURRENT, downstream branches on KIND).

Security hardening across two review rounds: prefix charset
`[A-Za-z0-9._/-]*` (the value lands in the sourced output file,
so shell injection via prefix was the original HIGH/SEC finding);
output path rejects absolute and `..` traversal; pre-release
validated `[A-Za-z0-9.-]+`; SIGPIPE in conventional-commits scan
replaced with here-strings (`echo | grep -q` under `pipefail`
silently misclassified a `feat:` with a large body as patch);
`git describe --match '<prefix>[0-9]*'` filters non-SemVer tags
sharing the prefix (`vfoo`, `vnext`, `vendor-*`).

### Feature — `gocdnext/image-copy@v1` plugin

Promotes multi-arch images between registries preserving the
manifest list — what `gocdnext/docker-push` can't do because
`docker tag` + `docker push` loses the index. Three
interchangeable backends:

- `crane` (default): single static binary, fast, multi-arch
  native
- `skopeo`: broader OCI tooling with `--multi-arch all` explicit
- `buildx-imagetools`: when the job already declares `docker: true`

Always emits `PROMOTED_DIGEST` to a workspace file so a
downstream cosign-sign step can anchor by digest rather than the
mutable tag, closing the "what got signed?" race. Missing digest
fails the job loud (exit 3) — the digest is the central output
of this plugin and silently emitting empty would push the failure
downstream with a confusing error.

Security hardening across four review rounds:

- Authfile lives in mktemp 0600 dir; EXIT/INT/TERM trap wipes
  on every exit path
- Cross-registry creds: target token defaults to source ONLY on
  same-host promotion; cross-host without explicit source creds
  leaves the source anonymous (no silent token leak to a
  stranger)
- buildx branch exports `DOCKER_CONFIG=<tempdir>` before
  `docker login`, so credentials land in the trap-cleaned tempdir,
  not `$HOME/.docker/config.json`
- Source/target refs charset-validated; Docker Hub shorthand
  (`org/app:tag`) rejected — image-copy is cross-registry, refuses
  ambiguous refs
- Target enforced tag-form only (no `@digest`); primary tag and
  every `extra-tags` entry matched against the OCI tag spec
  `[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}`
- `docker-cli` + `docker-cli-buildx` installed in the image so
  the buildx-imagetools backend has its binaries (`docker: true`
  on the job only mounts the daemon socket, not the CLI)

None of the three backends transfer cosign signatures /
attestations today (those live as separate registry artifacts via
the cosign triangulation). Re-sign at the target on the emitted
`PROMOTED_DIGEST` instead — same security property, immutable
chain. Native cosign-signature preservation is roadmap (future
`cosign-copy` backend wrapping `cosign copy SRC DST`).

### Docs

- New "Tag-push runs" section in YAML reference, listing
  `CI_TAG_*` vars + the OCI-digest caveat
- `trunk-based-release` recipe: model-mental update,
  reworked "Why one pipeline vs. split release + tag.yaml"
  section explaining the choice, new "Variant: split release +
  tag.yaml" with the cleaner shape now possible
- Limitations section marks `Tag-push event`,
  `Semver bump as plugin`, and `Multi-arch scan-before-publish`
  all as ✅ shipped

### Plugin catalog

44 plugins total (was 42 in v0.9.0).

## v0.9.0 — 2026-06-07

### Feature — `CI_CAUSE` + `CI_PULL_REQUEST_*` env vars (closes #9)

The webhook handler has stamped PR metadata on `runs.cause_detail`
since migration 00001 (pr_number, pr_title, pr_head_ref, pr_base_ref,
pr_author, pr_url), but the data never reached the agent's job env.
Pipelines wanting sonar PR decoration / ai-review PR comments had to
thread the data through external trigger plumbing.

This release runs the data the last mile. PR-triggered runs now see:

| Var | Source |
|---|---|
| `CI_CAUSE` | `pull_request` (or `webhook`, `manual`, `upstream`, `schedule`, `poll`) |
| `CI_PULL_REQUEST_KEY` | `pr_number` |
| `CI_PULL_REQUEST_BRANCH` | `pr_head_ref` |
| `CI_PULL_REQUEST_BASE` | `pr_base_ref` |
| `CI_PULL_REQUEST_TITLE` | `pr_title` |
| `CI_PULL_REQUEST_AUTHOR` | `pr_author` |
| `CI_PULL_REQUEST_URL` | `pr_url` |

`CI_CAUSE` ships on every run (when non-empty), enabling
`if: "$CI_CAUSE == manual"` branching. Non-PR runs (push, manual,
upstream, schedule, poll) skip `CI_PULL_REQUEST_*` silently.

**Backward compat absolute**: no migration, no proto, no rename.
Missing fields stay UNSET rather than empty so the substitution
layer leaves `${CI_PULL_REQUEST_TITLE}` literal on the rare PR
with no title — no `myapp:pr-` style tags. Legacy runs with empty
cause / nil cause_detail / malformed JSON all degrade silently.

**Catalog source-of-truth updated**: `plugins/sonar`, `ai-review`,
`buildx`, `docker` examples switched to `${CI_PULL_REQUEST_KEY}` +
`${CI_PULL_REQUEST_BRANCH}` + `${CI_PULL_REQUEST_BASE}`. The
trunk-based-release concept doc drops its `variables:` workaround
block; pipelines are now single-pass.

### Fix — dashboard sidebar collapse persists across reloads

shadcn's `<Sidebar>` had been writing the `sidebar_state` cookie on
every toggle, but the dashboard layout never read it back SSR-side.
Collapsed sidebars flashed open on every reload before client
hydration corrected them (and after a hard refresh, didn't always
correct). [`(dashboard)/layout.tsx`](web/app/(dashboard)/layout.tsx)
now reads the cookie and threads it into `<SidebarProvider
defaultOpen={...}>` so the rendered markup matches the user's last
choice immediately.

### Fix — docs content centering on wide screens

Starlight's default layout (`TwoColumnContent.astro:48`) pushed the
content panel rightward via `--sl-content-margin-inline: auto 0`
when both sidebar and TOC were visible. On 1920+px monitors the
result was a heavy left gap (~285px) and a tight right gap (~110px)
— visually lopsided. `brand.css` now re-centers the panel and
widens `--sl-content-width` from 45rem to 52rem so prose breathes
without crowding the TOC.

### Docs

- README aligned with v0.8.0 reality (status, differentiators,
  quick-start, Helm version, shipped/open replacing the phase-0
  roadmap).
- YAML reference gains `CI_CAUSE` row + dedicated pull-request
  section listing the six new env vars.

## v0.8.0 — 2026-06-06

### Feature — gocdnext/ai-review plugin (Claude + OpenAI)

New plugin runs an LLM-driven code review against the PR diff and
(optionally) posts the verdict as a PR comment. Supports two
providers out of the box: Anthropic (Claude) via
`provider: claude` and OpenAI (gpt-4 family) via `provider:
openai`. The cost guardrail is `max-diff-bytes:` (default 50000) —
the diff is truncated to that ceiling before being sent to the
LLM, so a PR with a 5MB lockfile churn doesn't blow up token
spend.

Security: no API keys land on argv. The plugin writes a curl
`--config` file (mktemp 0600 + EXIT/INT/TERM trap cleanup) for
the Authorization header, and the SCM PR-comment token follows
the same pattern. `parse_bool` / `parse_int` / `parse_float_0_to_1`
strictly validate user inputs; subshell exit codes propagate via
`|| exit $?`. Output paths are `LC_ALL=C` bash-substring trimmed
(no SIGPIPE on giant diffs).

### Feature — cosign plugin: `key-content:` input

The signing key can now be piped inline through `secrets:` +
`with: { key-content: ${{ COSIGN_PRIVATE_KEY }} }`. The plugin
writes the PEM bytes to a 0600 tempfile internally and a trap
wipes it on every exit path (no `exec cosign` — child process so
the trap actually fires). The legacy `key:` input remains FILE
PATH only — a runtime guard rejects PEM-like content and inline
multi-line values with a remediation hint pointing at
`key-content:`. The displayed cosign command redacts the value
after `--key`, `--key-password`, `--password`, `-p` regardless.
This removes the only pattern that persisted the private key in
the artifact backend.

### Feature — trivy plugin: registry credentials

`username:` / `password:` inputs promoted to `TRIVY_USERNAME` /
`TRIVY_PASSWORD` env which trivy reads natively. Scan-after-
publish pipelines on a private registry now have a clean path —
the build job's `docker login` doesn't carry across job
containers, so trivy needs its own creds. Values flow through
the agent's env-propagation path (NAME-only on argv, value via
cmd.Env), so they don't appear in `ps auxww`.

### Security — agent docker engine: env values off argv

The docker engine previously emitted `-e KEY=VAL` on docker run's
argv. Secrets injected via the plugin contract (registry tokens,
cosign passwords, API keys) were visible to anyone with `ps`
access on the host. The engine now emits `-e KEY` (name-only) on
argv and propagates the value through `cmd.Env` of the docker
CLI invocation — docker reads the value from its own environment
and forwards it into the container. Same fix applied to service
containers via `kubernetes_services.go`. Regression tests in
`docker_envleak_test.go` assert no secret value ever appears in
the argv slice, including multi-line PEMs.

### Concept doc — trunk-based release

New `/concepts/trunk-based-release/` walks a 4-pipeline trunk
model (pr.yaml → main.yaml → release.yaml → prod.yaml) with
production-grade YAML for each stage. Covers approval gates,
cosign signing via `key-content`, multi-arch + scan-after-publish
trade-off, GIT_ASKPASS pattern for tagging without leaking the
release token, and a manual-verification preflight on the prod
deploy.

### Docs — docker-build + helm-release recipes overhauled

The Docker recipe was rewritten to match how production multi-
arch + signed-image pipelines actually compose: build (push:true,
multi-arch) → trivy-scan (registry API, no docker socket) →
cosign-sign (registry API + key-content). The conceptually broken
"single-arch scan-before-publish" variant was removed. The Helm
recipe's sign-chart block now uses `key-content:` + registry
creds + drops `docker: true` to match.

## v0.7.0 — 2026-06-06

### Feature — gocdnext/sonar plugin (single image, SQ + SonarCloud)

New plugin covers Sonar's three scanner front-ends in one image:
`mvn sonar:sonar`, `gradle sonar`, and the language-agnostic
Scanner CLI for JS/TS, Python, Go, etc. Mode auto-detected from
project layout (pom.xml / build.gradle{,.kts} / neither) or
overridden via `mode:`. SonarCloud is the default host; point
`host-url:` at the install for self-hosted.

Security: token never lands on argv (`SONAR_TOKEN` env). The
`extra-props:` input is parsed line-by-line so values with
whitespace stay one argv, and auth-bearing properties
(`sonar.token`, `sonar.login`, `sonar.password`) are rejected at
runtime case-insensitively. Supply-chain: SHA256 of
sonar-scanner-cli 6.2.1.4610 and gradle 8.10 binaries pinned in
the Dockerfile (verified on every build, fetched from the
official .sha256 files at SonarSource + gradle.org).

Performance: `SONAR_USER_HOME`, `MAVEN_LOCAL_REPO`,
`GRADLE_USER_HOME` default to absolute `/workspace/*` paths so
`cache: paths: [.m2-repo]` etc. align regardless of working-dir
(no silent monorepo cache miss). Quality-Gate wait opt-in
(`wait-for-quality-gate: "true"`) blocks the PR pipeline until
the gate verdict — default off because the wait adds 1-3 min.

### Feature — go/maven/gradle plugins: cache + testcontainers + safer bool inputs

JVM- and Go-toolchain plugins gained perf knobs aimed at the
common "why is CI so slow" answers + tighter input validation.

go:
- `cgo:` toggle (`true`/`false`) exposes `CGO_ENABLED` without
  having to set `variables:`.
- Cache example now `{{ hash "go.sum" }}`-keyed instead of the
  broken `${CI_COMMIT_BRANCH}` literal (shell-style vars don't
  expand in cache keys — that's documented now too).

maven:
- New `maven-opts:`, `parallel:` (`-T <val>`), `build-cache:`
  inputs. `--batch-mode --no-transfer-progress` always-on (kills
  the "Downloading…" wall on cold runs).
- Cache example re-keyed on `{{ hash "**/pom.xml" }}` so a
  dependency bump in ANY module of a reactor invalidates.
- Build Cache Extension toggle (`-Dmaven.build.cache.enabled`)
  for projects on Apache Maven 3.9+ with the extension
  registered.

gradle:
- New `build-cache:`, `parallel:`, `configuration-cache:`,
  `args:` inputs. All three cache toggles are TRI-STATE: unset
  passes NO flag (respects the project's `org.gradle.*` in
  gradle.properties); `"true"` forces `--build-cache` etc;
  `"false"` forces the `--no-*` flag. Avoids silently overriding
  projects that opted in via gradle.properties.
- Cache example keyed on `**/*.gradle*` + wrapper props; a
  second variant adds `gradle/libs.versions.toml` for version-
  catalog projects.

Testcontainers (all three): plugin auto-exports
`TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE` +
`TESTCONTAINERS_HOST_OVERRIDE` ONLY when `/var/run/docker.sock`
is actually mounted into the task container. Doesn't trigger on
`DOCKER_HOST`: the Kubernetes engine path uses DinD with
`DOCKER_HOST=tcp://localhost:2375` and no socket — explicit
overrides would point at a non-existent path; Testcontainers'
own resolver handles DinD via DOCKER_HOST. Docker engine path
keeps working.

Bool input validation: new POSIX-safe `parse_bool` helper
accepts `true|false|1|0|yes|no|on|off` case-insensitive, `exit 2`
with a clear error on anything else. Wired through every bool
input across go/maven/gradle/sonar. Call sites use
capture-then-test (`val=$(parse_bool ...) || exit $?`) so a
subshell `exit 2` from parse_bool propagates to the parent
script instead of being swallowed by `$(...)`. Smoke: typos
like `cgo: flase` now abort with rc=2 and never run the
toolchain.

### Fix — plugin `uses:` references pointed at non-existent Docker Hub paths

Plugin catalog + every example + recipe documented
`uses: gocdnext/<name>@v1`, which `ResolvePluginRef` translates
to a Docker image `gocdnext/<name>:v1` at docker.io — an image
that doesn't exist. Published images live under
`ghcr.io/klinux/gocdnext-plugin-<name>:vN`. Replaced every
reference (docs + recipes + plugin.yaml examples +
.gocdnext/ test pipelines) with the canonical pullable form
`ghcr.io/klinux/gocdnext-plugin-<name>@vN`. 58 files touched
mechanically.

### Fix — plugin catalog page anchors

The generator at `docs/scripts/gen-plugin-catalog.mjs` rendered
each plugin heading as `## name {#name}` (Pandoc-style explicit
anchor). Starlight doesn't honor that syntax — its slugifier
turns the entire heading text `name {#name}` into
`id="name-name"`, so every "At a glance" link 404'd in-page.
Switched to plain `## name` and let Starlight's auto-slugifier
produce `id="name"` from heading text. Verified the rendered
HTML: `id="ansible"`, `id="buildx"`, `id="trivy"`, etc. all
resolve.

### Docs — comprehensive rewrite to match shipped behavior

Two adversarial audit passes turned up wide drift between the
docs site and the actual code/UI/parser surface. Catch-up pass:

YAML reference: `when.branch` is SINGULAR (the parser rejects
`branches:`/`paths:`/`tag_name:`); `approval:` uses
`approver_groups` + `required` (not `groups`/`quorum`);
`artifacts.optional` + `test_reports` are bare `[]string` (no
`paths: {}` wrapper); `parallel.matrix` is list-of-objects;
notifications `on:` accepts `canceled` (single l); substitution
grammar is identifier-only — dotted `${{ secrets.X }}` is
rejected; services are pipeline-level only.

All 12 recipes rewritten: `branches → branch`,
`${{ secrets.X }} → ${{ X }}`, plugin `with:` keys re-aligned
against `plugins/*/plugin.yaml`, 12/12 now parser-clean.

Install/reference docs: helm/upgrade version pinned to 0.6.4
across the board, v0.5.0 BREAKING DEFAULT callout for workspace
accessMode flip, env-vars gained the
`GOCDNEXT_K8S_WORKSPACE_*` set, auth.md callback URLs corrected
(`/auth/callback/X` not `/api/v1/auth/oauth/X/callback`),
webhooks.md paths corrected (`/api/webhooks/X` not
`/api/v1/webhook/X`), api-tokens.md page is `/account` (not
`/settings/api-tokens`), cli.md rewritten to the 5 real
subcommands (removed 8 fictional ones), api.md endpoint
corrections (`/job_runs/{id}/rerun|approve|reject` not
`/runs/{id}/jobs/{jobID}/...`).

Concept docs: materials.md correctly documents `cause:
schedule` (not `cron`); cache.md rewritten with accurate
template grammar (only `{{ hash "glob" }}` expands — `${VAR}`
stays literal in cache keys); architecture.md +
runner_profile_env_secrets aren't a separate table, they're
JSONB columns on `runner_profiles` (migration 00030).

New concept pages: `concepts/kubernetes-runtime.md` (shared vs
isolated, init+task+housekeeper pod model, RBAC) and
`concepts/services.md` (sidecar lifecycle, sticky-failed
semantics, Setup column + project-card representation).

Plugin reference fixes: node v2 full rewrite (install/manager/
frozen/prod inputs, shell-eval command, yarn v1 rejection);
gitleaks gained allowlist-paths + verbose + redact; trivy
gained skip-db-update + cached DB example; golangci-lint +
terraform gained cached examples.

### Chore — scrub internal customer references from public repo

Replaced internal customer-specific names and registry hosts with
generic placeholders (`registry.example.com`, `@app/web`,
`acme-org`, `monorepo-app`, `gocdnext.example.com`) across
tests, source comments, plugin examples, and CHANGELOG prose.
No behavior change; the affected tests stayed green
(`TestSubstituteRefs`,
`TestBuildAssignment_SubstitutesPluginSettings`,
`TestGitHubWebhook_PushFansOutToEveryPipeline`).

### Migration notes

- Operators using `uses: gocdnext/<name>@v1` in apply'd
  pipelines need to switch to
  `uses: ghcr.io/klinux/gocdnext-plugin-<name>@v1`. The catalog
  short-name lookup still validates inputs, but the runtime
  image pull always tried docker.io/gocdnext/X and failed —
  meaning these pipelines were already broken at runtime; the
  fix just makes the form match what actually works.
- Gradle plugin's `build-cache:` / `parallel:` /
  `configuration-cache:` inputs are now TRI-STATE. Previous
  behavior (when these inputs existed in the v0.7.0 dev cycle
  only) was bi-state with default false; legacy `@v1`
  consumers were unaffected because the inputs were new. No
  external behavior change for projects that didn't set them.
- Maven plugin's `--no-transfer-progress` is now always-on —
  if you were grepping the log for "Downloading…" lines you
  won't find them anymore. Replace with surefire-reports
  parsing or the test_reports/Tests tab.

## v0.6.4 — 2026-06-06

### Feature — services compact view on the project page pipeline cards

The project page's `PipelineCard` now renders a compact "services"
box as the first item in its stage strip (left of stage 1) when
the latest run declared services. One circle per service, status
colour from the shared TONE palette (`ready/stopped → success`,
`starting → running`, `failed → failed`), tooltip with name +
image + status + error when failed. Mirrors the Setup column on
the run-detail page so the operator's eye reads the same
vocabulary on both surfaces — except the card-sized version
trades the popover for a tooltip to fit the density.

### Backend — `RunSummary.has_services` exposed end-to-end

`runs.has_services` (migration 00036's snapshot of
`pipeline.Services` non-emptiness at run-create time) was
already in the DB but didn't reach the API. v0.6.4 selects it in
the four queries that source `RunSummary`:

- `LatestRunPerPipelineByProjectSlug` (project page latest run +
  VSM nodes)
- `ListRunsByProjectSlug` (project page recent runs list)
- `GetRunWithPipeline` (run detail page)
- `ListRunsGlobal` (dashboard + `/runs` page global timeline)

…and stamps it into every `RunSummary{}` constructor in
`store/reads.go`, `store/dashboard.go`, and `store/vsm.go`. The
OpenAPI spec marks `has_services` as required on `RunSummary`
with a comment explaining the snapshot semantics.

### Perf — services fetch on project page gated, not blanket

Without v0.6.4 the project page issued one
`GET /api/v1/runs/:id/services` per pipeline card every 5 s
while any run was live, even for pipelines that never declared
services. With `has_services` in the read model, `PipelineCard`
runs `useQuery({ enabled: !!run && run.has_services })`, so
pipelines without services contribute zero requests and zero
polling intervals.

### A11y — `ServiceCircle` on the card is a real button

The compact service node on the project card now renders as
`<button type="button">` with `aria-label="Service <name>:
<status>"`, a `title` fallback, and `focus-visible:ring`. Screen
readers announce role + label; keyboard users can Tab onto it;
the inner status glyphs (Loader2/X/Check) get `aria-hidden` so
the row doesn't read twice.

## v0.6.3 — 2026-06-05

### Fix — `stopped` services no longer paint Setup as broken; consolidate services polling

Two follow-ups on v0.6.2's pipeline-canvas integration:

**`stopped` is the happy-path cleanup, not a dim/skipped state.**
v0.6.2 mapped `stopped` to the `skipped` tone in both
`aggregateServicesStatus` and `servicePillStatus`. The
run-terminal cleanup broadcast fires `stopped` on EVERY
successful run, so as soon as the run finished the Setup
column + connector flipped to the dimmed "skipped" look —
visually claiming a prereq was broken on every clean run.
The Services tab already used `neutral` for stopped, so the
two views disagreed.

Fix:
- `aggregateServicesStatus` reduced to `failed > starting >
  success`. `stopped` folds into success.
- `servicePillStatus` maps `stopped → success` (cleanup-on-
  terminal is the happy path). v0.6.1's sticky-failed in the
  store keeps a true failure visible even after the cleanup
  pass, so this fold can't hide a real broken service.

**`["run-services", runId]` polling consolidated to one
observer.** v0.6.2 had three concurrent `refetchInterval`s:
the canvas (always mounted), the tab-strip badge counter, and
the Services tab content. React Query's shared cache dedupes
the fetch but each observer still kept its own interval
timer. `PipelineCanvas` is now the single polling source; the
badge query and the Services tab subscribe to the cache
without `refetchInterval`. Reduces the number of running
intervals from 3 → 1 per visited run-detail page.

## v0.6.2 — 2026-06-05

### UX — services as inline nodes in the pipeline graph (Woodpecker-style)

Issue #7's first cut buried services in a dedicated Services
tab on the run-detail page. The operator's mental model is
"services are prerequisites that have to be up BEFORE the
pipeline can run" — and Woodpecker's UI already trained that
intuition by rendering services as graph nodes alongside
stages. v0.6.2 aligns gocdnext with that shape.

- `PipelineCanvas` now renders a virtual "Setup" column as the
  FIRST column when the run declares services. Each service is
  a node (same pill style as job nodes) with the status glyph,
  name, and live duration.
- Status mapping shares the existing TONE palette so the same
  colour vocabulary covers services + jobs + stages:
  `ready → success`, `starting → running`, `stopped → skipped`,
  `failed → failed`.
- Click on a service node opens a popover with image, pod name,
  per-state timestamps (`started`/`ready`/`stopped`), and the
  full error message when status is `failed`.
- A connector chevron joins the Setup column to stage 1; its
  colour follows the worst service status so a failed prereq is
  visible at a glance, not just inside the popover.
- The "Services" tab stays as the detail/tabular view — both
  reads share the same react-query cache via the
  `["run-services", runId]` key.

The Services tab list, the new graph nodes, and the popover all
poll on the same 3-second cadence while the run is live.

### Project header — drop duplicate breadcrumb

`/projects/<slug>` had a `Projects > <slug>` breadcrumb sitting
right above the project's own name + description. The breadcrumb
echoed information already visible 12 pixels below it and added
no navigation value (the breadcrumb's only target was `/`, which
the global side nav already covers). Removed.

## v0.6.1 — 2026-06-05

### Fixes — v0.6.0 ServiceLifecycle integrity follow-up

Three semantic gaps caught in the v0.6.0 post-review:

1. **`stopped` could overwrite `failed`.** v0.6.0's
   `UpsertServiceRun` unconditionally wrote `EXCLUDED.status`, so
   the cleanup broadcast's `stopped` event (which fires on EVERY
   run — successful or not) erased the failure status of a
   service that had blown up. The UI then showed "stopped" and
   the operator chased the wrong root cause.

   Fix: SQL guard `status = CASE WHEN service_runs.status =
   'failed' THEN service_runs.status ELSE EXCLUDED.status END`.
   Once failed, the row stays failed. `started_at`/`ready_at`/
   `stopped_at` keep their COALESCE behaviour so timestamps
   still accrue, but the visible status stays honest.

2. **No ownership check on `ServiceLifecycle`.** Any
   authenticated agent could write any `run_id`'s service
   lifecycle. Worst-case: a bug/compromise on one agent
   poisoning the Services tab of another tenant's run.

   Fix: new `AgentOwnedJobInRun` query +
   handler-side gate. For `starting`/`ready`/`failed` events,
   the agent must own at least one `job_run` of the run.
   `stopped` falls back to a cheap `RunExists` check because
   cleanup is broadcast to k8s-capable agents that may
   legitimately never have owned a job — but at least the
   `run_id` must be a real row, defanging random-UUID spray.

3. **Reuse-from-sibling pods didn't emit `ready`/`failed`.**
   The v0.6.0 engine gated both events on
   `if created[svc.Name]`, but the contract docstring on
   `Engine.EnsureServices` already promised the reuser would
   emit. When the original creator's stream died mid-wait,
   the row stayed with `status=starting` forever.

   Fix: drop the `created` gate around `ready`/`failed`.
   Concurrent writes from the creator + reuser are safe
   because the server's COALESCE-preserving upsert keeps the
   first-observed timestamps. `starting` stays creator-only
   because the reuser literally didn't issue Create.

Test additions:
- `TestUpsertServiceRun_FailedIsSticky_StoppedDoesNotOverwrite`
- `TestAgentOwnedJobInRun_TrueWhenAgentRanAJob`
- `TestAgentOwnedJobInRun_FalseForMissingRun`

## v0.6.0 — 2026-06-05

### Feature — pipeline services tracked in the UI (closes issue #7)

Run-scoped service Pods (shipped in v0.4.35) used to be a server
blind spot: the agent created/destroyed them, the server only
heard about it at run-terminal via `CleanupRunServicesResult`,
the UI never saw the rows at all. A service crashing at start
manifested as "every test job times out with connection refused"
and the operator chased the wrong root cause.

v0.6.0 wires the full chain:

- New `service_runs` table (migration 00039), keyed on
  `(run_id, name)`. Tracks `starting`, `ready`, `stopped`, `failed`
  with per-state timestamps so the UI can render the readiness
  window AND the total uptime.
- New `ServiceLifecycle` proto on `AgentMessage` (field 7), emitted
  by the Kubernetes engine at three transition points:
  - `starting` after `Pod Create` succeeds (skipped for sibling
    reuse so `started_at` anchors to the FIRST agent).
  - `ready` when `waitForPodIP` succeeds.
  - `failed` if `waitForPodIP` errors (image pull backoff,
    startup timeout).
  - `stopped` emitted by `CleanupRunServices` per successful
    delete (NotFound from a sibling-race doesn't emit, otherwise
    `stopped_at` would clobber across agents).
- New server handler `handleServiceLifecycle` in `grpcsrv/connect.go`
  that validates + clamps agent-supplied strings (image, pod_name,
  error) and `UpsertServiceRun` into the store. Status enum is
  validated against the closed `starting|ready|stopped|failed`
  set; unknown values drop with a warn.
- New API endpoint `GET /api/v1/runs/{id}/services` returning the
  alphabetically-ordered list as `ServiceResponse[]`.
- New "Services" tab on the run-detail page in `web/`, polling
  every 3s while the run is live. Each row shows name + image +
  status pill (`ready`=success, `starting`=running, `stopped`=neutral,
  `failed`=destructive), `started`/`ready` relative-times, and a
  duration that flips between "ready window" (live) and "total
  uptime" (stopped).

The `Engine.EnsureServices` and `Engine.CleanupRunServices`
interfaces gained an `onLifecycle func(ServiceLifecycleEvent)`
trailing parameter. Shell + Docker engines accept it as a no-op
(neither hosts services today). All existing tests / stubs
updated to the new signature.

Store tests cover the COALESCE-preservation contract:
re-issued `ready` doesn't reset `ready_at`, an out-of-order
`starting` after `ready` doesn't clobber `ready_at` either.

**Bonus — service Pod logs** are still a follow-up; the issue's
"why did postgres die?" log viewer needs its own log-line
partition shape and is tracked separately.

## v0.5.7 — 2026-06-05

### Fix — cache store refreshes the row to empty when nothing to cache; defangs leading-`-` paths

Two follow-ups to v0.5.6's `StoreFromPod` rewrite:

1. **All-paths-missing was poisoning the cache row.** v0.5.6's
   shell wrapper exited 0 with empty stdout when no declared
   path existed (cold start, conditional output). The agent
   then PUT a 0-byte blob and called `MarkCacheReady` with the
   sha of nothing. Downstream `Fetch` saw `Found=true`,
   downloaded 0 bytes, and `DownloadAndUntar`'s
   `gzip.NewReader` errored — every subsequent run with the
   same key failed cache restore until manual eviction.

2. **`tar -T` reopened the leading-`-` foothold.** v0.5.5's
   raw tar used `-- <path>` to defuse paths starting with `-`.
   The v0.5.6 rewrite read paths from `tar -T <file>`, where
   some tar implementations (and `[ -e "$p" ]` itself) may
   misread a `-prefixed` entry as a flag.

Fix: rewrite `StoreFromPod` to do TWO execs:

- **Probe** (`sh -c <probe-script>`): list existing paths
  with a `case "$p" in -*) p="./$p" ;;` rewrite so the
  defanged form (`./-dist`) reaches both `[ -e ]` and
  downstream tar. One round-trip per cache entry, output
  parsed agent-side.
- **Tar** (only if probe returned ≥1 survivor):
  `sh -c <tar-script>` over the filtered list, then PUT +
  `MarkCacheReady` as before.

When the probe returns NOTHING, `StoreFromPod` doesn't skip
the RPC — it uploads a valid-empty `tar.gz` (built agent-side
via `runner.TarGzPaths("", nil)` so the empty/non-empty paths
share the exact encoding). The cache row gets a fresh empty
ready blob, mirroring shared-mode behaviour: a previous run's
populated ready blob is REPLACED rather than preserved. This
is the round-7 follow-up to the earlier "skip RPC" approach,
which would have left a stale (and possibly large) row alive
on the cache backend whenever a job stopped producing the
cached path.

Test additions in `agent/internal/rpc/cache_test.go`:
- `TestStoreFromPod_HappyPath_TwoExecsAndFullRPC` — argv
  shape for probe + tar, full RPC sequence, missing path
  filtered between execs.
- `TestStoreFromPod_AllPathsMissing_UploadsValidEmptyTarGz` —
  asserts ONE exec (probe only), `RequestCachePut` + PUT +
  `MarkCacheReady` all fire with a non-empty Content-Length,
  and the ready row's `size_bytes` matches the PUT body.
- `TestStoreFromPod_DefangsLeadingDashPath` — tar argv must
  carry `./-dist`, never raw `-dist`.

`recordingExecutor` extended to drive per-call stdout/err
payloads so the two-exec dance is testable without a real
cluster.

## v0.5.6 — 2026-06-05

### Fix — `StoreFromPod` skips missing paths instead of failing the cache

v0.5.5 issued `tar -czf - -C <workdir> -- <path1> <path2> …`
inside the housekeeper. If ANY declared path was missing (cold
start, conditionally-generated output, partial build), tar
exited non-zero and the whole cache failed to upload. Cache
fetches kept working but the store side never populated, so
the next run still got a miss — the worst-case feedback loop
(operator thinks cache is working because restore is silent
on miss, but it's never being written).

Fix: wrap tar in an in-pod shell script that filters out
missing paths first, writes the surviving list to a tempfile,
then `exec tar -czf - -T <tmpfile>`. Mirrors the shared-mode
`TarGzPaths` semantics (skip ENOENT silently). Paths with
spaces survive because `tar -T file` reads one entry per line.

If ALL paths are missing (e.g. cold start with no build
output to cache), the script exits 0 with empty output; the
downstream PUT uploads the gzip-empty-tar envelope (~30 bytes)
and `MarkCacheReady` flips the row. Effectively a no-op
store. Mirrors shared-mode behaviour where TarGzPaths returns
an empty archive.

Test additions in `agent/internal/rpc/cache_test.go`:
- `TestStoreFromPod_FiltersMissingPaths` — asserts the cmd
  argv shape uses `sh -c <script>` with `[ -e "$p" ]` filter
  and `tar -czf - -T <file>`, plus the full RPC sequence
  (RequestCachePut → exec → PUT → MarkCacheReady).
- `TestStoreFromPod_EmptyPathsRejected` /
  `TestStoreFromPod_NilExecutorRejected` — input guards.
- `TestResolveGet_FoundReturnsTicket` /
  `TestResolveGet_NotFoundIsNoError` /
  `TestResolveGet_NotFoundCodeIsNoError` — ticket round-trip
  + NotFound normalisation.

Stale comments in `postjob.go` and `prep.go` that still
described caches as "no-op in isolated mode" updated to
reflect the v0.5.5 behaviour.

## v0.5.5 — 2026-06-05

### Feature — literal-key cache fetch + store in isolated mode

v0.5.0–v0.5.4 made `cache:` a no-op in isolated mode with a
warning, on the assumption that an in-pod gRPC session was the
only way to call `RequestCacheGet`/`Put`. Wrong: the agent
already holds the session and can pre-resolve at dispatch,
identical to the way it pre-signs `artifact_downloads`.

How it works now:

1. `CacheEntry` proto gains three additive fields: `fetch_url`,
   `fetch_sha256`, `fetch_found`. Empty on the wire from
   server → agent; the agent stamps them at dispatch.
2. Before pod creation, `executeIsolated` walks
   `a.GetCaches()`, calls
   `IsolatedCache.ResolveGet(runID, jobID, key)` for each
   literal key, and writes the ticket back into the proto.
   Templated keys (`{{ hash "..." }}`) are left empty.
3. `proto.Marshal(a)` serialises the populated assignment;
   the Secret carries it.
4. Init container's `Prep` iterates caches: literal hit →
   HTTP GET on `fetch_url` + untar over `scriptWorkDir`;
   literal miss → silent; templated → explicit warning.
5. After task success, `PostJob` calls
   `IsolatedCache.StoreFromPod` per literal key: exec
   `tar -czf - -C scriptWorkDir -- <paths…>` inside the
   housekeeper, stream through a temp file (S3/GCS need
   Content-Length), PUT to the signed URL from
   `RequestCachePut`, then `MarkCacheReady`.

Templated keys remain skipped in v0.5.5 — the in-pod hashing
needs a workspace, and we don't yet have a way to ship the
signed URL back into the init container. Trivy + similar
literal-keyed caches (the user-visible motivation: 95 MiB
`trivy-db` re-downloaded every run) now restore on the first
hit.

Test additions in
`agent/internal/runner/prep_test.go`:
- `TestPrep_CacheHitDownloads` — happy-path fetch via httptest
- `TestPrep_LogsTemplatedKeyLimitation` — warning preserved
  for `{{ }}` keys
- `TestPrep_CacheMissIsSilent` — replaces the old
  "warn on every cache" test; cold miss is normal

## v0.5.4 — 2026-06-04

### Feature — pipeline services now work in isolated mode

v0.5.0–v0.5.3 fail-fasted on any job declaring `services:` in
isolated mode, on the assumption services were load-bearing
enough to deserve explicit refusal. The assumption was wrong:
services run as STANDALONE pods via `Engine.EnsureServices` and
don't share any workspace with the job pod. The only
integration point is the task pod's `HostAliases`, which gets
the service name → service Pod IP mapping — same plumbing as
shared mode.

`executeIsolated` now calls `startServices`, plumbs
`servicesPhase.hostAliases` into `IsolatedJobSpec.HostAliases`,
and defers `servicesPhase.cleanup` (a noop — services are
run-scoped, torn down by the server's `CleanupRunServices`
broadcast on run-terminal).

Operators on v0.5.0–v0.5.3 with `services:` jobs were forced to
flip back to `accessMode: ReadWriteMany`; that workaround is no
longer needed.

The dedicated rejection test
(`TestExecute_Isolated_RejectsServices`) is removed since the
rejection it asserted no longer exists.

## v0.5.3 — 2026-06-04

### Fix — artifact upload tar uses scriptWorkDir, not PVC mount root

Companion to v0.5.2's mount-path split: `PostJob`'s
`PodWorkDir` was still wired to `cfg.WorkspaceMountPath` (the
PVC root, `/workspace`). Artifact + cache paths in pipeline
YAML are relative to the SCRIPT working dir (= scriptWorkDir,
post-`target_dir` resolution), matching shared mode's
`uploader.Upload(ctx, scriptWorkDir, …)` contract. Using the
mount root made the agent exec `tar -czf - -C /workspace --
packages/types/src/generated/` which failed exit 1 because the
real path was `/workspace/src/<hash>/packages/types/src/generated/`.

Fix: pass `scriptWorkDir` as `PodWorkDir`. Same value that
already drives the task container's `WorkingDir`.

## v0.5.2 — 2026-06-04

### Fix — separate workspace mount path from task WorkingDir in isolated pods

v0.5.1 propagated the first checkout's `target_dir` into
`IsolatedJobSpec.WorkDir` so the task container's `WorkingDir`
matched where prep cloned. BuildIsolatedJobPodSpec then used the
SAME `workDir` value for:

- the workspace volume's `MountPath` on every container
- the prep init container's `--workspace` arg
- every container's `WorkingDir`

That collapsed two distinct paths (PVC root vs task CWD) into
one. With `target_dir: src/<hash>`:

- PVC mounted at `/workspace/src/<hash>` instead of `/workspace`
- Prep ran `Checkout(ctx, "/workspace/src/<hash>", co, ...)`,
  which joins `target_dir` → cloned to
  `/workspace/src/<hash>/src/<hash>`
- Task started at `/workspace/src/<hash>` → empty directory →
  plugin reported "no lockfile found", exit 2

Fix: introduce `mountPath` (= `cfg.WorkspaceMountPath`, always
the PVC root) and keep it separate from `workDir`. mountPath
goes on every `volumeMount`, on prep's `--workspace`, and on
prep/housekeeper `WorkingDir`. workDir goes only on the task
container's `WorkingDir`.

Regression test added in
`agent/internal/engine/kubernetes_isolated_test.go` —
`TestBuildIsolatedJobPodSpec_MountPathStaysAtRoot_WhenWorkDirIsSubdir`.

## v0.5.1 — 2026-06-04

### Fix — propagate `target_dir` to the task container's WorkingDir in isolated mode

v0.5.0 isolated mode hardcoded the task container's `WorkingDir`
to `WorkspaceMountPath` (`/workspace`), but the prep init
container cloned the primary material into
`/workspace/<target_dir>/`. The task started at `/workspace/`,
saw an empty directory, and exited 2 (plugins like `node`
report "no lockfile found"; bare scripts fail their first `cd`
or file read).

Fix: derive the task `WorkDir` from the first checkout's
`target_dir` exactly like shared mode does
(`runner.Execute` lines 167–177). Empty / unset `target_dir`
still falls through to `WorkspaceMountPath`, so jobs without a
material work unchanged.

Regression test added in
`agent/internal/runner/execute_isolated_test.go` —
`TestExecute_Isolated_PropagatesFirstCheckoutTargetDirToWorkDir`.

## v0.5.0 — 2026-06-04

### `agent.workspace.accessMode`: workspace isolation per job

The Kubernetes runtime now picks the workspace strategy from
`agent.workspace.accessMode`. The new default is `ReadWriteOnce`
(GHA-style isolation); the previous shared model is opt-in via
`ReadWriteMany`.

```yaml
# values.yaml
agent:
  workspace:
    accessMode: ReadWriteOnce    # NEW default; was the de-facto pre-v0.5
    storageClass: pd-ssd
    size: 20Gi
```

**ReadWriteOnce — isolated mode (new default):**

- Each job pod owns an **ephemeral PVC** via `volume.ephemeral`.
  Storage class + size from the values above; PVC dies with the
  pod.
- An **init container "prep"** runs `gocdnext-agent prep` inside
  the job pod, materialising the workspace (clone, artifact
  download) against the pod's PVC.
- The main "task" container runs the user's script/plugin.
- A "housekeeper" sidecar stays alive after the task terminates;
  the agent execs `tar -czf - <path>` inside it to stream
  artefacts to signed PUT URLs.
- Works with any CSI driver — `pd-ssd`, `local-ssd`, anything
  RWO-capable.

Why: the previous shared-PVC model required RWX storage
(Filestore/NFS) which is syscall-bound for typical artefact
patterns (pnpm `node_modules` symlink farms). On a real workload
(production Node monorepo) 83% of job time was spent untarring 60MB
of `node_modules` over NFS. Isolated mode lets operators pick a
fast block storage class.

**ReadWriteMany — shared mode (legacy, opt-in):**

Pre-v0.5 behaviour preserved unchanged. A single per-replica PVC
from the StatefulSet's VCT is mounted by the agent AND every job
pod it spawns. Required for caches and multi-task jobs (see
limitations below).

**v0.5.0 limitations in isolated mode (follow-up issues):**

- **Multi-task jobs not supported.** Pods are 1-per-job, not
  1-per-task, so we'd need init-container chaining + exit-code
  wrapping per task — deferred. Multi-task jobs in isolated mode
  fail fast with a clear error pointing to `accessMode:
  ReadWriteMany`.
- **Pipeline services not supported.** A job declaring `services:`
  (postgres/redis/etc.) is load-bearing — silently dropping the
  declarations would break the job. Fails fast with a clear error;
  use `accessMode: ReadWriteMany` for those jobs.
- **Caches are skipped.** Init container has no gRPC session to
  call `RequestCacheGet`. Job runs without pre-populated cache;
  next cold build is slower. Switch to `ReadWriteMany` if you
  rely on caches.
- **test_reports skipped.** JUnit collection runs on the agent's
  local fs in shared mode; in isolated mode the XMLs live in the
  pod's ephemeral PVC and there's no exec-side parser yet. The
  Tests tab will be empty; the job itself still succeeds/fails on
  the task exit code. Warn on declaration; switch to
  `ReadWriteMany` for per-case reporting.

**Defence-in-depth notes for isolated mode:**

- Task containers run with
  `automountServiceAccountToken: false` so the agent's SA token
  is unreachable from inside user code (defends against a future
  permissive-RBAC regression).
- The assignment Secret is explicitly deleted by the runner once
  prep terminates — the payload doesn't outlive its consumption
  window even when the Pod is kept for debugging
  (`CleanupOnFailure: false`).
- Init-startup is bounded by `StartupTimeout`: a stuck PVC bind /
  image pull / unschedulable Pod fails the job rather than
  pinning it in "running".
- The agent's exec'd `tar` uses `--` before the artifact path so
  paths starting with `-` aren't reinterpreted as flags.

**Migration:** existing deployments that worked on RWX **must**
explicitly set `agent.workspace.accessMode: ReadWriteMany` to
keep that behaviour. New deployments default to `ReadWriteOnce`.

### RBAC additions

The agent's Role now grants `pods/exec` (create, get) and
`secrets` (**create, patch, delete** — *not* `get`) verbs:

- `pods/exec` is load-bearing in isolated mode: the agent
  exec's `tar` inside the housekeeper sidecar to stream
  artefacts out to signed PUT URLs.
- `secrets` lets the agent create a per-job assignment
  Secret (serialised `JobAssignment` mounted into the prep
  init container) and patch its `ownerReference` back to
  the Pod. The absence of `get` is deliberate — the agent
  only Create/Patch/Delete'es secrets it owns and never
  needs to read another secret's content. Withholding `get`
  keeps the agent SA from being a generic
  secret-exfiltration vector if the binary is later
  compromised.

Both are scoped to the agent's release namespace.

### New `gocdnext-agent prep` subcommand

The agent binary gains a `prep` subcommand for use as the init
container entrypoint in isolated mode:

```sh
gocdnext-agent prep \
  --assignment=/etc/gocdnext/assignment.pb \
  --workspace=/workspace
```

Reads a `JobAssignment` protobuf blob (mounted via Secret),
runs checkout + artifact download against the given workspace,
logs progress to stdout. Operators shouldn't need to invoke it
manually — the engine wires the init container automatically
when `accessMode: ReadWriteOnce`.

### Helm values: new agent.workspace.* fields

- `agent.workspace.accessMode`: `ReadWriteOnce` (default) or
  `ReadWriteMany`.
- `agent.workspace.housekeeperImage`: override the sidecar
  image used in isolated mode (default `alpine:3.19`, must
  have `sh` + `tar` — busybox-derived works).
- `agent.workspace.rootOverride`: rarely needed — force a
  different `GOCDNEXT_WORKSPACE_ROOT` on the agent process.

### Agent env additions

`GOCDNEXT_K8S_WORKSPACE_MODE`, `GOCDNEXT_K8S_WORKSPACE_STORAGE_CLASS`,
`GOCDNEXT_K8S_WORKSPACE_SIZE`, `GOCDNEXT_K8S_AGENT_IMAGE`,
`GOCDNEXT_K8S_HOUSEKEEPER_IMAGE` — all wired by the chart, no
operator action needed in standard deploys.

## v0.4.39 — 2026-06-04

Two plugin changes — node v2 rewrite (breaking) and a new
gitleaks `allowlist-paths:` input (additive).

### `plugin-gitleaks`: `allowlist-paths:` input

New input for inline path-substring allowlisting without
committing a `.gitleaks.toml` to the repo. Comma- or
whitespace-separated list — each entry becomes a `.*<path>.*`
regex under `[allowlist].paths` in a runtime gitleaks config
the plugin synthesises and passes via `--config`.

```yaml
uses: gocdnext/gitleaks@v1
with:
  allowlist-paths: docs/, tests/, __tests__/fixtures/
```

Behaviour:

- **Combines with `config:`**: if the operator already supplies
  a `.gitleaks.toml`, the runtime config chains via
  `[extend].path` — operator's rules + allowlists stay active,
  ours append.
- **Default ruleset preserved**: without an operator `config:`,
  the runtime explicitly sets `[extend].useDefault = true` so
  the built-in gitleaks ruleset isn't accidentally disabled.
- **Validation**: charset restricted to `[a-zA-Z0-9/_.-]`,
  `..` and absolute paths rejected at parse time. Bad input
  exits 2 BEFORE gitleaks runs (no silent skip).
- **Composition note**: the plugin treats each path as a
  literal substring match (regex meta in input is rejected).
  Operators wanting real regex use `config: .gitleaks.toml`
  with its native `[allowlist]` block — same TOML works
  locally via `gitleaks detect --config`.

Safety reminder in the plugin manifest: every allowlisted
path is a place secrets can hide undetected. Prefer narrow
targets (`tests/fixtures/`) over broad ones (`tests/`);
review the list periodically. The feature is opt-in by
design — gitleaks defaults remain "scan everything".

### **BREAKING: `plugin-node` v2 rewrite.** Mirrors the python plugin's
contract — `install:` knob + shell-eval `command:` — to fix three
gaps in v1: no shell encoding (`&&`/pipes), no install/run
separation, single-manager-only (pnpm).

### New input schema

| Input | v1 | v2 default | Notes |
|---|---|---|---|
| `command` | required, prefixed with `pnpm`, word-split | optional, **shell-eval via `bash -lc`**, NOT prefixed | `&&`, pipes, redirects, env expansion all work |
| `install` | implicit (operator runs `command: install --frozen-lockfile`) | **`true`** (auto pnpm install before command) | `false` for downstream jobs consuming artifact |
| `manager` | implicit (pnpm only) | `auto` (detects from lockfile) | `pnpm` / `npm` / `yarn` (v3+) / `none` |
| `frozen` | implicit | `true` | maps to `--frozen-lockfile` / `npm ci` / `--immutable` per manager |
| `prod` | not available | `false` | skip dev deps for production builds |
| `working-dir` | unchanged | `.` | same as v1 |

### Migration

| v1 YAML | v2 YAML |
|---|---|
| `command: install --frozen-lockfile` | (drop — defaults install:true frozen:true do this) |
| `command: --filter @web lint` | `command: pnpm --filter @web lint` |
| `command: exec tsc --noEmit` | `install: false` + `command: pnpm exec tsc --noEmit` (downstream of an install job) |
| `command: test --run` | `command: pnpm test --run` |

### Why breaking instead of v2 paralelo

Greenfield: zero external users of plugin-node@v1 outside the
internal dogfood pipelines (gocdnext's own ci-web + one production
consumer). The maintenance cost of two parallel images
(documented, tested, rebuilt on every release) outweighs the migration
cost (one PR per consuming pipeline).

The `:v1` rolling tag now points at the new v2 image — operators on
`@v1` get the breaking change on next pull. Pin to `:0.4.38` if you
need v1 behaviour until you finish migrating.

### Yarn v1 explicitly rejected

Yarn classic (v1) has been maintenance-only since 2022 and uses a
different install-flag dialect from v3+. Supporting both doubled the
test matrix for ~zero modern users. Pipelines pointing at a `yarn.lock`
without `.yarnrc.yml` (v1 signal) get a clear error with three options:
upgrade to yarn v3+, switch to pnpm/npm, or use `manager: none` and
invoke yarn directly via `command:`.

### Multi-manager auto-detection

Priority: `pnpm-lock.yaml` > `yarn.lock` (with `.yarnrc.yml` ⇒ v3+,
without ⇒ v1 rejected) > `package-lock.json`. Override via
`manager: pnpm|npm|yarn|none`. `none` skips install + setup entirely
for jobs that run plain `node script.js` or use pre-built tooling.

### Cache paths per manager

Plugin redirects each manager's store/cache to a workspace-relative
path so the platform's `cache:` block can tar it:

| Manager | Cache path |
|---|---|
| pnpm | `.pnpm-store/` |
| npm | `.npm-cache/` |
| yarn v3+ | `.yarn/cache/` (default) |

### Dockerfile

Added `bash` to the runtime image (alpine ships `ash` only;
`bash -lc` is required for shell-eval of `command:`).

### Dogfood

`.gocdnext/ci-web.yaml` migrated to v2 contract as the reference
example: one install job + three `install: false` downstream jobs.

## v0.4.38 — 2026-06-04

Patch release fixing one bug in the `python` plugin.

### `python` plugin: rewrite_venv_shebangs now catches uv exec-wrapper

`uv sync` generates two flavours of entry-point script in `.venv/bin`:

1. **Classic shebang** — `#!/path/to/.venv/bin/python` on line 1.
2. **Exec-wrapper trick** — `#!/bin/sh` on line 1 (generic) with
   `'''exec' "/path/to/.venv/bin/python3" "$0" "$@"` on line 2.

The plugin's `rewrite_venv_shebangs` only touched line 1, so an
artifact-restored venv with the line-2 wrapper survived the plugin's
cross-job rewrite logically but still pointed at the install job's
dead workspace path at runtime. Result: `uv run mypy app/` produced
`.venv/bin/mypy: 2: exec: /workspace/<install-uuid>/.../python3: not found`
even with `no-install: true` set.

Fix: discover the OLD venv root by reading
`export VIRTUAL_ENV=...` out of `.venv/bin/activate` (every manager
writes it verbatim at create time), then `sed -i 's|old|new|g'`
globally across every regular file under `.venv/bin/` AND across
the activate variants themselves. Catches both shebang flavours
plus any other absolute reference the wrappers carry. Idempotent,
manager-agnostic.

Bumps plugin image `ghcr.io/klinux/gocdnext-plugin-python:v1` to
include the fix — operators on `v1` get the fix on next pull;
those pinning a specific tag need to bump to `:v0.4.38`.

## v0.4.37 — 2026-06-02

Cache key templating with `{{ hash "..." }}` ([issue #5](https://github.com/klinux/gocdnext/issues/5))
and an operational audit script for stuck cyclic-needs runs
([issue #6](https://github.com/klinux/gocdnext/issues/6)).

### Cache key templating

Before this release, `cache.key` was a literal string. Invalidating
a node_modules cache on lockfile change required either a constant
key (relying on `pnpm install --frozen-lockfile` to absorb drift —
fragile) or editing the YAML on every dep bump. GitHub Actions,
CircleCI, Drone, Bitbucket Pipelines all expose `{{ hashFiles }}`
templates; this lands the same shape with a closed grammar.

Syntax:

```yaml
caches:
  - key: pnpm-nm-{{ hash "pnpm-lock.yaml" }}
    paths: [node_modules, apps/*/node_modules, packages/*/node_modules]

  - key: docker-{{ hash "Dockerfile" }}-{{ hash "go.sum" }}
    paths: [/var/cache/docker]
```

Function whitelist (v1): `hash "<literal path-or-glob>"` returning
12 hex chars. `env`, `git.rev`, `format`, etc. are intentionally
deferred — each new function expands the audit surface and we want
the grammar to grow under PR review, not by accident.

Security posture (per CLAUDE.md):

- **Single-pass**: function output is hex `[0-9a-f]{12}`, which
  cannot match template syntax — chain expansion is structurally
  impossible.
- **Args are literal-only**: parser rejects non-quoted arguments,
  variable references, and nested `{{ }}`. No template engine
  inside template arguments.
- **Bounded parsing**: max 1024-char raw template, max 5 tokens,
  max 255-char arg, max 100-file glob expansion, 16 MiB
  per-file + 64 MiB total cap on `hash()` byte intake. Regex
  pre-compiled with quantifiers bounded by input cap.
- **Path traversal blocked**: `..` and absolute paths rejected at
  parse time so the agent's resolver never sees them.
- **Symlinks rejected**: agent's hash resolver `lstat`s each
  match and refuses non-regular files. A repo can't point a
  declared lockfile at `/etc/passwd` and have the agent fold
  its content into a cache key digest.
- **Charset enforced at PARSE time for TOKENIZED keys only**:
  when a key contains `{{ ... }}`, every literal chunk must
  match `[a-zA-Z0-9-_.]`. Zero-token (legacy) keys remain opaque
  — `pnpm-store-${CI_COMMIT_BRANCH}`, paths with `/`, dot-style
  versions all keep working as before. Storage hashes the raw
  key via SHA-256, so legacy chars never reach storage paths;
  the strict charset is a NEW contract opted into by writing a
  template. Mixing shell-substitution with templates
  (`pnpm-${X}-{{ hash "y" }}`) is rejected — pick one model.
- **Cancel propagation**: `expandCacheKeys` threads `ctx` into
  the resolver; `CancelJob` aborts a mid-hash read at the next
  64 KiB chunk boundary instead of blocking until EOF.

Server/agent split:

- **`proto/cachekey`**: shared parser package (both sides import).
  Compiles the template once, exposes `Parse` + `Expand`.
- **Server**: `parser.toJob` validates every `cache.key` at apply
  time. Bad config fails the project apply, not the run dispatch.
- **Agent**: `runner.expandCacheKeys` runs AFTER checkout +
  artifact downloads, BEFORE `fetchCaches`. Reads workspace files,
  glob-expands and hashes deterministically (sorted match order,
  content + relative-path folded into sha256), stamps the
  expanded key onto the proto in place.

Backwards-compat: keys with no `{{` tokens take the no-op fast
path — zero behaviour change for every pre-v0.4.37 key, including
documented forms like `pnpm-store-${CI_COMMIT_BRANCH}`,
`docker-images-${CI_COMMIT_SHA}`, paths with `/`, etc. The strict
parse-time charset is a NEW rule operators opt into by writing a
`{{ ... }}` template; existing pipelines upgrade with no edits.

### Operational audit script

`scripts/audits/stuck_runs_cyclic_needs.sql` ships a one-shot
query operators can run to detect runs in `queued`/`running > 1h` because
of a `needs:` cycle baked into the snapshot BEFORE v0.4.36's
parser-side cycle detection. Tier 1 catches 2-cycles cheaply (the
common case); Tier 2 (commented-out recursive CTE) handles N-cycle
when the cheap query is empty but runs remain stuck. Read-only;
fixes go through the normal `CancelRun` path.

### Tests

- `proto/cachekey/parser_test.go`: 31 cases covering happy path,
  every limit, every malformed-template class, path-traversal
  rejection, expansion determinism, charset enforcement on
  tokenized keys, legacy-literal passthrough, and the
  shell-substitution-vs-template-mix rejection.
- `agent/internal/runner/cachekey_expand_test.go`: 13 cases for
  the workspace resolver — determinism, content-sensitivity,
  rename-detection, glob ordering, zero-match + over-limit
  rejections, ctx cancel propagation, per-file byte cap,
  symlink rejection (leaf-in-workspace AND directory-chain
  escape both via single-file and glob patterns), plus a
  sha256 recipe pin so a future refactor of the digest
  construction fails loud.

## v0.4.36 — 2026-06-02

Scheduler honours job-level `needs:` so same-stage jobs declaring
inter-job dependencies dispatch in order. The bug surfaced on a
real dogfood pipeline: `build` declaring
`needs: [eslint, typecheck, unit, types-generate]` would dispatch
in parallel with its upstreams, hit `no ready artefacts from job
"types-generate"` during `resolveArtifactDeps`, and get marked
`failed` permanently. The SQL comment at scheduler.sql:87 had
flagged "scheduler does needs-satisfaction checking in Go" as a
TODO since v0.x; it was never implemented.

5 commits, 5 review rounds. Final shape:

### Dispatch-time gate

- New lean SQL projection `ListJobStatusForRun (name, matrix_key,
  status)` loaded ONCE per dispatch tick. Folded into a name-keyed
  map; the gate consults it per candidate.
- `needsSatisfied()` returns `Ok / UpstreamTerminal / Detail`.
  Matrix fanouts require ALL children green. Short-circuit on the
  first blocker so the operator sees the most relevant signal.
- Gate runs BEFORE agent / secrets / artifact lookups so a
  blocked job doesn't consume a session slot.
- Non-terminal upstream (queued / running / awaiting_approval):
  leave queued; next NOTIFY-driven tick re-evaluates with fresh
  status. Terminal non-success: mark downstream `failed` via
  `FailJobWithReason` (see below).

### Silent-green closure

A `needs` snapshot drift (older parser, schema change, manual DB
poke) could otherwise produce a runtime needs-unmet → downstream
`skipped` → stage / run cascade ignores `skipped` (only counts
`failed`) → run finalizes as `success` despite a job that never
ran. Renamed `SkipJobRunWithReason` → `FailJobRunWithReason`,
setting `status='failed'` so the cascade counts it. The `error`
column carries `"needs unmet: <upstream>: <status>"` for audit.
Notification-trigger skips (`SkipJobRun`) stay `skipped` — there
the "by design, never going to run" semantic differs from
needs-cascade.

### Parser validation

`validateNeeds` rejects three classes at apply time so the
scheduler doesn't have to defend at dispatch:

- Unknown name (`needs: [ghost]`) — would silently skip downstream
  and finalize run green; closed at parse.
- Self-reference (`needs: [self]`) — pointless self-wait.
- Forward-stage reference — would deadlock (later stage never
  starts because earlier stage never closes).

`validateNoCycles` adds DFS three-color cycle detection for
same-stage 2-cycle, 3-cycle, and larger cycles that
forward-stage rejection misses. Error message traces the cycle
path deterministically (alphabetical visit order for stable
output across CI reruns).

### Wake-on-completion

`NotifyRunQueued` now fires on every non-terminal job completion
(was: only when stage closes). Same-stage `needs:` siblings used
to wait up to the periodic 15s tick because the stage stayed
open while the gated downstream was queued. NOTIFY is
microseconds; the dispatch handler is a no-op when there's no
eligible work.

### Performance

Migration 00038 adds covering index
`job_runs (run_id, name, matrix_key NULLS FIRST) INCLUDE (status)`.
Without it every dispatch tick paid a seq scan over cumulative
history. Built CONCURRENTLY with `-- +goose NO TRANSACTION` so
the migration doesn't block agent writes during deploy.
Idempotent on retry: `DROP INDEX CONCURRENTLY IF EXISTS` runs
before the CREATE so a prior partial failure (leaving the index
INVALID) is cleaned up before rebuild — `CREATE … IF NOT EXISTS`
alone matches by name, not state, and would silently leave the
unusable index in place.

### Defense-in-depth

- `clampNeedsField` (128 bytes per field) applied to
  `describeBlocker` AND the missing-dep / no-rows paths in
  `needsSatisfied` + `summarizeNeeds`. Parser doesn't bound job
  names today; a 1 MiB YAML name shouldn't blow up
  job_runs.error or structured logs.
- Integration test `TestDispatchRun_NeedsGate_FailsRunOnGhostUpstream`
  bypasses the parser by writing `needs: ['ghost-job']` directly
  into a job_runs row, then proves the cascade STILL closes the
  silent-green path. Locks the defense in test code.

### Known limitation

Snapshots persisted before this release with cyclic `needs:` (no
parser-side validation at apply time then) can still hang at
runtime. Tracking issue filed for an operational health-check
query. Not a blocker on the path forward — the parser now rejects
new occurrences and the runtime gate handles non-cyclic cases.

## v0.4.35 — 2026-06-01

Run-scoped Kubernetes services (one pod per run vs per-job leak),
Woodpecker-style per-operation timings in the log viewer, a
bounded-and-coalescing cleanup-worker subsystem on the agent with
async server-side ack, and the session_generation reaper fence on
the server.

### Run-scoped k8s service pods

Previously each job that referenced `services:` brought up its own
`postgres`/`redis`/etc. sidecar pod, so a 5-job pipeline with one
postgres service produced 5 postgres pods that all leaked when the
run finished. The agent now keys service pods by `runID` (not
`jobID`) and uses a label selector + `assertOurServicePod` to reuse
the existing pod across jobs of the same run.

- **Pod naming**: `gocdnext-svc-<runShort>-<svcName>`; full label
  tuple `managed-by=gocdnext-agent`, `component=service`,
  `run-id=<runID>`, `service=<name>`.
- **Cleanup**: new `Engine.CleanupRunServices(ctx, runID)` method
  on the agent's engine interface. The server broadcasts a
  `CleanupRunServices` message at run-terminal, filtered to
  k8s-capable agents only (SQL filter on `engine='kubernetes'`
  plus in-memory `Session.Engine`).
- **`runs.has_services` snapshot** (migration 00036) computed at
  insert time from the parsed pipeline definition. Avoids the
  JSONB key-casing trap (`json.Marshal` emits `Services`, not
  `services`) and survives pipeline-row deletion.
- **`agents.engine` column** (migration 00037) persists the
  engine name reported on Register, used by the SQL filter.

### Cleanup-worker subsystem (agent)

The cleanup dispatch landed on the agent through 15 review rounds.
Final shape:

- **Bounded queue + coalesce**: 256-cap channel + per-runID
  pending set, so N broadcasts for the same run collapse to 1
  backlog slot. 4-worker pool caps concurrent k8s API pressure.
- **Process-lifetime workers**: started in `Run()` rather than
  per-stream, so a future in-process reconnect (today the
  supervisor restarts on disconnect) would not drop backlog.
- **Shutdown semantics**: shared `drainBudget` ctx (30s) installed
  in `Run()`'s defer BEFORE `cancelWorkers()`. Workers in drain
  mode derive per-item ctxs from this so the global wall-clock is
  bounded — items popped after the budget fires stay on the
  channel (single-shot abandonment audit Warn reports queued +
  pending totals after `Wait()`).
- **Race recovery**: when Go's `select` picks the queue arm with
  `ctx` already cancelled, `processShutdownRaceItem` uses the
  drain-budget parent and drains the rest, matching what the
  ctx-Done arm would have done.
- **Async ack**: new `AgentMessage.CleanupRunServicesResult`
  (oneof field 6) carries `{run_id, deleted, error_message,
  engine}` back to the server. Non-blocking send via a separate
  `cleanupAckSend` bridge — never backpressures cleanup workers
  even on a congested outbound channel; drops are reported
  periodically + on stream shutdown.

### Cleanup ack handler (server)

`handleCleanupRunServicesResult` is pure observability — no DB
writes — but with hardened validation so a buggy or compromised
agent can't poison the audit log:

- `uuid.Parse` on `run_id`; malformed payloads dropped at Warn
  with `clampBytes(64)` on the raw value.
- `clampBytes` on `engine` (64 B) and `error_message` (4 KiB).
- `deleted < 0` clamped to 0 and Warn'd explicitly.
- `sess.revoked` drop policy matches Log/TestResults paths.
- Engine self-report vs `Session.Engine` mismatch fires a Warn
  tripwire (proto comment markets this as the misconfiguration
  signal).
- `ErrSessionBusy` on dispatch loop logs at Warn (was Debug, so
  silent in prod when an agent's send queue saturated).

### Per-operation timings in logs (web)

Woodpecker-style cumulative-elapsed-since-job-start in the right
margin of the log viewer. `formatElapsed` lives in
`web/components/runs/log-viewer.tsx`; `JobCard` and
`JobDetailSheet` thread `jobStartedAt` through.

### Session generation reaper fence (server)

- **`agents.session_generation`** counter bumped atomically in
  `UpdateAgentOnRegister`. Captured at register time, returned via
  RPC, kept in the in-memory `Session.generation` (immutable after
  `CreateSession`). The reaper observes the counter at SELECT and
  fences via `FenceStaleSession(agentID, observedGen)`. Why a
  counter and not the session UUID: a DB backup containing
  session IDs would leak bearer credentials; a monotonic int
  carries the epoch signal with zero auth power.
- **`MarkAgentOffline`** is now generation-CAS so a zombie
  stream's deferred offline-mark no-ops once a successor Register
  has bumped the counter.

### Operator visibility on queued runs (issue #4 follow-through)

- `OtherRunningRunForPipeline` replaces the boolean-returning
  predecessor existence check: returns the in-flight run's id so
  the scheduler can stamp `runs.queue_reason` ("waiting on #N")
  for the runs-list UI.
- `ClearRunQueueReason` is idempotent and also fires on
  terminal-cancel paths so a canceled-while-queued run doesn't
  carry a stale waiting-on message.

### Misc

- `UnassignJob` snapshot-CAS on `(agent_id, attempt)` so a
  dispatch failure rolling back doesn't clobber a reaper-requeued
  row. Attempt is NOT bumped (dispatch never reached the agent =
  not a failed attempt).
- `clampBytes` constant trio added on the server cleanup-ack path:
  `cleanupAckRunIDMax=64`, `cleanupAckEngineMax=64`,
  `cleanupAckErrorMax=4 KiB`.

## v0.4.34 — 2026-06-01

Closes [issue #3](https://github.com/klinux/gocdnext/issues/3) —
duplicate artifact rows for the same path on a single run + the
downstream consumer getting `no ready artefacts from job "X"
matching paths [...]` even though the UI showed the artifacts as
ready.

### Root cause

`requeueStaleJob` (reaper / register-fence path, v0.4.32) and
`RerunJob` deleted `log_lines` and `test_results` on a retry but
left the prior attempt's **artifacts** as-is. When the new attempt
re-uploaded the same paths, two `ready` rows accumulated for the
same `(job_run_id, path)`. Same incident also explained the
"missing `artifact uploaded:` log line" — the prior attempt's
log_lines were cleared by the reclaim AFTER they were emitted.

### Fix

- **Migration 00035**: partial unique index on
  `artifacts(job_run_id, path) WHERE deleted_at IS NULL`.
  Defends the invariant at the schema layer — a future regression
  in the retire path fails loudly instead of silently producing
  duplicates again.
- **`RetireArtifactsByJobRun`** (new query + store method):
  soft-deletes every still-active artifact for a job_run
  (`deleted_at = NOW`, `status = 'deleting'`, `expires_at = NOW`).
  Mirrors `DeleteLogLinesByJob` / `DeleteTestResultsByJobRun`
  semantics — runs in the SAME transaction that bumps
  `job_runs.attempt`. After commit, `ListReadyArtifactsByRunAndJobName`
  no longer surfaces stale rows to downstream consumers, and the
  sweeper GC's the storage objects on its next pass via the
  existing 'deleting'-status branch.
- Wired into both `sweeper.requeueStaleJob` and
  `runs_actions.RerunJob`.
- **Path normalization** (`store/artifacts.go`): trailing slashes
  trimmed on `InsertPendingArtifact` AND on `ListReadyArtifactsByRunAndJob`
  so producer and consumer YAMLs can disagree on the trailing slash
  without breaking the lookup. Operator-level robustness — `dist/`
  and `dist` collapse to the same canonical key.

### Plugin cascade audit

Audited every plugin under `plugins/` for the same class of bug
that issue #2 fixed in `python` (hardcoded install step that
destroys artifact-restored state). Verdict: **only `python` had a
real bug**. `terraform` was flagged as "wasteful" by an automated
scan, but actually delegates the `init` decision to the operator's
`command:` input — no fix needed.

Plugins surveyed (all SAFE): `node`, `go`, `maven`, `gradle`,
`terraform`, `ansible`, `docker`, `helm`, `kubectl`, `aws-cli`,
`gcloud`. Pure-wrapper plugins (`slack`, `discord`, `email`,
`teams`, `gitleaks`, `trivy`) have no install step at all.

### Hardening from review (rounds 2-5)

- **Migration 00035 is now upgrade-safe** on DBs that ALREADY hit
  the bug. Two backfill steps run BEFORE the unique index is
  created: `regexp_replace` trims trailing slashes from existing
  paths (so post-upgrade lookups by `dist/` still find legacy
  `dist/` rows), and a CTE retires all-but-one duplicate per
  `(job_run_id, path)` (pinned > ready > newest wins). Idempotent
  on clean DBs.
- **`RetireArtifactsByJobRun` clears `pinned_at`** — a pinned
  artifact whose owning attempt died otherwise sat invisible to the
  lookup (`deleted_at` filter) AND skipped by the sweeper
  (`pinned_at IS NULL` guard), orphaning the storage object forever.
  Same fix applied to the `RerunJob` UPDATE.
- **Sweeper now reaps stale `pending` rows** older than the grace
  window. Closes the leak path where a gRPC drop or `SignedPutURL`
  failure mid-batch left pending rows that the partial unique index
  would then refuse to overwrite on the agent's next attempt.
- **`RequestArtifactUpload` dedupes paths and inserts atomically.**
  `dist`, `dist/`, `dist` in the same request now produce ONE
  ticket (first-occurrence shape wins for round-tripping back to
  the agent), and the per-batch insert uses
  `InsertPendingArtifactsBatch` so a mid-loop failure rolls back
  cleanly instead of leaking half a batch of pending rows.
- **Agent uploader dedupes BEFORE the RPC** (round 3). The
  server-side dedupe alone broke the agent's
  `len(tickets) == len(paths)` check: server returned 1 ticket
  for `[dist, dist/, dist]`, agent refused the response as
  malformed. Agent now dedupes by canonical form before the RPC
  AND the length check compares against the deduped count.
- **Migration backfill clears `pinned_at`** on retired duplicates
  (round 3). The runtime retire path already does this, but the
  in-migration UPDATE didn't — leaving a pinned legacy duplicate
  as `status='deleting'` / `deleted_at NOT NULL` / `pinned_at
  NOT NULL`, invisible to the lookup AND skipped by the sweeper's
  `pinned_at IS NULL` guard.
- **Migration takes `LOCK TABLE artifacts IN SHARE MODE`** (round
  4). Rolling-upgrade safety: kubernetes keeps the old pod
  serving RequestArtifactUpload until the new pod passes readiness,
  so without the lock an old-pod insert between dedupe and
  CREATE UNIQUE INDEX could plant a fresh duplicate the index then
  refuses, trapping the operator in a half-upgraded cluster. SHARE
  blocks writes (queued, not failed) while letting reads through;
  the window is sub-second on realistic deployments.
- **Parser dedupes artifact paths by canonical form** (round 4).
  `paths: [dist, dist/]` + `optional: [dist/, screenshots]` used to
  produce a job assignment with both `dist` and `dist/` in
  ArtifactPaths — agent-side dedupe collapsed the required batch,
  but the optional batch then tried to insert `dist/` (which the
  store canonicalizes to `dist`), hit the unique index, the txn
  rolled back, and `screenshots` was lost as collateral. Parser
  dedupe means the wire shape carries a clean (canonical-unique,
  cross-list-deduped) separation before the agent ever sees it.
- **`BuildAssignment` also dedupes at dispatch** (round 5). The
  parser dedupe runs at `apply` time, but `run.Definition` is the
  persisted snapshot from whatever release applied the pipeline.
  Pre-fix pipelines living in the DB before upgrade still carried
  the raw duplicates; dispatching them re-opened the cross-list
  collision the parser dedupe was supposed to close. Deduping in
  `BuildAssignment` covers any persisted definition regardless of
  apply-time release.

### Schema

- Partial unique index `idx_artifacts_jobrun_path_active` (00035)
  with in-migration backfill (path normalization + duplicate
  retirement).

## v0.4.33 — 2026-06-01

Closes [issue #2](https://github.com/klinux/gocdnext/issues/2) — python
plugin re-resolved the venv on every job and stripped PEP 621 extras
(ruff/mypy/pytest under `[project.optional-dependencies].dev`), making
the install-once-reuse-N pattern decorative. Three new plugin inputs:

- **`extras`** (comma/space-separated string) — `extras: dev, test`
  enables those extras at install time. uv → repeated `--extra X`,
  poetry → `--extras "X Y"`, pip → `pip install -e ".[X,Y]"` after
  the requirements file. Pipeline `with:` is `map[string]string`,
  so the value is a single string, not a YAML list.
- **`all-extras`** (bool) — uv/poetry `--all-extras`. pip has no
  equivalent; honoured as a no-op + warn so multi-manager pipelines
  don't break on the pip leg.
- **`no-install`** (bool) — skip the dependency sync, trust the
  `.venv/` already in the workspace. `rewrite_venv_shebangs` +
  `activate_venv` still run so an artifact-restored venv from an
  upstream install job is immediately usable. Manager-agnostic.

The combination closes the original symptom: a `install` job syncs
with `all-extras: true` and exposes `.venv/` as an artifact; downstream
`ruff`, `pytest`, `mypy` jobs declare `no-install: true` and consume
the venv without re-resolving. No more `--all-extras` workarounds in
every `uv run` command, and the artifact transfer actually saves work.

Refuses `all-extras: true` + `extras: [...]` together (ambiguous) and
refuses `no-install: true` when `.venv/` is missing (with a hint to
add it to `needs_artifacts`).

Doc additions in `plugins/python/plugin.yaml`:
- new example "install once, reuse across jobs" demonstrating the
  fan-out pattern with `all-extras` + `no-install`.
- new example "install with explicit extras (not all)" for the
  `extras: dev, test` variant.

## v0.4.32 — 2026-06-01

Closes [issue #4](https://github.com/klinux/gocdnext/issues/4) — operator
visibility: "I pushed a commit and the runs tab shows nothing / a
phantom-running pipeline blocks all subsequent pushes". Three distinct
silent paths fixed; the schema and control-plane invariants around the
register/dispatch/reaper cycle hardened against the data corruption the
operator-visibility gap was masking.

### HIGH — stuck-running rows & their cascade

The reaper's `INNER JOIN agents` made NULL-agent `running` rows invisible
forever; combined with the serial-concurrency gate's silent "leaving
queued" log, a single phantom-running job_run permanently froze every
subsequent push on the same pipeline. Fix is a stack of small invariants
that close every overtaking-race we could find:

- `ListStaleRunningJobs` switched to `LEFT JOIN` + a second category
  catching `agent_id IS NULL AND (started_at IS NULL OR < staleness)`
  rows. Manual DB scrub or future regressions that null agent_id no
  longer create unreapable phantoms.
- **Register-fence**: when an agent re-Registers (k8s pod restart, OOM
  + supervisor retry), `ReclaimAgentJobs` requeues every still-running
  row attributed to it BEFORE the new session is published. Without
  this, the prior process's MarkAgentSeen kept the row fresh and the
  reaper skipped it forever. Snapshot CAS (`expected_agent_id`,
  `expected_attempt`) prevents the fence from clobbering healthy rows
  that already moved on.
- **Reaper-fence**: ReclaimStaleJobs now uses `notify=false`,
  `Reaper.Sweep` revokes affected agents' in-memory sessions, THEN
  fires the coalesced NotifyRunQueued. Without the fence ordering, the
  scheduler could wake on the NOTIFY and redispatch the just-requeued
  job to the SAME stale session.
- **`session_generation`** (new `agents` column, migration 00033): a
  per-agent monotonic int set on every Register, captured into the
  in-memory `Session` at construction time and used as CAS predicate
  by `MarkAgentOffline` AND `FenceStaleSession`. Defends against the
  three subtle races: (a) old defer's offline mark clobbering a
  successor's online row, (b) reaper revoking a freshly-registered
  successor session, (c) data race on `Session.Generation` (field now
  unexported + immutable post-construction).
- **Snapshot-CAS on every state-changing path**: `CompleteJob`,
  `ReclaimJobForRetry`, `FailStaleJobAtMax`, `WriteTestResults`, new
  `BulkInsertLogLinesForJob`, new `RecordAssignmentCAS` on dispatch.
  A late JobResult / log / test-results batch from a revoked session
  whose job has been redispatched will fail the CAS instead of
  corrupting the new attempt's row.
- **Log batcher**: captures `(attempt)` at receive-time, groups flush
  by `(jobID, attempt)`, calls `BulkInsertLogLinesForJob` per group.
  Fast-finishing jobs no longer lose their tail when `ClearAssignment`
  fires between push and flush.
- **`test_results` cleared on retry/rerun**: matches log-line
  semantics so a retried job doesn't surface the prior attempt's
  results in the Tests tab.

### Operator-visibility surfaces (the original issue)

- **`runs.queue_reason`** (new column, migration 00034): when the
  serial-concurrency gate fires, the scheduler stamps
  `serial-busy:<predecessor-run-id>` on the queued run. Exposed in
  the run-detail and run-list APIs as `queue_reason`. UI can render
  "waiting on #N" instead of a status-only badge.
- **Webhook fan-out logs dedup**: when `InsertModification` finds an
  existing row and skips run creation, fanout now logs Info with
  `pipeline_id`, `delivery`, `revision`, `branch`. Resolves "I pushed
  and nothing happened" being grep-invisible.

### Other observability

- Reaper logs `fenced`, `fence_no_session`, `fence_skipped_generation_changed`
  counters per sweep. New `FenceResult` enum distinguishes the three
  outcomes — "no session" (stale process already gone) is fundamentally
  different from "generation changed" (successor raced ahead).
- Partial index `idx_job_runs_running_agent` (migration 00032) for
  the fence hot path.

### Schema

- `agents.session_generation BIGINT NOT NULL DEFAULT 0` (00033)
- `runs.queue_reason TEXT` (00034)
- Partial index on `job_runs (agent_id) WHERE status='running'` (00032)

### Notes

- 12 rounds of adversarial review went into this cut. See PR for the
  per-round race walk if you want the full archaeology.
- SSE log-tail vs DB-persistence: the receive-time gate closes the
  big window (stale session pushing after revoke), but a small window
  remains between SSE publish and the batcher's CAS flush — tailers
  may briefly see lines the DB later drops via `ErrSnapshotStale`.
  Closing it completely would mean publishing only post-CAS
  (+200ms latency floor) or tagging events with `(attempt, generation)`
  for downstream filtering — deliberately deferred.

## v0.4.31 — 2026-05-30

### Fixes

- **`Failed to spawn: ruff` STILL happened after v0.4.30.** v0.4.30
  rewrote `.venv/bin/*` script shebangs correctly, but the plugin
  still ran `source .venv/bin/activate` afterward — and the activate
  script hardcodes the venv's absolute path at install time:
  ```bash
  VIRTUAL_ENV="/install-job/.../.venv"
  PATH="$VIRTUAL_ENV/bin:$PATH"
  ```
  Sourcing that in the consumer job poisoned both env vars with
  the install job's workspace path. When the user's command was
  `uv run ruff …`, uv resolved `ruff` via `$VIRTUAL_ENV/bin/ruff`,
  hit the nonexistent install-job path, and surfaced the same
  ENOENT as before. The "VIRTUAL_ENV does not match" warning we
  kept seeing was uv telling us exactly this — we just hadn't
  acted on it.

  Replace `source .venv/bin/activate` with a small in-process
  `activate_venv` helper that does the same env mutations
  (VIRTUAL_ENV, PATH prepend, unset PYTHONHOME) but uses the
  CURRENT `$PWD/.venv` path. Three branches (uv, poetry, pip) all
  go through the helper now. Idempotent + ~3 lines + zero IO.

  Together with v0.4.30's shebang rewrite, the install → lint/test
  artifact handoff should finally just work for the uv manager.

## v0.4.30 — 2026-05-30

### Fixes

- **`Failed to spawn: ruff/mypy/...` STILL happened after v0.4.29.**
  v0.4.29 added `uv venv --relocatable` but that flag only makes
  the `activate` script portable — it does NOT change the shebangs
  of entry-point scripts (`bin/ruff`, `bin/mypy`, etc.), which pip/uv
  write at install time pointing at the venv's interpreter path:
  ```
  #!/workspace/<install-job>/.../.venv/bin/python
  ```
  When the consumer job extracted the .venv via artifact, kernel
  exec of those scripts ENOENT'd on the now-stale interpreter
  path. `uv sync` only re-installed packages whose source changed
  (the editable workspace package), so it didn't regenerate the
  scripts. The previous fix's `uv venv --relocatable` was also a
  no-op on the consumer side because `.venv` already existed (from
  artifact extract), so the `[ ! -d .venv ]` guard skipped it.

  Real fix: `rewrite_venv_shebangs` helper runs in each python
  plugin invocation after dep install. Walks `.venv/bin/*`, finds
  scripts whose first line is `#!...python...`, and substitutes
  the shebang with the consumer job's own `$PWD/.venv/bin/python`.
  Idempotent — if the shebang already matches, the substitution
  writes the same line back. Fast (~30 entry-point scripts per
  typical venv, microseconds each).

  Applies to all three branches: `uv`, `poetry`, `pip`. Same root
  cause across them. Previous v0.4.29's `--relocatable` line
  removed from the uv branch — it was misleading dead code.

## v0.4.29 — 2026-05-29

### Fixes

- **Downstream jobs failed with `Failed to spawn: ruff / No such
  file or directory` when consuming a `.venv/` artifact from an
  upstream install job.** Root cause: python venvs are
  non-relocatable by default. The install job's `uv sync` created
  `.venv/bin/ruff` (and every other entry-point script) with a
  hardcoded shebang pointing at its own workspace:
  ```
  #!/workspace/<install-job-uuid>/.../services/core/.venv/bin/python
  ```
  The artifact carried that shebang verbatim. The test/lint job
  extracted into a different `/workspace/<test-job-uuid>/...` and
  the kernel returned ENOENT trying to exec the now-stale
  interpreter path. (uv's "VIRTUAL_ENV ... will be ignored"
  warning was the first clue — it only re-installed the editable
  package, not the script shebangs.)

  Fix: plugin pre-creates the venv with `uv venv --relocatable
  .venv` before calling `uv sync`, which writes
  `#!/usr/bin/env python` shebangs. The artifact-shipped scripts
  now spawn the consumer job's interpreter correctly without any
  pipeline-side workaround. Skip when `.venv` already exists so
  a caller-provided venv isn't blown away.

  Note: this only helps the `uv` manager branch. Poetry doesn't
  expose a relocatable-venv flag; the pip branch uses `python -m
  venv` which doesn't either. For those, the right pattern stays:
  share the package-manager cache via `cache:` and let each job
  sync into its own venv (~few seconds when wheels are cached).

## v0.4.28 — 2026-05-29

### Fixes

- **Many concurrent jobs → UI stuck at "running" even after cancel.**
  The agent's outbound gRPC channel was a single 256-slot buffer
  feeding all message kinds (logs, results, heartbeats). With a
  fleet of parallel jobs spamming log lines, the buffer filled,
  `sendOutbound` blocked the producer, and the K8s engine's
  `streamLogs` goroutine wedged inside an `emit` call. With that
  goroutine wedged the engine couldn't return from `RunScript`,
  the runner never reached `sendResult`, and `cancel` could only
  flip the run row — never the jobs, because the agent never
  acknowledged the cancellation.

  Two-tier delivery policy now: LogLine messages are non-blocking
  (dropped silently when outbound is full, counted, and surfaced
  via a 30s WARN tick so operators see the back-pressure) while
  JobResult / ArtifactClaim / Progress / Pong / TestResults stay
  blocking. Buffer also grew from 256 to 4096 so genuine bursts
  don't immediately exercise the drop path.

  Dropping a log line is a bad operator UX trade — losing the
  JobResult is catastrophic. With this split a stalled server
  consumer or a particularly chatty job degrades to "missed some
  log lines" instead of "the pipeline is stuck forever".

- **Artifact extraction refused python venv symlinks** (`bin/python
  → /usr/local/bin/python3.12`), breaking the install →
  lint/test artifact handoff pattern. The blanket "no absolute
  symlinks" check was too coarse — the venv symlink is intentional
  and the consumer downstream needs it as-is to find the
  interpreter.

  Allow absolute symlinks. Defend the historical concern (tar's
  symlink-then-write CVE class — symlink `evil → /etc/passwd`
  followed by a regular file at the same path clobbers
  `/etc/passwd`) with `O_NOFOLLOW` on file opens, so a malicious
  producer's permissive symlink can't be weaponised into an
  arbitrary file write. Relative symlinks still validated to
  resolve inside the dest tree.

  Test coverage: `TestUntarGz_AllowsAbsoluteSymlinks` (venv-style
  round-trip) + `TestUntarGz_RefusesToFollowSymlinkForFileWrite`
  (CVE-class regression cover with a sentinel outside dest).

## v0.4.27 — 2026-05-29

### Fixes

- **`bash -lc "${PLUGIN_COMMAND}"` and `sh -c "${spec.Script}"`
  failed with `bash: - : invalid option` when the user-supplied
  command literal started with a dash.** Reproduction the user
  hit: a pipeline written as
  ```yaml
  with:
    command: -m uv sync --frozen
  ```
  expanded to `bash -lc "-m uv sync --frozen"`; bash's `-c` flag
  doesn't stop option parsing on the next arg, so the leading `-m`
  was interpreted as another (invalid) bash flag and the
  command-string never ran.

  Fix everywhere user-controlled command text reaches a shell `-c`:
  insert the canonical `--` end-of-options marker between `-c` and
  the command string.
  - `plugins/python/entrypoint.sh`: all four `exec bash -lc` calls
    (poetry / uv / pip / none branches).
  - `agent/internal/engine/kubernetes.go`: task container
    `Command: ["sh", "-c", "--", spec.Script]`.
  - `agent/internal/engine/docker.go`: `docker run … sh -c -- "$cmd"`.
  - `agent/internal/engine/shell.go`: `exec.CommandContext("sh",
    "-c", "--", spec.Script)`.

  With `--`, a literal `-m foo` now reaches the shell as the
  command string and fails (correctly, much more clearly) with
  `sh: line 1: -m: command not found` — actionable error for the
  YAML author instead of bash's argv-parsing confusion.

## v0.4.26 — 2026-05-29

### Fixes

- **Keycloak/OIDC login redirected to the in-cluster service URL
  after the IdP callback** (e.g. `http://gocdnext-gocdnext-server:
  8153/auth/login/keycloak?next=%2F`), unreachable from the
  user's browser. Two pages built the login href as
  `${env.GOCDNEXT_API_URL}/auth/login/<provider>` — but
  `GOCDNEXT_API_URL` is the in-cluster service hostname meant for
  SSR fetches inside the web pod, NOT for the browser. Replaced
  with a relative `/auth/login/<provider>` href in both
  `app/login/page.tsx` and the sidebar; the ingress already fronts
  both the web pod and the gocdnext-server pod under the public
  hostname (e.g. gocdnext.example.com), so the browser hits the
  right path on the right host without any env wiring. Dropped
  the now-unused `loginBase` prop from `AppSidebar` /
  `SidebarUserMenu` and the debug-only "via <provider> · <url>"
  footer text that was leaking the internal hostname.

## v0.4.25 — 2026-05-29

### Fixes

- **`gocdnext/python` plugin: uv branch STILL failed with `bash: -
  : invalid option` after v0.4.23.** uv 0.5.5 mangles `-l` even
  with the `--` separator (clap quirk we couldn't talk around).
  Replaced `uv run -- bash -lc "..."` and `poetry run -- bash -lc
  "..."` with manual venv activation (`source .venv/bin/activate`
  then `exec bash -lc`) — same pattern the pip branch has always
  used. The wrapper-vs-venv distinction was never necessary;
  removing it sidesteps the whole class of argv-mangling bugs
  across uv/poetry CLI versions.

### Features

- **Trivy plugin caches its CVE database across runs.** Default
  `TRIVY_CACHE_DIR=.cache/trivy` (PWD-relative) so a `cache:
  [{ key: trivy-db, paths: [.cache/trivy] }]` block in the pipeline
  persists the ~50 MB DB blob. Trivy still verifies freshness on
  every run (default 24h policy) — caching just turns the cold-path
  download into a HEAD-only freshness check on warm runs. New
  `skip_db_update: true` knob for fully offline / air-gapped
  runners that need to skip the HEAD too.

- **Gitleaks plugin prints findings inline instead of just the
  count.** Default `verbose: true` now passes `--verbose` so each
  leak's file:line + rule + redacted secret hits stderr as it's
  discovered. Previously the operator saw only "leaks found: 13"
  and had to dig through a separately-shipped JSON report. New
  `redact: 75` default masks 75% of the secret body in the inline
  output (leaves prefix/suffix visible for identification without
  leaving the key in plaintext). Override `redact: 0` to disable
  masking (DANGEROUS — prints the secret) or `redact: 100` to
  fully mask.

- **Log viewer renders ANSI escape codes (foreground colours +
  bold).** Tools like gitleaks/trivy/go-test emit ANSI SGR codes
  to highlight warnings (yellow), errors (red), and informational
  prefixes (gray). Previously the codes rendered as literal text
  noise (`[90m4:54PM[0m`). The viewer now parses the SGR
  sequences and maps them onto the same tailwind palette
  `classifyLine` already uses (red-500/amber-500/emerald-500/
  cyan-500/blue-500/fuchsia-500), so a tool-coloured ERR matches
  our own error tint. Scope is narrow: foreground codes 30–37 +
  90–97, bold (1), reset (0/22/39). Backgrounds, italics, blink,
  underline, and 256-colour / truecolour are silently dropped —
  they'd dilute scan-ability without adding signal. Test
  coverage in `components/runs/log-viewer.test.tsx`.

## v0.4.24 — 2026-05-29

### Fixes

- **K8s engine sent `svc.Command` into `Container.Command` instead
  of `Container.Args`, shadowing the image's ENTRYPOINT.** A
  pipeline declaring
  ```yaml
  services:
    - name: postgres
      image: postgres:16-alpine
      command: ["-c", "fsync=off"]
  ```
  failed at containerd-create time with `exec: "-c": executable
  file not found in $PATH` because the K8s API was told to run
  `-c fsync=off` as the entrypoint instead of the image's own
  `docker-entrypoint.sh -c fsync=off`. Docker engine masked this
  because `docker run image -c fsync=off` correctly appends the
  args to the image's ENTRYPOINT.

  Fix: `svc.Command` now populates `Container.Args` (the
  K8s-equivalent of Docker's CMD), leaving `Container.Command`
  empty so the image's ENTRYPOINT runs. Matches docker engine
  semantics exactly.

  Regression cover: `TestEnsureServices_CommandLandsInArgsNotCommand`
  asserts the right slot is used; the generic happy-path test now
  also fails if any service pod has a populated `Command`.

## v0.4.23 — 2026-05-29

### Fixes

- **`gocdnext/python` plugin with `manager: uv` failed with `bash: -
  : invalid option` after `uv sync` succeeded.** Root cause: `uv
  run bash -lc "${PLUGIN_COMMAND}"` lets uv consume the `-l` flag
  as one of its own (uv 0.5+ treats unknown short flags before the
  command name ambiguously), leaving bash invoked as `bash c
  "command"` — bash then complains about the bare `c` and the bare
  `-` it sees in the residual argv. Fix is the canonical
  shell-passthrough form: `uv run -- bash -lc "${PLUGIN_COMMAND}"`,
  the `--` separator makes everything after it the verbatim
  command. Same fix applied to the `poetry run` branch for
  consistency (poetry handles it today but the `--` form is
  defensive against future poetry CLI changes).

## v0.4.22 — 2026-05-29

### Fixes

- **Plugin scripts hardcoded `/workspace/` as a prefix for every
  user-supplied path, breaking every job on the Kubernetes engine.**
  Symptoms in the wild:
  - `gocdnext-python: line 28: cd: /workspace/services/core: No such
    file or directory` when `working_dir: services/core` was set.
  - `gitleaks: failed scan directory` with `stale NFS file handle`
    errors across dozens of paths because `gitleaks detect --source
    /workspace/.` was walking the entire PVC root, picking up files
    from OTHER concurrent jobs in the same namespace as their
    workspaces were torn down.

  Root cause: the Docker engine bind-mounts `spec.WorkDir` to
  `/workspace` inside the container, so `/workspace/$X` resolves
  to checkout-relative. The Kubernetes engine mounts the whole PVC
  at `/workspace` and sets `WorkingDir: /workspace/<run>/<job>/src/
  <hash>`, so `/workspace/$X` resolves to PVC-root, escaping the
  job's checkout and (worse) reading other jobs' state.

  Fix touches 29 plugin entrypoints. All hardcoded `/workspace/`
  prefixes for user-input paths (PLUGIN_PATH, PLUGIN_CONFIG,
  PLUGIN_WORKING_DIR, PLUGIN_REPORT, PLUGIN_VAR_FILE,
  PLUGIN_SETTINGS, PLUGIN_KUBECONFIG, file/dest paths in s3/nexus/
  artifactory, etc.) are dropped — the paths now resolve relative
  to the container's WorkingDir, which both engines set to the
  checkout dir. Works identically under both runtimes.

  Cache-dir defaults (`PIP_CACHE_DIR`, `GOMODCACHE`, `CARGO_HOME`,
  `MAVEN_LOCAL_REPO`, etc.) also dropped the `/workspace/` prefix
  so they sit next to the project being built, matching what a
  `cache: { path: .cache/pip }` block expects. Caches in plugins
  that have a working_dir (`python`, `rust`) had their export moved
  to AFTER `cd "${WORKING_DIR}"` so a sub-project's caches land
  next to the sub-project, not at the monorepo root.

  Plugins with a leading `cd /workspace` (go, gradle, maven, node,
  golangci-lint, buf, helm, kustomize, lighthouse-ci, release-notes,
  github-release, tag) had it removed entirely — the container's
  WorkingDir is already the right place, and `cd /workspace` was
  actively escaping into the PVC root on K8s.

  ssh plugin's `cd /workspace 2>/dev/null || true` fallback was a
  symptom of the same confusion — removed; the default no-op
  (stay in WorkingDir) is correct.

## v0.4.21 — 2026-05-29

### Features

- **Kubernetes engine now wires pipeline services as separate pods
  per service (Woodpecker-style) with `hostAliases` on the task pod
  resolving each declared service name to its pod IP.** v0.4.20
  fail-loud rejected services on the k8s engine because the runner
  was hardcoded to the docker-network path; this release plumbs a
  proper `engine.EnsureServices` contract every engine implements.
  YAML stays identical (`services: { postgres: { image: postgres:16 }
  }`) — the script reaches `postgres:5432` exactly as it does under
  the docker engine, just resolved via `/etc/hosts` (zero DNS
  latency) instead of docker DNS.

  Why pod-per-service + hostAliases rather than sidecars or k8s
  Service objects:
  - Sidecars share the pod's network namespace, which forces every
    service onto the same lifecycle as the task — a restarting
    sidecar takes the task down with it. Pod-per-service decouples
    them and matches the Woodpecker mental model.
  - K8s Service objects would require either declaring ports in the
    YAML (we don't) or wrestling with headless-Service DNS, name
    collisions across concurrent jobs in the same namespace, and
    extra RBAC for `services.create`. HostAliases on the task pod
    sidesteps all of that: no Service objects, no extra RBAC, no DNS
    lookup on the hot path.

  Implementation:
  - `engine.Engine` gains `EnsureServices(ctx, services, jobID, log)
    (ServicesWireup, error)` — docker returns `{Network: ...}`, k8s
    returns `{HostAliases: ...}`, shell errors loud, contract makes
    cleanup non-nil and safe to call even on partial startup.
  - Pod naming `gocdnext-svc-<jobshort>-<svcname>` so an operator can
    `kubectl get pods -l gocdnext.io/job=<id>` and see every backing
    pod for a job.
  - Service names validated against a strict DNS-1123 charset (max
    32 chars) to keep pod-name length under the 63-char limit and
    block argv-injection paths through pipeline YAML.
  - PodIPs collected in parallel via a `sync.WaitGroup` + buffered
    errChan with first-error-cancels-the-rest semantics — image
    pulls dominate startup, serialising waits would multiply latency
    by the number of services.
  - Cleanup uses `context.Background()` so it survives the runner's
    ctx cancel (typical reason cleanup runs) and force-deletes
    (`gracePeriodSeconds: 0`) to avoid the 30s graceful-shutdown lag
    between job end and pod-IP recycling.

  Test coverage in `agent/internal/engine/kubernetes_services_test.go`:
  noop on empty, rejects empty jobID / bad names / duplicate names /
  empty image, builds correct pods + hostAliases + labels, cleanup
  runs after caller-ctx cancel, timeout cleans up started pods.

## v0.4.20 — 2026-05-29

### Fixes

- **Webhook only triggered ONE pipeline per push when several
  shared a fingerprint.** A project with N pipelines watching the
  same (repo, branch) creates N material rows with the same
  fingerprint (materials are uniqued on `(pipeline_id, fingerprint)`,
  not on `fingerprint` alone). `FindMaterialByFingerprint` was a
  `:one LIMIT 1` query with no `ORDER BY`, so it returned an
  arbitrary single row and the other pipelines silently never
  fired. Which one "won" changed across DB resets because the heap
  scan order changed.

  The store query becomes `FindMaterialsByFingerprint :many ORDER
  BY pipeline_id` and the three webhook entry points (push,
  pull_request, multi-provider) iterate every match. Each
  pipeline's modification dedup stays in place independently —
  one bad replay on pipeline A doesn't block pipeline B's run.
  Per-pipeline run-creation errors are logged but don't fail the
  delivery; only when EVERY pipeline errors does the response go
  500 (so the provider retries).

  Wire shape changed: the 202 body now carries `runs: [{run_id,
  run_counter, pipeline_id, material_id}, ...]` instead of the
  pre-fix top-level `run_id` / `run_counter`. The pull_request
  path also pre-filters materials by the per-material
  `events: [pull_request]` opt-in so push-only pipelines stay
  push-only even when they share the base ref.

- **Services on the kubernetes engine failed with a cryptic
  `docker network create: exit status 1`.** The runner's
  `startServices` unconditionally shelled out to `docker` even
  when the agent's engine was kubernetes or shell — those have
  no docker socket in the task container. The error misled the
  operator into chasing docker / DinD wiring instead of the real
  gap (services aren't yet wired for non-docker engines).

  Pre-flight check now refuses the run with a clear
  "services: %d declared but agent engine is %q — only the docker
  engine wires services today" before any `docker` call. Proper
  kubernetes sidecar implementation is a separate PR.

## v0.4.19 — 2026-05-29

### Fixes

- **AWS credentials now reach the BuildKit container.** Tell-tale of
  the bug: `403 Forbidden, RequestID: , HostID: , api error
  Forbidden` — empty RequestID/HostID because no GCS round-trip
  ever happened. BuildKit's S3 cache backend gave up at credential
  resolution. The plugin had `AWS_ACCESS_KEY_ID` /
  `AWS_SECRET_ACCESS_KEY` in its own env (injected by the runner
  profile's `secrets:` list) but BuildKit runs in a SEPARATE
  container spawned by `docker buildx create`; nothing crossed
  the boundary except what we explicitly passed via `--driver-opt
  env.X=Y`. v0.4.16 propagated the checksum opt-out env vars;
  v0.4.19 also propagates `AWS_ACCESS_KEY_ID`,
  `AWS_SECRET_ACCESS_KEY`, and `AWS_SESSION_TOKEN` (when present)
  whenever the cache backend is `bucket`. Other cache backends
  (`registry`, `inline`) don't need AWS env and the plugin keeps
  the BuildKit env clean for them.

## v0.4.18 — 2026-05-29

### Fixes

- **`gocdnext/buildx` plugin pins a newer BuildKit when targeting
  non-AWS S3 cache.** v0.4.16 set
  `AWS_REQUEST_CHECKSUM_CALCULATION=when_required` on the BuildKit
  container via `--driver-opt env.X=Y`, but BuildKit's stable image
  `moby/buildkit:buildx-stable-1` (v0.18.x) ships an aws-sdk-go-v2
  predating the v1.30 release that learned to read those env vars —
  so the opt-out was a no-op and the GCS interop request still went
  out with checksum headers + failed signature validation. The
  plugin now auto-pins `moby/buildkit:v0.20.2` when a non-AWS
  endpoint is detected; operators can override the image
  globally via `PLUGIN_BUILDKIT_IMAGE` in `with:` (in case the
  pinned version regresses upstream).

## v0.4.17 — 2026-05-29

### Fixes

- **Runner profile edits no longer require re-typing every secret.**
  The old "full-replace semantics" contract erased any secret the
  UI didn't re-send with a fresh plaintext value, forcing the admin
  to choose between the confusing "REMOVED because…" confirm and
  re-typing every credential to change one env var. The server now
  honours `__GOCDNEXT_SECRET_PRESERVE__` as a per-key value: it
  resolves the sentinel against the row's current ciphertext,
  keeping that secret untouched. Sentinels for keys that don't
  exist are dropped (covers the race where another admin deletes
  the secret between form load and save). The UI sends the
  sentinel for existing rows the admin didn't touch and drops the
  confirm dialog entirely.

- **Secret dialog blew the modal out of the viewport on long
  values.** A long single-line paste (kubeconfig, big base64) made
  the textarea expand horizontally and pushed the footer buttons
  off-screen. Added `break-all` on the textarea so unbroken strings
  wrap, `max-h-[40vh] overflow-y-auto` so very long values scroll
  inside, and a `maxLength={64 * 1024}` mirror of the server cap so
  the wire round-trip fails locally with the same shape. Dialog
  itself gains `max-h-[90vh] overflow-y-auto` for the same reason.

- **Cleaner 413 on oversized secret submit.** Server-side handler
  used to surface `MaxBytesReader` overflow as a generic
  `400 invalid json: http: request body too large`. Now it returns
  `413 secret value too large — cap is 64 KiB`.

## v0.4.16 — 2026-05-29

### Fixes

- **`gocdnext/buildx` cache against GCS / MinIO / R2 failed with
  `SignatureDoesNotMatch` (often surfaced as 403).** Recent
  aws-sdk-go-v2 (used internally by BuildKit) sends
  `x-amz-checksum-*` headers on PutObject by default; non-AWS
  S3-compatible endpoints don't recognise those headers, include
  them in the v4 canonical request, and the signature check fails.
  The plugin now pre-detects non-AWS endpoints (BACKEND=gcs/gs OR
  any custom GOCDNEXT_LAYER_CACHE_ENDPOINT) and propagates
  `AWS_REQUEST_CHECKSUM_CALCULATION=when_required` +
  `AWS_RESPONSE_CHECKSUM_VALIDATION=when_required` into the
  BuildKit container via `docker buildx create --driver-opt env.*=*`.
  Native AWS S3 cache stays on the default behaviour — checksums
  there improve integrity and AWS accepts them.

## v0.4.15 — 2026-05-29

### Features

- **`gocdnext/buildx` cache: GCS-via-interop shorthand.** BuildKit
  has no native gcs cache type, but GCS speaks S3 protocol through
  its interop endpoint. The buildx plugin now translates
  `GOCDNEXT_LAYER_CACHE_BACKEND=gcs` (or `gs`) into
  `type=s3,endpoint_url=https://storage.googleapis.com,region=auto`
  automatically. HMAC credentials must come in via the runner
  profile / job secrets as `AWS_ACCESS_KEY_ID` + `AWS_SECRET_ACCESS_KEY`
  (BuildKit reads them under those names regardless of provider).
  Missing HMAC keys fail loud at plugin boot with a clear
  "cache: gcs backend requires AWS_ACCESS_KEY_ID + AWS_SECRET_ACCESS_KEY"
  instead of producing a cryptic IMDS lookup failure inside the
  build.

## v0.4.14 — 2026-05-29

### Changes

- **Agent infers `WorkspaceRoot` from the engine choice** — v0.4.13
  added `GOCDNEXT_WORKSPACE_ROOT` as a required env, but two env
  vars that must agree (`GOCDNEXT_WORKSPACE_ROOT` and
  `GOCDNEXT_K8S_WORKSPACE_PATH`) is exactly the misconfig trap a
  default should eliminate. The agent now picks the right path on
  its own:

  | Engine | WorkspaceRoot |
  |---|---|
  | shell, docker, unset | `/tmp/gocdnext-workspace/` (runner default) |
  | kubernetes | `GOCDNEXT_K8S_WORKSPACE_PATH` (REQUIRED — boot fails loud when missing) |

  `GOCDNEXT_WORKSPACE_ROOT` stays available as an explicit override
  for operators who mount the PVC at a non-default path; the chart
  exposes it via `agent.workspace.rootOverride` and no longer sets
  it by default.

## v0.4.13 — 2026-05-29

### Fixes

- **Workspace was on the agent's local fs, invisible to job pods**
  — `runner.Config.WorkspaceRoot` defaulted to `/tmp/gocdnext-workspace/`
  on the agent pod's ephemeral disk. Job pods (the docker buildx
  plugin and any other k8s-engine task) mount the workspace PVC at
  `/workspace` but receive `WorkingDir = /tmp/gocdnext-workspace/...`
  pointing at a path that doesn't exist in their filesystem. `docker
  buildx build .` then sends an empty context to DinD and buildx
  fails with `ERROR: resolve : lstat <first-path-component>: no such
  file or directory` (the daemon sees an empty tar and can't find
  the Dockerfile's leading directory).

  The shell engine "worked" because shell tasks run on the agent
  directly via `os/exec`, so they hit the same local fs the runner
  wrote to. Any docker / k8s engine task with a non-trivial
  Dockerfile path hit the bug.

  Wires `GOCDNEXT_WORKSPACE_ROOT` env into `rpc.Config.WorkspaceRoot`;
  chart sets it to `agent.workspace.mountPath` (default `/workspace`)
  so the agent + every spawned job pod share the same PVC view of
  the cloned source. Shell-engine deployments leave it unset and
  keep the `/tmp` behaviour.

## v0.4.12 — 2026-05-29

### Fixes

- **`gocdnext/buildx` plugin** — four hardening fixes on the entrypoint:
  - **Default `PLUGIN_PLATFORMS` flips to `linux/amd64`**. Multi-arch
    via QEMU emulation on amd64 runners adds 3-5x build time and
    needs a privileged `docker run` for binfmt that
    PodSecurity-strict clusters reject. Declare
    `platforms: linux/amd64,linux/arm64` in `with:` to opt back in.
  - **Binfmt only when actually cross-building.** The plugin now
    detects host arch (`uname -m`) and skips `tonistiigi/binfmt`
    when every target platform matches the host. Saves ~15s + one
    privileged container per build on the common amd64-only case.
  - **All `PLUGIN_*` inputs trimmed.** A YAML `|` block-scalar
    leaves a trailing newline on the value (`platforms: |\n  linux/amd64\n`
    → `linux/amd64\n`), which buildx then parses as a single
    platform whose name has a trailing newline. Symptom was
    `ERROR: resolve : lstat platform: no such file or directory`
    miles away from the cause.
  - **Final `docker buildx build` invocation echoed verbatim**
    (via `printf %q`) before execution. Cryptic buildx errors now
    come with the exact argv next to them — no `set -x` ceremony
    needed to diagnose stray-whitespace inputs.

## v0.4.11 — 2026-05-29

### Features

- **CI_* built-in variables** exposed to every job — `CI_BRANCH`,
  `CI_COMMIT_SHA`, `CI_COMMIT_SHORT_SHA`, `CI_RUN_COUNTER`,
  `CI_RUN_ID`, `CI_PIPELINE_ID`, `CI_PROJECT_ID`, `CI_JOB_NAME`,
  plus the `CI=true` / `GOCDNEXT=true` markers that recipe ports
  from Drone / GitLab / Woodpecker check. Drawn from the
  `RunForDispatch` at dispatch time (deterministic across replays
  via sorted material-uuid pick), absent when the run has no
  revision so substitution can fail-fast instead of producing
  `myapp:1.7.`-style empty interpolations.

- **`${VAR}` shell-style substitution in plugin `with:` values** —
  the docs (and every plugin recipe ported from another platform)
  reference CI built-ins as `${CI_COMMIT_SHORT_SHA}`. Pre-fix, that
  literal token reached `docker buildx build` and failed with
  `invalid reference format`. Substitution is SOFT (unknown names
  pass through verbatim) so a legitimate `${HOME}` in a setting
  still gets shell-expanded at container runtime — only `${{ NAME }}`
  stays hard-fail-on-unknown.

## v0.4.10 — 2026-05-29

### Fixes

- **Plugin images cached as `:v1` never re-pulled after a release** —
  the agent's Kubernetes engine left ImagePullPolicy unset, so any
  tag except `:latest` defaulted to IfNotPresent and a node with the
  old `:v1` image cached kept serving it indefinitely after we
  cut a release. New `imagePullPolicyFor` heuristic maps tags to
  policy: moving channels (`:latest`, `:v\d+`, `:v\d+\.\d+`, `main`,
  `dev`, `nightly`, `edge`, `stable`) → PullAlways; pinned semver,
  SHA-prefixed and digest references → IfNotPresent. The plugin's
  `:v1` channel now refreshes automatically on every job; the
  agent's own `:0.4.10` immutable tag does not pay a per-job
  re-pull cost.

### Features

- **`agent.forceImagePullAlways` chart value** (env
  `GOCDNEXT_K8S_FORCE_IMAGE_PULL_ALWAYS=true`) — operator override
  that flips every task container to PullAlways regardless of the
  heuristic. Useful for clusters fronted by a registry mirror where
  HEAD is cheap and the operator wants every job to re-resolve the
  manifest, including internally-retagged "pinned" versions.

## v0.4.9 — 2026-05-28

### Fixes

- **`docker: true` was silently dropped on plugin tasks** —
  `runScript` propagated the YAML's `docker: true` flag through to
  `engine.ScriptSpec.Docker`, but `runPlugin` did not. Plugin tasks
  always ran without a DinD sidecar and without `DOCKER_HOST`, so
  every `docker` invocation inside a plugin fell back to
  `/var/run/docker.sock` (absent in the plugin's filesystem) with
  the misleading "Cannot connect to the Docker daemon" error. Now
  the plugin path mirrors `runScript`, and the agent's k8s engine
  attaches the DinD sidecar + sets `DOCKER_HOST=tcp://localhost:2375`
  whenever the job declares `docker: true`.

- **`gocdnext/buildx` plugin waited zero seconds for the daemon** —
  the entrypoint issued its first `docker run` immediately, which
  raced DinD's 1-2s startup. Now waits up to 60s for `docker info`
  to succeed; on timeout, prints a clear diagnostic mentioning
  whether `docker: true` was set so the operator knows whether DinD
  was even wired.

## v0.4.8 — 2026-05-28

Wires the `${{ NAME }}` substitution the docs have always advertised
but the code never honoured. Unblocks every plugin recipe that pulls
a secret into `with:` (buildx login, helm push token, slack webhook,
trivy registry, etc.).

### Features

- **`${{ NAME }}` reference resolution in plugin `with:` and env**
  values, against the job's declared `secrets:` first, then the
  pipeline's `variables:` map. Single-pass (no recursion), with
  identifier-only refs (`[A-Za-z_]\w*`) — Actions-style expressions
  (`secrets.X.Y`, `A && B`, function calls) deliberately fail with
  a clear "unsupported reference expression" message instead of
  silently passing through. Unresolved refs fail the dispatch with
  the reference name listed in the run error so the operator sees
  the typo at scheduler time, not as a downstream auth error from
  the plugin container. Resolved secret values land in `LogMasks`
  so they continue to be redacted from agent logs.

### Engineering

- New CLAUDE.md section **"Postura de implementação (dev sênior)"**
  codifies the corner-cases / security / performance lenses every
  PR (hotfix included) goes through. Adopted retroactively for the
  refs implementation: substitution errors never disclose
  neighbouring resolved values, regex compiled once at package
  init, fast path bypasses the regex when the input contains no
  `${{` token.

## v0.4.7 — 2026-05-28

Three fallout fixes from the v0.4.4 URL canonicalisation, all of
which surface on a real `push` → run dispatch:

### Fixes

- **`git clone` failed with exit 128 on every pipeline** — the
  implicit project material stored the canonical scheme-less URL
  (`github.com/owner/repo`), which `git clone` can't speak. New
  `domain.HTTPCloneURL` reattaches `https://` so the agent always
  sees a clonable URL. Applied in both `InjectImplicitProjectMaterial`
  (write time) and `scheduler.materialCheckouts` (dispatch time, as
  defence-in-depth for legacy material rows).

- **Webhook drift created pipelines without the implicit material**
  — `applyDrift` called `ApplyProject` directly on the parsed YAML
  without running the `injectImplicitProjectMaterial` synthesis the
  UI's `apply` and `sync` handlers ran. A config-only push that
  drove drift therefore rebuilt the pipeline rows MINUS the implicit
  "this project's repo" material, and the next push silently 202'd
  with no run. Moved the helper to `configsync` (shared package) and
  call it from all three call sites: apply, sync, drift.

- **Scm_source URL came back without a scheme in API responses** —
  the store layer canonicalised the URL on insert AND surfaced the
  scheme-less form on read, so `https://github.com/x/y` typed by the
  operator came out as `github.com/x/y` in the UI / API. Store reads
  now rehydrate via `HTTPCloneURL` so the API response carries a
  fully-qualified URL while the canonical form remains the matching
  key under the hood.

## v0.4.6 — 2026-05-28

Two more hotfixes uncovered while validating v0.4.5: plugin tasks were
silently no-op on the Kubernetes engine, and manual triggers stopped
working after the v0.4.4 URL canonicalisation.

### Fixes

- **Plugin tasks ran `sh -c ""` on the Kubernetes engine** — the pod
  spec hardcoded `Command: ["sh", "-c", spec.Script]`, so when the
  runner left Script empty for a plugin task (the image's ENTRYPOINT
  is the logic) Kubernetes overrode the entrypoint with a no-op shell.
  The container exited 0 with nothing printed, the task showed
  "success" in the run log, and no build / push / notification ever
  ran. The docker engine already handled this correctly. Now the k8s
  engine leaves Command nil when Script is empty so the image's
  ENTRYPOINT runs as authored.

- **Manual trigger 422 "no modifications yet"** — v0.4.4 changed
  scm_sources.url to the canonical scheme-less form
  (`github.com/owner/repo`). `seedHeadModification` hands that URL
  back to `github.ParseRepoURL` to mint the App token; the parser
  only handled scheme-bearing and SSH shapes, so the canonical form
  was misread (host parsed as owner) and the seed silently failed.
  Manual trigger then returned 422 because no modification existed
  yet. ParseRepoURL now recognises the canonical form too.

## v0.4.5 — 2026-05-28

Two more hotfixes — private-repo clones get an installation token, and
the pipeline overview sheet stops trying to reach localhost from the
browser.

### Fixes

- **Private-repo clones via GitHub App** — the agent failed every
  private-repo clone with `fatal: could not read Username for
  'https://github.com'` because `MaterialCheckout.url` was the bare
  repo URL with no credential. The scheduler now mints a per-repo
  installation token before dispatch (via `vcs.Registry.TokenForGitURL`)
  and embeds it as `https://x-access-token:TOKEN@host/...`. The token
  is also appended to `LogMasks` so the agent redacts it from the
  `$ git clone` echo and any error output. Public repos and SSH URLs
  fall through untouched.

- **Pipeline overview sheet's artifacts + YAML tabs hit localhost** —
  the sheet imported `env.GOCDNEXT_API_URL` directly from a Client
  Component. `process.env.GOCDNEXT_API_URL` is undefined in the
  browser bundle, so Zod defaulted the URL to `http://localhost:8153`
  and every fetch failed with "Failed to fetch". Now uses relative
  paths the same way `runs/[id]` already does after v0.4.4.

## v0.4.4 — 2026-05-28

Bug-fix release. Unblocks webhook-driven runs for any project whose
scm_source URL was registered in a different form (SSH vs HTTPS) than
the form the provider emits in its push payload, fixes the UI's
browser-side fetches when no public API URL is set, and wires the
`when.branch:` filter at the pipeline level.

### Fixes

- **Webhook fingerprint divergence (SSH ↔ HTTPS)** — `normalizeGitURL`
  now collapses `git@github.com:owner/repo` and
  `https://github.com/owner/repo` to the same canonical
  `host/owner/repo` form, so the implicit material's stored
  fingerprint matches the webhook payload's HTTPS clone_url every
  time. Pre-fix, a project bound with the SSH form received `202` from
  the webhook with `drift.applied:true` but never created the run.
  Stored URLs are now displayed in canonical scheme-less form (e.g.
  `github.com/org/repo`); re-bind affected projects after upgrade.

- **UI fetched `http://localhost:8153` in production** — the page
  baked `env.GOCDNEXT_API_URL` into client component props, which
  defaulted to localhost when the operator forgot `server.publicBase`.
  Introduced `GOCDNEXT_PUBLIC_API_URL` (optional, defaults empty);
  empty means the browser uses RELATIVE paths through the same
  ingress, which is the right default for single-host deployments.
  The chart's web Deployment now wires `GOCDNEXT_API_URL` to the
  in-cluster server service for SSR and forwards `server.publicBase`
  to `GOCDNEXT_PUBLIC_API_URL` only when set.

- **Diagnostic-friendly webhook no-match log** — the "no matching
  material" path now logs `clone_url`, `normalized_url`, `branch` and
  `fingerprint` together so the operator can diff the lookup against
  the apply-time material rows in one glance. The 202 response body
  also carries a `warning` field surfacing the same message in
  GitHub's webhook delivery viewer.

### Features

- **Pipeline-level `when.branch:` filter** — a single pipeline can
  now declare multiple tracked branches:
  ```yaml
  name: build
  when:
    branch: [main, hotfix-stable]
    event: [push]
  stages: [...]
  ```
  The apply path fans the implicit project material out into one row
  per branch so each push fingerprint (URL+branch) matches a distinct
  material row — same dispatch path as multi-explicit-material
  pipelines. Empty `when.branch:` falls back to the scm_source's
  default branch (today's behaviour).

## v0.4.3 — 2026-05-28

CI-only patch. Fixes how stable image tags are advanced so operators
pinning to `:latest` or `:v1` get the last cut release, not the
rolling main HEAD.

### Fixes

- **`:latest` and plugin `:v1` only advance on release tags** — both
  channels were gated on `is_default_branch`, so every main commit
  (not just releases) moved them. A non-release main push could land
  a half-finished feature on a tag the operator pins to. Now the
  gate is `startsWith(github.ref, 'refs/tags/v')`. main pushes still
  publish `:main` and `:sha-...` so dev consumers have a HEAD tracker.
- **Semver major tags carry the `v` prefix** — `pattern={{major}}`
  emitted a bare `0` (today) or `1` (after v1.0.0); the bare `1`
  would have silently clashed with the raw `v1` plugin-contract
  channel. Switched to `pattern=v{{major}}` and
  `pattern=v{{major}}.{{minor}}` for both core and plugin workflows.

## v0.4.2 — 2026-05-28

Chart-only patch. Restores per-replica workspace PVC mounting on
Kubernetes agents.

### Fixes

- **agent StatefulSet env-var ordering** — `GOCDNEXT_K8S_WORKSPACE_PVC`,
  `WORKSPACE_PVC_NAME` and `POD_NAME` were declared in reverse
  dependency order, so kubelet's `$(VAR)` expansion (which only
  resolves against entries DEFINED EARLIER in the list) left both
  derived values as literal strings. The agent then asked the
  scheduler to mount a PVC literally named
  `$(WORKSPACE_PVC_NAME)`. Reordered to POD_NAME → WORKSPACE_PVC_NAME
  → GOCDNEXT_K8S_WORKSPACE_PVC so each step's reference is already
  visible.

## v0.4.1 — 2026-05-28

Patch release. GitHub App now actually authenticates the
`.gocdnext/` fetch on private repos, plus a CI speedup.

### Fixes

- **GitHub App wired into the configsync fetcher** — previously the
  fetcher only consulted PAT-style credentials, so projects bound to
  a GitHub App on a private repo got a silent `404` from the Contents
  API (`config folder not found`) even with `Contents: Read` granted.
  `MultiFetcher` now mints an installation-scoped token via the App
  when no PAT is available, with the App's `apiBase` preserved so a
  GHE-bound App never has its token sent to api.github.com.
  `AppClient` caches the `(owner, repo) → installation_id` lookup and
  invalidates it on token-mint failure to recover from
  uninstall→reinstall without a server restart. A new
  `MultiFetcher.Logger` hook emits a warn on App-fallback failures
  so operators stop seeing the same "folder not found" symptom
  regardless of root cause.
- **`/settings/integrations` copy** — the GitHub App card no longer
  claims a "PAT fallback" path that the UI never exposed.

### CI

- amd64-only image builds while we stabilise — QEMU-emulated arm64
  was pacing every release at 15-25 min per image. Multi-arch
  returns when needed.
- Web job now uses pnpm with `--frozen-lockfile` and the
  `actions/setup-node` pnpm cache, matching the locally-pinned
  toolchain in `web/package.json`.

## v0.4.0 — 2026-04-29

Focused release: artifact storage configuration moves out of the
env-only swimlane and into the admin UI. Operators can now point
the control plane at a different S3 / GCS bucket without rebuilding
a Helm release; the env path stays as the boot-time fallback.

### Highlights

- **Storage backend config in the UI** — new `/settings/storage`
  tab. GET/PUT/DELETE on `/api/v1/admin/storage` back a
  filesystem / S3 / GCS picker with per-backend validation and
  AEAD-sealed credentials. The DB override wins over env when
  present; clearing the override falls back to env.
- **Generic `platform_settings` table** — one key/value/secret row
  shape that future runtime-mutable platform config (SCM defaults,
  retention overrides) reuses without a per-feature migration.
- **Restart-required surfacing** — saves return
  `X-Gocdnext-Restart-Required: true`; the UI shows an amber
  banner so the operator knows to roll the server pod. Hot-reload
  on the dispatch path is on the roadmap.
- **Audit trail for platform settings** — `platform_setting.set`
  and `platform_setting.delete` audit events record the actor +
  backend kind + credential key names for compliance review.

### Compatibility

- No breaking changes for existing deployments — the env path
  (`GOCDNEXT_ARTIFACTS_*`) keeps working unchanged. The new DB
  override is opt-in: nothing happens until an admin saves a
  config in `/settings/storage`.
- Migration `00031_platform_settings.sql` runs on boot. Forward-
  only; no destructive operation on existing data.

### Schema migrations

- `00031_platform_settings.sql` — generic key/value table for
  runtime-mutable platform configuration with AEAD-encrypted
  credentials column.

## v0.3.0 — 2026-04-30

Big release. Real-cluster smoke surfaced enough rough edges that
"helm install on a fresh cluster" now Just Works, end to end, with
no manual port-forwards, SQL inserts, or kubectl annotates. Plus a
substantial product layer: API tokens, service accounts, layer
cache, and observability landed in this cycle.

### Highlights

- **Observability** — Prometheus `/metrics` (8 series + Go runtime),
  `/readyz` with DB ping, OpenAPI 3.1 spec served at
  `/api/v1/openapi.yaml` and embedded in the binary.
- **API tokens + service accounts** — per-user tokens minted at
  `/account`, machine identities under `/admin/service-accounts`,
  Helm chart wires them through.
- **Runner profile env + encrypted secrets** — admins ship runtime
  config + AES-GCM-sealed credentials on the profile, every job
  inherits without per-pipeline plumbing. Buildx plugin gains
  `cache: registry|inline|bucket` for one-line layer caching.
- **`{{secret:NAME}}` references to global secrets** — profile
  secret values can reference globals; rotate once, propagate
  everywhere.
- **Default profile shipped via Helm** — `runnerProfiles: [default]`
  is now the chart default; pipelines reference `agent.profile:
  default` without operator pre-config.
- **Agent → StatefulSet + auto-register** — pod names are stable
  (`agent-0`), workspace is per-replica RWO, and the server
  auto-creates the DB row on first contact when the bearer token
  matches the configured registration secret. `replicas: N` Just
  Works.
- **Single-host unified routing** — one Ingress (or HTTPRoute) per
  host, server-side prefixes (`/api`, `/auth`, `/healthz`,
  `/readyz`, `/metrics`, `/version`, `/artifacts`) on the same
  hostname as the web UI. Same-origin → no CORS, OIDC and signed
  URLs work.
- **Migrations on boot** — server runs `goose up` at startup;
  no separate migration job needed.
- **EntityChip cross-surface UX** — typed pill component with
  per-entity colour + icon used on pipeline card, run banner,
  audit log target column.

### Breaking changes (chart)

- `server.ingress.*`, `web.ingress.*`, `server.gateway.*`,
  `web.gateway.*` removed. Use top-level `ingress` / `gateway`
  with `exposeServer` / `exposeWeb` toggles instead.
- Agent moved from Deployment to StatefulSet — upgraders need to
  delete the old Deployment + PVC manually before installing
  v0.3.0 (the StatefulSet's `volumeClaimTemplates` won't bind
  to the legacy shared PVC).
- `agent.workspace.accessMode` default flipped from
  `ReadWriteMany` to `ReadWriteOnce` (per-replica claim now).
- `artifacts.filesystem.accessMode` is configurable; defaults to
  `ReadWriteOnce`. The chart fail-checks at template time when
  `server.replicas > 1` + filesystem + RWO.
- `default_image` field removed from runner profile UI form
  (column kept on the row for backwards-compat). Image is a
  job/plugin concern.

### Fixes

- Postgres dev container set `PGDATA=/var/lib/postgresql/data/pgdata`
  so `lost+found` on CSI mount points doesn't break `initdb`.
- ConfigMap that ships the runner-profiles seed now mounts via
  `subPath` so it doesn't shadow the baked plugin catalogue at
  `/etc/gocdnext/plugins`.
- Web image build context changed to repo root so `docs/*.md` ship
  with the standalone server. `/docs` page is now `force-dynamic`
  so it reads markdowns at request time, not build time.
- DTO for runner profile always emits `tags: []`, never `null`.
- Plugin go: installs `gcc + musl-dev` so cgo (`go test -race`)
  works on the alpine base.
- Scalar API explorer: hosted on its own Astro page outside
  Starlight, with light/dark logo variants and a relative spec
  URL that respects the Astro `base` prefix.

## v0.2.0 — earlier

API tokens + service accounts. Approver groups with quorum.
Cache eviction policy. Pipeline services. Single-job rerun. Logo
redesign. Implicit project material. Cancel kills container.

## v0.1.0 — earlier

Initial public preview. Core pipeline + scheduler + agent.
