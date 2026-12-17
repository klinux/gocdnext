---
title: Secrets
description: Project + global secrets, masking conventions, two backends (DB and Kubernetes), and how the resolver injects them at dispatch time.
---

Secrets in gocdnext are values pipelines need but you don't want
in the YAML or in the run logs — registry tokens, deploy keys,
SMTP passwords, API tokens. The platform encrypts them at rest,
masks them in streamed log lines, and injects them as env vars
into the job containers that ask for them.

## Two scopes

### Project secrets

Live under *Project → Secrets* in the dashboard
(`/projects/<slug>/secrets`). Visible only to operators with
maintainer or admin role on that project. Used for project-
specific credentials (this project's deploy key, this project's
notification webhook).

### Global secrets

Live under *Admin → Secrets* (`/admin/secrets`, admin-only).
Accessible from **every** pipeline in **every** project. Used for
org-wide credentials (the org's npm registry token, the org's CI
Docker Hub account).

Resolution order: project secret first, global fallback. A project
can override a global secret by registering one with the same
name.

## How they reach the job

```yaml
jobs:
  deploy:
    secrets: [SSH_DEPLOY_KEY, SLACK_WEBHOOK]
    uses: ghcr.io/klinux/gocdnext-plugin-ssh@v1
    with:
      key: ${{ SSH_DEPLOY_KEY }}
```

Two halves:

1. The `secrets:` array LISTS which secrets the job wants. Only
   listed names get injected — opt-in, not opt-out. Keeps the
   blast radius of a leaked plugin small (it can't `env | grep`
   for every secret).
2. `${{ NAME }}` in `with:` is the substitution syntax. The
   platform replaces it at dispatch time with the resolved value,
   after which the value is also injected as the env var
   `SSH_DEPLOY_KEY` for the container.

The reference grammar accepts a bare identifier (`${{ NAME }}`) or the
explicit `${{ vars.NAME }}` / `${{ secrets.NAME }}` namespaces (#281 —
`vars.` binds to `variables:`, `secrets.` to `secrets:`). Deeper dotted
forms like `${{ matrix.Y }}`, function calls, and operators are
rejected at dispatch with "unsupported reference expression". The
parser keeps the surface small so it can fail
loud on typos instead of silently producing empty strings.
Resolution order is secrets first, then job/pipeline
`variables`; a job-local override shadows a global secret with
the same name.

Plugins typically prefer the env var path — `gocdnext/ssh`'s
entrypoint reads `PLUGIN_KEY` (from the `key:` input). The
substitution syntax is for when the plugin needs the secret
inline in a config string (rare).

## Masking

Every secret value the resolver produced for a run is registered
with the log streamer's mask list. As log lines arrive, any
substring that matches a registered value is replaced with `***`
before being persisted to `log_lines` AND before being published
to the SSE broker. So:

- Log entry written by the agent: `connecting with token=abc123XYZ`
- What lands in the database: `connecting with token=***`
- What live tail subscribers see: `connecting with token=***`

The masking is byte-faithful (no regex partial matches), so a
secret containing whitespace or tabs is masked as a whole unit.

**Caveats**:
- Encoded transformations defeat masking. If your secret is
  `abc123` and the agent logs it base64'd as `YWJjMTIz`, the
  masker doesn't know they're related.
- Truncation defeats masking. A logged prefix `abc12...` of
  `abc123` is NOT masked, because the byte string doesn't match.

Treat the masker as a defense-in-depth line, not the primary
control. Don't `echo $TOKEN` in scripts; use the env directly.

## Pull request exposure

A pull request can run against **its own** `.gocdnext/` config (so a PR
that changes a pipeline validates itself) when the project opts in —
*Project → Settings → GitHub checks → "Pull request config"*. This is
**off by default**, admin-only, audited, and applies to **GitHub
same-repo PRs only**: fork PRs never run head config, and the run is
ephemeral (it never overwrites the project's saved definition).

Because an opted-in PR author then controls the executable graph, a
secret is **not** handed to a `pull_request`-caused run unless it is
explicitly exposed. Each secret carries an **"Expose to pull requests"**
toggle (*Project → Secrets → New/Rotate*, or `expose_on_pr` on the API):

- **New secrets default to closed** (not exposed to PRs). Existing secrets
  from before this feature were grandfathered to exposed — review them.
- On a `pull_request` run, a job that declares a closed secret in
  `secrets:` **fails fast** with a precise error naming the secret — the
  value is never fetched, decrypted, injected, or masked.
- The same gate covers a runner profile's `{{secret:NAME}}` global
  interpolation: a PR-selectable profile can't read a closed global.

Two other credentials are refused outright on a run that uses the PR's own
config, with no per-item opt-in: a job's
[`cluster:`](/gocdnext/docs/concepts/clusters/) (the kubeconfig is never
resolved) and a [native deploy](/gocdnext/docs/concepts/native-deploy/) to an
environment with a registered or declared target. Both fail the job. PR runs on
the base branch's config are unaffected.

Runs of a pull request also
[don't trigger downstream pipelines](/gocdnext/docs/concepts/materials/#pull-requests-dont-trigger-downstreams),
where none of these restrictions would apply.

`id_tokens` are still minted for PR runs, under the separate
[`:pull_request` subject](/gocdnext/docs/concepts/id-tokens/#the-sub-grammar-pin-your-policies-here).
Make sure no cloud policy matches it with a wildcard such as
`project:{slug}:*`.

### Runner profiles on pull requests

A value typed straight into a runner profile's `secrets:` section has no "Expose to
pull requests" switch, and the code of a PR can read the job's environment whichever
config the run uses. So on **every** `pull_request` run, each secret of the profile
must be one whole `{{secret:NAME}}` reference to a **global** secret with "Expose to
pull requests" on. Otherwise the job **fails**. This includes the `default` profile,
which applies to jobs that name none.

Text around a reference is refused too (`user:{{secret:PW}}`). The error lists the
keys, never the values. Other runs, the merge queue included, can keep using literal
and mixed values.

To fix a profile, for each key:

- move the value to a global secret, reference it as `{{secret:NAME}}`, and expose it
  only if PR builds need it **and** the PR's author may read it; or
- if only some jobs need it, remove it from the profile and declare it in those jobs'
  `secrets:` list. Add it to PR jobs only if it is exposed; or
- move it to a separate profile that PR jobs don't use.

#### Find the profiles to change

With an admin token, list the keys PR runs would be refused. Nothing here returns a
secret value:

```bash
curl -fsS -H "Authorization: Bearer $GOCDNEXT_TOKEN" \
  "$GOCDNEXT_SERVER_URL/api/v1/admin/runner-profiles" |
  jq -r '.profiles[] | .name as $p | (.secret_refs // {}) as $refs
    | (.secret_keys // [])[] | select($refs[.] == null) | "\($p)\t\(.)"'
```

Then check that every global the remaining keys reference is exposed. This lists
the references themselves, to compare with *Admin → Secrets*:

```bash
curl -fsS -H "Authorization: Bearer $GOCDNEXT_TOKEN" \
  "$GOCDNEXT_SERVER_URL/api/v1/admin/runner-profiles" |
  jq -r '.profiles[] | .name as $p | (.secret_refs // {}) | to_entries[]
    | "\($p)\t\(.key)\t\(.value)"'
```

## Storage backends

### `db` (default)

Secrets are stored encrypted in the platform's Postgres, in the
`secrets` table. AES-256-GCM with a key derived from
`GOCDNEXT_SECRET_KEY` (set via Helm — wired from a managed
Kubernetes Secret).

Pros: zero infra dep beyond Postgres. Self-contained.

Cons: rotating `GOCDNEXT_SECRET_KEY` requires re-encrypting the
table (currently a maintenance window — built-in rotation tool is
on the roadmap).

### `kubernetes`

Secrets become Kubernetes Secret objects in the namespace gocdnext
runs in (or one configured via `GOCDNEXT_SECRET_K8S_NAMESPACE`).
Naming follows a template (default: `gocdnext-secrets-{slug}`).

Pros: integrates with ExternalSecrets / Vault Secret Operator /
sealed-secrets. Org-wide secret management tool of choice
"just works".

Cons: requires RBAC on the namespace; the agent needs read access
to the secret objects.

Switch via Helm:

```yaml
secrets:
  backend: kubernetes
  kubernetes:
    namespace: ""                  # empty = release namespace
    nameTemplate: "gocdnext-secrets-{slug}"
```

The `{slug}` placeholder expands to the project slug. So secrets
for project `myapp` land in Secret `gocdnext-secrets-myapp`.

## Rotating a secret

### From the dashboard

*Project → Secrets → Edit → Save new value*. The new value is
encrypted; subsequent runs use it. In-flight runs that already
resolved the old value continue with that — they're not retroactively
swapped.

### When the value is leaked

1. Update the upstream service (regenerate the GitHub PAT, the
   webhook URL, the deploy key, …).
2. Replace the value in the dashboard.
3. Rotate `GOCDNEXT_SECRET_KEY` if you suspect the platform's
   encryption key was compromised — different attack surface.

## Common pitfalls

- **Secret names collision with env vars**: don't name a secret
  `PATH`, `HOME`, etc. The resolver injects them and overrides
  the OS-defaults; jobs misbehave subtly. Convention is
  upper-case prefixed with the service: `GHCR_TOKEN`,
  `AWS_SECRET_ACCESS_KEY`, `SLACK_WEBHOOK`.
- **Secret in `script:`**: bash arithmetic / interpolation can
  echo the value via expansion (`echo "token=$TOKEN"` in a
  failed assertion). Use `set +x` blocks or trap on errors.
- **Long-form secret in `with:` strings**: PEM-encoded keys with
  newlines work, but the agent has to forward newlines through
  `-e VAR=value` to the container. The resolver handles this
  via a tempfile + `--env-file`. If you see truncated keys, file
  an issue; the resolver is supposed to handle this transparently.
- **Cross-project secret leakage**: project secrets are scoped
  by project_id; the resolver refuses to inject a secret from
  another project even if the pipeline's `secrets:` lists the
  same name. Global secrets are the only cross-project bridge.
