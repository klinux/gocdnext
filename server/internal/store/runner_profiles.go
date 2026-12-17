package store

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/gocdnext/gocdnext/server/internal/crypto"
	"github.com/gocdnext/gocdnext/server/internal/db"
)

// ErrRunnerProfileNotFound is the canonical 404 signal — handlers
// surface as 404, the apply-time resolver surfaces as a YAML
// validation error ("unknown profile X").
var ErrRunnerProfileNotFound = errors.New("store: runner profile not found")

// SecretPreserveSentinel is the magic string the UI sends as the value
// of an existing secret it doesn't want to modify on update. The
// server detects it and substitutes the already-stored ciphertext for
// that key, sidestepping the previous "full-replace = re-type
// everything" trap. The token is intentionally long + structured so
// collision with a real secret value is implausible — an operator who
// somehow chose this exact string as a credential gets the existing
// value kept silently, which is the least-bad failure mode (no auth
// rotation versus an aggressive overwrite).
const SecretPreserveSentinel = "__GOCDNEXT_SECRET_PRESERVE__"

// RunnerProfile is the store-facing shape. Strings carry k8s
// quantity format ("100m", "256Mi"); empty means "not set" so the
// caller falls back to either user input or zero policy.
//
// Env carries plain key/value pairs the agent injects into every
// plugin container that runs on this profile (bucket name, region,
// non-secret config). SecretKeys is the list of secret keys
// configured — values stay in the encrypted column and are NEVER
// returned via this struct. Use ResolveProfileEnvByName to get the
// decrypted secret values during dispatch.
type RunnerProfile struct {
	ID                uuid.UUID
	Name              string
	Description       string
	Engine            string
	DefaultImage      string
	DefaultCPURequest string
	DefaultCPULimit   string
	DefaultMemRequest string
	DefaultMemLimit   string
	MaxCPU            string
	MaxMem            string
	Tags              []string
	Config            map[string]any
	// NodeSelector pins job pods to nodes carrying these labels.
	// Empty map = no restriction; the agent's own nodeSelector
	// (set on the StatefulSet) still applies. Profile values
	// WIN on key collisions when merged with the agent-level set
	// — profile is more specific than agent-default.
	NodeSelector map[string]string
	// Tolerations let job pods schedule on tainted nodes.
	// Empty list = no tolerations beyond what the agent ships
	// with. Tolerations from the profile are APPENDED to the
	// agent-level set (concat, no dedup on the engine side —
	// kubelet ignores exact duplicates anyway).
	Tolerations []Toleration
	// PreferredNodeAffinity is the SOFT node preference (k8s nodeAffinity
	// preferredDuringScheduling). Empty = none. It biases scheduling but
	// never overrides the hard NodeSelector.
	PreferredNodeAffinity []PreferredNodeAffinityTerm
	Env                   map[string]string
	SecretKeys            []string // names only, sorted; values never decrypted on this path
	// WorkspaceSize / WorkspaceStorageClass OPTIONALLY override the
	// agent-global workspace ephemeral-PVC sizing for jobs on this
	// profile (Kubernetes isolated mode). Empty = agent default.
	WorkspaceSize         string
	WorkspaceStorageClass string
	// DinDStorageSize / DinDStorageClass, when size is set and the job
	// runs docker:true, give the DinD sidecar a dedicated ephemeral PVC
	// at /var/lib/docker (fast/large disk for the image export+push).
	// Empty = keep the node-disk default.
	DinDStorageSize  string
	DinDStorageClass string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// Toleration mirrors corev1.Toleration in store-friendly form
// (concrete strings rather than k8s typedefs so the schema is
// API-stable and decoupled from k8s versions).
//
// Operator: "Equal" (default) requires Value match; "Exists"
// matches any Value. Effect: "" (any), "NoSchedule",
// "PreferNoSchedule", "NoExecute". TolerationSeconds: only
// honoured for NoExecute; nil = tolerate forever; 0 = evict
// immediately.
type Toleration struct {
	Key               string `json:"key,omitempty"`
	Operator          string `json:"operator,omitempty"`
	Value             string `json:"value,omitempty"`
	Effect            string `json:"effect,omitempty"`
	TolerationSeconds *int64 `json:"toleration_seconds,omitempty"`
}

// NodeAffinityMatchExpression mirrors corev1.NodeSelectorRequirement — one
// label match inside a preferred node-affinity term. Operator ∈ {In, NotIn,
// Exists, DoesNotExist, Gt, Lt}; validated via labels.NewRequirement.
type NodeAffinityMatchExpression struct {
	Key      string   `json:"key"`
	Operator string   `json:"operator"`
	Values   []string `json:"values,omitempty"`
}

// PreferredNodeAffinityTerm mirrors corev1.PreferredSchedulingTerm: a weight
// (1..100) plus the expressions that must ALL match (AND) for the weight to
// apply to a node. SOFT — it biases scheduling but never overrides the hard
// NodeSelector.
type PreferredNodeAffinityTerm struct {
	Weight           int32                         `json:"weight"`
	MatchExpressions []NodeAffinityMatchExpression `json:"match_expressions"`
}

// RunnerProfileInput is the write shape for Insert + Update. ID is
// allocated by the DB on insert, ignored on update (passed via
// Update's first arg).
//
// Secrets carries plaintext values on the way IN — Insert/Update
// encrypt each value with the cipher before persisting. Reads never
// return Secrets in this shape; only SecretKeys on the read path.
type RunnerProfileInput struct {
	Name                  string
	Description           string
	Engine                string
	DefaultImage          string
	DefaultCPURequest     string
	DefaultCPULimit       string
	DefaultMemRequest     string
	DefaultMemLimit       string
	MaxCPU                string
	MaxMem                string
	Tags                  []string
	Config                map[string]any
	NodeSelector          map[string]string
	Tolerations           []Toleration
	PreferredNodeAffinity []PreferredNodeAffinityTerm
	Env                   map[string]string
	Secrets               map[string]string
	WorkspaceSize         string
	WorkspaceStorageClass string
	DinDStorageSize       string
	DinDStorageClass      string
}

// ListRunnerProfiles returns every profile, sorted by name.
func (s *Store) ListRunnerProfiles(ctx context.Context) ([]RunnerProfile, error) {
	rows, err := s.q.ListRunnerProfiles(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: list runner profiles: %w", err)
	}
	out := make([]RunnerProfile, 0, len(rows))
	for _, r := range rows {
		p, err := runnerProfileFromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// GetRunnerProfile returns one profile by id; ErrRunnerProfileNotFound
// when no row matches.
func (s *Store) GetRunnerProfile(ctx context.Context, id uuid.UUID) (RunnerProfile, error) {
	row, err := s.q.GetRunnerProfile(ctx, toPgUUID(id))
	if errors.Is(err, pgx.ErrNoRows) {
		return RunnerProfile{}, ErrRunnerProfileNotFound
	}
	if err != nil {
		return RunnerProfile{}, fmt.Errorf("store: get runner profile %s: %w", id, err)
	}
	return runnerProfileFromRow(row)
}

// GetRunnerProfileByName is the apply-time resolver path: pipelines
// reference profiles by name in YAML, so this is the lookup the
// validator uses to materialise the row.
func (s *Store) GetRunnerProfileByName(ctx context.Context, name string) (RunnerProfile, error) {
	row, err := s.q.GetRunnerProfileByName(ctx, name)
	if errors.Is(err, pgx.ErrNoRows) {
		return RunnerProfile{}, ErrRunnerProfileNotFound
	}
	if err != nil {
		return RunnerProfile{}, fmt.Errorf("store: get runner profile %q: %w", name, err)
	}
	return runnerProfileFromRow(row)
}

// InsertRunnerProfile creates a new row. Returns the persisted
// shape (id + timestamps populated by the DB). When in.Secrets is
// non-empty, cipher must be non-nil — each value is sealed before
// hitting the column. Plaintext values never reach the DB.
func (s *Store) InsertRunnerProfile(ctx context.Context, cipher *crypto.Cipher, in RunnerProfileInput) (RunnerProfile, error) {
	if err := applySchedulingValidation(&in); err != nil {
		return RunnerProfile{}, err
	}
	cfg, err := encodeProfileConfig(in.Config)
	if err != nil {
		return RunnerProfile{}, err
	}
	nodeSel, err := encodeNodeSelector(in.NodeSelector)
	if err != nil {
		return RunnerProfile{}, err
	}
	tolerations, err := encodeTolerations(in.Tolerations)
	if err != nil {
		return RunnerProfile{}, err
	}
	affinityBytes, err := encodePreferredNodeAffinity(in.PreferredNodeAffinity)
	if err != nil {
		return RunnerProfile{}, err
	}
	envBytes, err := encodeProfileEnv(in.Env)
	if err != nil {
		return RunnerProfile{}, err
	}
	secretsBytes, err := encodeProfileSecrets(cipher, in.Secrets)
	if err != nil {
		return RunnerProfile{}, err
	}
	row, err := s.q.InsertRunnerProfile(ctx, db.InsertRunnerProfileParams{
		Name:                  in.Name,
		Description:           in.Description,
		Engine:                in.Engine,
		DefaultImage:          in.DefaultImage,
		DefaultCpuRequest:     in.DefaultCPURequest,
		DefaultCpuLimit:       in.DefaultCPULimit,
		DefaultMemRequest:     in.DefaultMemRequest,
		DefaultMemLimit:       in.DefaultMemLimit,
		MaxCpu:                in.MaxCPU,
		MaxMem:                in.MaxMem,
		Tags:                  normalizeTags(in.Tags),
		Config:                cfg,
		NodeSelector:          nodeSel,
		Tolerations:           tolerations,
		PreferredNodeAffinity: affinityBytes,
		Env:                   envBytes,
		Secrets:               secretsBytes,
		WorkspaceSize:         in.WorkspaceSize,
		WorkspaceStorageClass: in.WorkspaceStorageClass,
		DindStorageSize:       in.DinDStorageSize,
		DindStorageClass:      in.DinDStorageClass,
	})
	if err != nil {
		return RunnerProfile{}, fmt.Errorf("store: insert runner profile %q: %w", in.Name, err)
	}
	return runnerProfileFromRow(row)
}

// UpdateRunnerProfile rewrites an existing row in place. ID must
// match an existing row; returns ErrRunnerProfileNotFound when the
// row is gone (treated as zero rows affected). Secrets get sealed
// with the cipher before the write — same contract as Insert.
//
// Secrets carrying the SecretPreserveSentinel as their value are
// resolved against the row's current ciphertext first, so a UI edit
// that touches an env var (or any non-secret field) doesn't force
// the operator to re-type every existing secret. Sentinels for keys
// that aren't present in the existing row are dropped — preserving
// a non-existent key is meaningless.
func (s *Store) UpdateRunnerProfile(ctx context.Context, cipher *crypto.Cipher, id uuid.UUID, in RunnerProfileInput) error {
	if err := applySchedulingValidation(&in); err != nil {
		return err
	}
	if hasPreserveSentinel(in.Secrets) {
		row, err := s.q.GetRunnerProfile(ctx, toPgUUID(id))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRunnerProfileNotFound
		}
		if err != nil {
			return fmt.Errorf("store: update runner profile %s: lookup: %w", id, err)
		}
		existing, err := decodeProfileSecrets(cipher, row.Secrets)
		if err != nil {
			return fmt.Errorf("store: update runner profile %s: decode existing secrets: %w", id, err)
		}
		in.Secrets = resolvePreserveSentinels(in.Secrets, existing)
	}

	cfg, err := encodeProfileConfig(in.Config)
	if err != nil {
		return err
	}
	nodeSel, err := encodeNodeSelector(in.NodeSelector)
	if err != nil {
		return err
	}
	tolerations, err := encodeTolerations(in.Tolerations)
	if err != nil {
		return err
	}
	affinityBytes, err := encodePreferredNodeAffinity(in.PreferredNodeAffinity)
	if err != nil {
		return err
	}
	envBytes, err := encodeProfileEnv(in.Env)
	if err != nil {
		return err
	}
	secretsBytes, err := encodeProfileSecrets(cipher, in.Secrets)
	if err != nil {
		return err
	}
	// Column order mirrors `queries/runner_profiles.sql` so the
	// raw SQL here and the sqlc-generated UpdateRunnerProfile (used
	// elsewhere / future refactors) stay parameter-compatible.
	tag, err := s.pool.Exec(ctx, `
        UPDATE runner_profiles
        SET name = $2, description = $3, engine = $4,
            default_image = $5,
            default_cpu_request = $6, default_cpu_limit = $7,
            default_mem_request = $8, default_mem_limit = $9,
            max_cpu = $10, max_mem = $11,
            tags = $12, config = $13,
            env = $14, secrets = $15,
            node_selector = $16, tolerations = $17,
            preferred_node_affinity = $18,
            workspace_size = $19, workspace_storage_class = $20,
            dind_storage_size = $21, dind_storage_class = $22,
            updated_at = NOW()
        WHERE id = $1
    `, toPgUUID(id),
		in.Name, in.Description, in.Engine,
		in.DefaultImage,
		in.DefaultCPURequest, in.DefaultCPULimit,
		in.DefaultMemRequest, in.DefaultMemLimit,
		in.MaxCPU, in.MaxMem,
		normalizeTags(in.Tags), cfg,
		envBytes, secretsBytes,
		nodeSel, tolerations,
		affinityBytes,
		in.WorkspaceSize, in.WorkspaceStorageClass,
		in.DinDStorageSize, in.DinDStorageClass,
	)
	if err != nil {
		return fmt.Errorf("store: update runner profile %s: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrRunnerProfileNotFound
	}
	return nil
}

// UpdateRunnerProfileFromSeed is the seed-friendly variant: same
// shape as UpdateRunnerProfile but DOES NOT touch the `secrets`
// column. Lets operators declaratively manage every other field
// from values.yaml (resources, tags, env) while still letting an
// admin add credentials via the UI without losing them on the next
// reboot.
//
// The seed loader uses this; the admin handler still uses the
// full-replace UpdateRunnerProfile so a UI edit can clear secrets
// when the operator wants.
func (s *Store) UpdateRunnerProfileFromSeed(ctx context.Context, id uuid.UUID, in RunnerProfileInput) error {
	if err := applySchedulingValidation(&in); err != nil {
		return err
	}
	cfg, err := encodeProfileConfig(in.Config)
	if err != nil {
		return err
	}
	nodeSel, err := encodeNodeSelector(in.NodeSelector)
	if err != nil {
		return err
	}
	tolerations, err := encodeTolerations(in.Tolerations)
	if err != nil {
		return err
	}
	affinityBytes, err := encodePreferredNodeAffinity(in.PreferredNodeAffinity)
	if err != nil {
		return err
	}
	envBytes, err := encodeProfileEnv(in.Env)
	if err != nil {
		return err
	}
	// Column order mirrors `queries/runner_profiles.sql`.
	tag, err := s.pool.Exec(ctx, `
        UPDATE runner_profiles
        SET name = $2, description = $3, engine = $4,
            default_image = $5,
            default_cpu_request = $6, default_cpu_limit = $7,
            default_mem_request = $8, default_mem_limit = $9,
            max_cpu = $10, max_mem = $11,
            tags = $12, config = $13,
            env = $14,
            node_selector = $15, tolerations = $16,
            preferred_node_affinity = $17,
            workspace_size = $18, workspace_storage_class = $19,
            dind_storage_size = $20, dind_storage_class = $21,
            updated_at = NOW()
        WHERE id = $1
    `, toPgUUID(id),
		in.Name, in.Description, in.Engine,
		in.DefaultImage,
		in.DefaultCPURequest, in.DefaultCPULimit,
		in.DefaultMemRequest, in.DefaultMemLimit,
		in.MaxCPU, in.MaxMem,
		normalizeTags(in.Tags), cfg,
		envBytes,
		nodeSel, tolerations,
		affinityBytes,
		in.WorkspaceSize, in.WorkspaceStorageClass,
		in.DinDStorageSize, in.DinDStorageClass,
	)
	if err != nil {
		return fmt.Errorf("store: seed-update runner profile %s: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrRunnerProfileNotFound
	}
	return nil
}

// ResolvedProfile is the dispatch-time view of a runner profile —
// everything the scheduler needs to assemble a JobAssignment without
// a second DB round-trip.
//
//   - Env: merged plain + decrypted secrets, ready for JobAssignment.Env.
//   - SecretValues: the secret values (not keys) so the agent can
//     redact them from log lines via LogMasks.
//   - NodeSelector: k8s-engine pod scheduling hint, propagated to
//     JobAssignment.NodeSelector.
//   - Tolerations: k8s-engine tolerations list, propagated to
//     JobAssignment.Tolerations. Already validated + normalised at
//     write time (see scheduling_validation.go).
type ResolvedProfile struct {
	Env                   map[string]string
	SecretValues          []string
	NodeSelector          map[string]string
	Tolerations           []Toleration
	PreferredNodeAffinity []PreferredNodeAffinityTerm
	// WorkspaceSize / WorkspaceStorageClass / DinDStorageSize /
	// DinDStorageClass are propagated verbatim to the JobAssignment;
	// the agent applies them to the isolated-mode pod's PVCs. Empty =
	// agent default (workspace) or node-disk (dind).
	WorkspaceSize         string
	WorkspaceStorageClass string
	DinDStorageSize       string
	DinDStorageClass      string
}

// ResolveProfileByName is the dispatch path: scheduler asks for a
// profile by name and wants every field the agent assignment needs,
// in one round-trip.
//
// Cipher must be non-nil when the profile has any secrets; on a
// decrypt failure (wrong key, tampered ciphertext) we surface the
// error so the dispatch fails closed instead of silently shipping
// garbage env vars to the agent.
//
// Secret values can carry `{{secret:NAME}}` templates — those
// resolve against the global secrets table at dispatch time so
// admins set "AWS_ACCESS_KEY_ID" once globally and reference it
// from any profile. Unresolvable templates (missing global) fail
// the dispatch closed rather than ship an empty env var.
//
// Returns ErrRunnerProfileNotFound for unknown names — the
// scheduler turns that into "skip this dispatch, leave the run
// queued so an admin sees the misconfiguration".
// pullRequest gates `{{secret:NAME}}` global interpolation: on a pull_request-
// caused run, a referenced global that isn't PR-exposed (expose_on_pr=false) must
// fail the dispatch closed rather than be interpolated into the profile env — a
// profile is PR-author-selectable, so without this a PR could read a PR-closed
// global via a profile template (bypassing the job-level secrets: gate).
func (s *Store) ResolveProfileByName(ctx context.Context, cipher *crypto.Cipher, name string, pullRequest bool) (ResolvedProfile, error) {
	return s.resolveProfile(ctx, cipher, name, pullRequest, false)
}

// ResolveProfileForPRHead is ResolveProfileByName for a run whose jobs were
// written in a pull request. Whoever opened it picks both the profile and the
// script that reads its env, and a secret typed straight into a profile has no
// "Expose to pull requests" switch, so a profile holding one is refused: every
// secret must be a {{secret:NAME}} reference to an exposed global.
func (s *Store) ResolveProfileForPRHead(ctx context.Context, cipher *crypto.Cipher, name string) (ResolvedProfile, error) {
	return s.resolveProfile(ctx, cipher, name, true, true)
}

func (s *Store) resolveProfile(ctx context.Context, cipher *crypto.Cipher, name string, pullRequest, refuseLiterals bool) (ResolvedProfile, error) {
	row, err := s.q.GetRunnerProfileByName(ctx, name)
	if errors.Is(err, pgx.ErrNoRows) {
		return ResolvedProfile{}, ErrRunnerProfileNotFound
	}
	if err != nil {
		return ResolvedProfile{}, fmt.Errorf("store: resolve profile %q: %w", name, err)
	}

	plain, err := decodeProfileEnv(row.Env)
	if err != nil {
		return ResolvedProfile{}, err
	}
	secrets, err := decodeProfileSecrets(cipher, row.Secrets)
	if err != nil {
		return ResolvedProfile{}, fmt.Errorf("store: decrypt profile secrets %q: %w", name, err)
	}

	if refuseLiterals {
		if keys := literalProfileSecrets(secrets); len(keys) > 0 {
			return ResolvedProfile{}, fmt.Errorf("store: profile %q holds secrets with literal values (%s), which a run configured by a pull request cannot use — move each one to a global secret exposed to pull requests and reference it as {{secret:NAME}}, or use a profile without them", name, strings.Join(keys, ", "))
		}
	}

	if err := s.expandProfileSecretTemplates(ctx, cipher, name, secrets, pullRequest); err != nil {
		return ResolvedProfile{}, err
	}

	merged := make(map[string]string, len(plain)+len(secrets))
	for k, v := range plain {
		merged[k] = v
	}
	values := make([]string, 0, len(secrets))
	for k, v := range secrets {
		merged[k] = v
		if v != "" {
			values = append(values, v)
		}
	}

	nodeSel, err := decodeNodeSelector(row.NodeSelector)
	if err != nil {
		return ResolvedProfile{}, err
	}
	tolerations, err := decodeTolerations(row.Tolerations)
	if err != nil {
		return ResolvedProfile{}, err
	}
	affinity, err := decodePreferredNodeAffinity(row.PreferredNodeAffinity)
	if err != nil {
		return ResolvedProfile{}, err
	}

	return ResolvedProfile{
		Env:                   merged,
		SecretValues:          values,
		NodeSelector:          nodeSel,
		Tolerations:           tolerations,
		PreferredNodeAffinity: affinity,
		WorkspaceSize:         row.WorkspaceSize,
		WorkspaceStorageClass: row.WorkspaceStorageClass,
		DinDStorageSize:       row.DindStorageSize,
		DinDStorageClass:      row.DindStorageClass,
	}, nil
}

// profileSecretTemplate matches `{{secret:NAME}}` substrings inside
// a decrypted profile secret value. NAME follows the same key
// shape we enforce on writes (UPPER_SNAKE), so the regex limits the
// match to that alphabet — a stray `{{secret:foo bar}}` falls
// through as a literal and never silently swallows operator typos.
var profileSecretTemplate = regexp.MustCompile(`\{\{\s*secret:([A-Z_][A-Z0-9_]*)\s*\}\}`)

// literalProfileSecrets returns, sorted, the keys of the secrets that hold
// anything besides {{secret:NAME}} references. Text around a reference counts:
// "user:{{secret:PW}}" may carry a credential of its own, and nothing marks it as
// safe. A malformed reference is literal text too.
func literalProfileSecrets(secrets map[string]string) []string {
	var keys []string
	for k, v := range secrets {
		if strings.TrimSpace(profileSecretTemplate.ReplaceAllLiteralString(v, "")) != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// expandProfileSecretTemplates walks the decrypted secrets map and
// replaces every `{{secret:NAME}}` reference with the matching
// global secret value. Templates can compose with literal text
// inside the same value (`prefix-{{secret:DB_PASSWORD}}-suffix`
// works) and the same template can repeat — the global is fetched
// once per name.
//
// Missing globals fail closed: dispatch refuses, the operator sees
// the misconfiguration in the run's error rather than silently
// shipping an empty env var into a build that depends on it.
func (s *Store) expandProfileSecretTemplates(ctx context.Context, cipher *crypto.Cipher, profileName string, secrets map[string]string, pullRequest bool) error {
	if len(secrets) == 0 {
		return nil
	}
	// Collect every distinct global referenced across all values.
	// Done in a single pass so we hit the DB at most once per
	// dispatch (and once for the whole batch of names).
	refs := map[string]struct{}{}
	for _, v := range secrets {
		for _, m := range profileSecretTemplate.FindAllStringSubmatch(v, -1) {
			refs[m[1]] = struct{}{}
		}
	}
	if len(refs) == 0 {
		return nil
	}
	if cipher == nil {
		return errors.New("store: profile secrets: cipher not configured (template references need decryption)")
	}
	names := make([]string, 0, len(refs))
	for n := range refs {
		names = append(names, n)
	}
	rows, err := s.q.GetGlobalSecretEntries(ctx, names)
	if err != nil {
		return fmt.Errorf("store: fetch globals for profile %q: %w", profileName, err)
	}
	resolved := make(map[string]string, len(rows))
	isExternal := make(map[string]bool)
	prWithheld := make(map[string]bool)
	for _, r := range rows {
		// On a pull_request run, a referenced global that isn't PR-exposed is
		// withheld BEFORE decryption — recorded so the fail-closed check below
		// rejects it with a precise message, and its plaintext is never produced.
		if pullRequest && !r.ExposeOnPr {
			prWithheld[r.Name] = true
			continue
		}
		// Profile `{{secret:NAME}}` interpolation is, by design, db-stored
		// globals only: it expands the value inline into the profile's env at
		// config time, whereas external references are resolved per-job at
		// dispatch (the CompositeResolver path). An external global is recorded
		// here so the fail-closed check below rejects it with a precise message
		// rather than the misleading "unknown".
		if r.Source != SecretSourceDB {
			isExternal[r.Name] = true
			continue
		}
		plain, err := cipher.Decrypt(r.ValueEnc)
		if err != nil {
			return fmt.Errorf("store: decrypt global secret %q: %w", r.Name, err)
		}
		resolved[r.Name] = string(plain)
	}
	// Validate all references resolved before mutating anything —
	// fail closed and atomic, no half-expanded values shipped.
	for n := range refs {
		if _, ok := resolved[n]; ok {
			continue
		}
		if prWithheld[n] {
			return fmt.Errorf("store: profile %q references global secret %q, which is not exposed to pull_request runs — enable \"Expose to pull requests\" on it, or use a profile without it for PR builds", profileName, n)
		}
		if isExternal[n] {
			return fmt.Errorf("store: profile %q references global secret %q, which is an external reference — profile {{secret:...}} interpolation supports db-stored secrets only", profileName, n)
		}
		return fmt.Errorf("store: profile %q references unknown global secret %q", profileName, n)
	}
	for k, v := range secrets {
		secrets[k] = profileSecretTemplate.ReplaceAllStringFunc(v, func(match string) string {
			sub := profileSecretTemplate.FindStringSubmatch(match)
			return resolved[sub[1]]
		})
	}
	return nil
}

// ProfileSecretRefs scans the decrypted profile secret values and
// returns a map of {key → referenced global name} for every value
// that consists of a SINGLE `{{secret:NAME}}` template. Values that
// mix templates with literal text (or carry no template at all) are
// omitted — the admin UI only displays the chip "→ globals.NAME"
// when the row IS a clean reference. Mixed/literal values stay
// rendered as `••• (stored)`.
//
// Used by the admin handler at GET time so the editor can render
// references differently from literal entries without exposing the
// underlying value.
func (s *Store) ProfileSecretRefs(ctx context.Context, cipher *crypto.Cipher, profileID uuid.UUID) (map[string]string, error) {
	row, err := s.q.GetRunnerProfile(ctx, toPgUUID(profileID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrRunnerProfileNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get profile for refs %s: %w", profileID, err)
	}
	secrets, err := decodeProfileSecrets(cipher, row.Secrets)
	if err != nil {
		return nil, fmt.Errorf("store: decrypt profile secrets for refs %s: %w", profileID, err)
	}
	out := map[string]string{}
	for k, v := range secrets {
		matches := profileSecretTemplate.FindAllStringSubmatchIndex(v, -1)
		if len(matches) != 1 {
			continue
		}
		// Single match must span the whole value — otherwise the
		// operator mixed literal text with a template, which we
		// honour at dispatch but don't show as a clean ref.
		m := matches[0]
		if m[0] != 0 || m[1] != len(v) {
			continue
		}
		nameStart, nameEnd := m[2], m[3]
		out[k] = v[nameStart:nameEnd]
	}
	return out, nil
}

// RunnerProfileUsage counts the live dependents of a profile that
// the delete-guard cares about: pipelines whose definition still
// names the profile, and queued/running runs against any such
// pipeline. Either > 0 means a delete is unsafe.
type RunnerProfileUsage struct {
	Pipelines  int
	ActiveRuns int
}

// CountRunnerProfileUsage returns the live dependent counts in one
// round-trip. Callers (today: the admin delete handler) use it to
// surface a unified error explaining what blocks the delete — N
// pipelines still reference the profile, M runs are still in flight.
//
// Pipelines is queried directly via jsonb_path_exists. ActiveRuns
// joins runs to those pipelines and filters status IN ('queued',
// 'running'), capturing both rewire-then-delete races and
// in-flight dispatches.
func (s *Store) CountRunnerProfileUsage(ctx context.Context, name string) (RunnerProfileUsage, error) {
	var u RunnerProfileUsage
	err := s.pool.QueryRow(ctx, `
        WITH refs AS (
            SELECT id FROM pipelines
            WHERE jsonb_path_exists(
                definition,
                '$.Jobs[*] ? (@.Profile == $name)',
                jsonb_build_object('name', $1::text)
            )
        )
        SELECT
            (SELECT COUNT(*) FROM refs)::INT AS pipelines,
            (SELECT COUNT(*) FROM runs r
                WHERE r.status IN ('queued', 'running')
                  AND r.pipeline_id IN (SELECT id FROM refs))::INT AS active_runs
    `, name).Scan(&u.Pipelines, &u.ActiveRuns)
	if err != nil {
		return RunnerProfileUsage{}, fmt.Errorf("store: count profile usage %q: %w", name, err)
	}
	return u, nil
}

// DeleteRunnerProfile removes the row. Caller must have already
// checked that no pipeline references the profile name.
func (s *Store) DeleteRunnerProfile(ctx context.Context, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM runner_profiles WHERE id = $1`, toPgUUID(id))
	if err != nil {
		return fmt.Errorf("store: delete runner profile %s: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrRunnerProfileNotFound
	}
	return nil
}

func runnerProfileFromRow(r db.RunnerProfile) (RunnerProfile, error) {
	cfg, err := decodeProfileConfig(r.Config)
	if err != nil {
		return RunnerProfile{}, err
	}
	nodeSel, err := decodeNodeSelector(r.NodeSelector)
	if err != nil {
		return RunnerProfile{}, err
	}
	tolerations, err := decodeTolerations(r.Tolerations)
	if err != nil {
		return RunnerProfile{}, err
	}
	affinity, err := decodePreferredNodeAffinity(r.PreferredNodeAffinity)
	if err != nil {
		return RunnerProfile{}, err
	}
	env, err := decodeProfileEnv(r.Env)
	if err != nil {
		return RunnerProfile{}, err
	}
	keys, err := decodeProfileSecretKeys(r.Secrets)
	if err != nil {
		return RunnerProfile{}, err
	}
	return RunnerProfile{
		ID:                    fromPgUUID(r.ID),
		Name:                  r.Name,
		Description:           r.Description,
		Engine:                r.Engine,
		DefaultImage:          r.DefaultImage,
		DefaultCPURequest:     r.DefaultCpuRequest,
		DefaultCPULimit:       r.DefaultCpuLimit,
		DefaultMemRequest:     r.DefaultMemRequest,
		DefaultMemLimit:       r.DefaultMemLimit,
		MaxCPU:                r.MaxCpu,
		MaxMem:                r.MaxMem,
		Tags:                  append([]string(nil), r.Tags...),
		Config:                cfg,
		NodeSelector:          nodeSel,
		Tolerations:           tolerations,
		PreferredNodeAffinity: affinity,
		Env:                   env,
		SecretKeys:            keys,
		WorkspaceSize:         r.WorkspaceSize,
		WorkspaceStorageClass: r.WorkspaceStorageClass,
		DinDStorageSize:       r.DindStorageSize,
		DinDStorageClass:      r.DindStorageClass,
		CreatedAt:             r.CreatedAt.Time,
		UpdatedAt:             r.UpdatedAt.Time,
	}, nil
}

func encodeProfileConfig(cfg map[string]any) ([]byte, error) {
	if len(cfg) == 0 {
		return []byte("{}"), nil
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("store: marshal runner profile config: %w", err)
	}
	return b, nil
}

func decodeProfileConfig(raw []byte) (map[string]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("store: unmarshal runner profile config: %w", err)
	}
	return out, nil
}

// encodeNodeSelector / decodeNodeSelector handle the JSONB column.
// Empty/nil map serialises to `{}` so the column type stays a valid
// JSON object; the agent engine treats absent + empty identically.
func encodeNodeSelector(ns map[string]string) ([]byte, error) {
	if len(ns) == 0 {
		return []byte("{}"), nil
	}
	b, err := json.Marshal(ns)
	if err != nil {
		return nil, fmt.Errorf("store: marshal node_selector: %w", err)
	}
	return b, nil
}

func decodeNodeSelector(raw []byte) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var out map[string]string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("store: unmarshal node_selector: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// encodeTolerations / decodeTolerations handle the JSONB column.
// Empty/nil slice serialises to `[]`; the agent engine treats absent
// + empty identically.
func encodeTolerations(t []Toleration) ([]byte, error) {
	if len(t) == 0 {
		return []byte("[]"), nil
	}
	b, err := json.Marshal(t)
	if err != nil {
		return nil, fmt.Errorf("store: marshal tolerations: %w", err)
	}
	return b, nil
}

func decodeTolerations(raw []byte) ([]Toleration, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var out []Toleration
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("store: unmarshal tolerations: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// encodePreferredNodeAffinity / decodePreferredNodeAffinity handle the JSONB
// column. Empty/nil slice serialises to `[]`; the agent engine treats absent
// + empty identically.
func encodePreferredNodeAffinity(a []PreferredNodeAffinityTerm) ([]byte, error) {
	if len(a) == 0 {
		return []byte("[]"), nil
	}
	b, err := json.Marshal(a)
	if err != nil {
		return nil, fmt.Errorf("store: marshal preferred_node_affinity: %w", err)
	}
	return b, nil
}

func decodePreferredNodeAffinity(raw []byte) ([]PreferredNodeAffinityTerm, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var out []PreferredNodeAffinityTerm
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("store: unmarshal preferred_node_affinity: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// encodeProfileEnv marshals the plain env map. nil/empty becomes
// "{}" so the JSONB column stays a valid object.
func encodeProfileEnv(env map[string]string) ([]byte, error) {
	if len(env) == 0 {
		return []byte("{}"), nil
	}
	b, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("store: marshal profile env: %w", err)
	}
	return b, nil
}

func decodeProfileEnv(raw []byte) (map[string]string, error) {
	if len(raw) == 0 {
		return map[string]string{}, nil
	}
	out := map[string]string{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("store: unmarshal profile env: %w", err)
	}
	return out, nil
}

// hasPreserveSentinel reports whether any value in the payload is
// the SecretPreserveSentinel — used to short-circuit the existing-row
// fetch in UpdateRunnerProfile so the happy path (operator typed new
// values for every secret) pays zero extra cost.
func hasPreserveSentinel(in map[string]string) bool {
	for _, v := range in {
		if v == SecretPreserveSentinel {
			return true
		}
	}
	return false
}

// resolvePreserveSentinels replaces every SecretPreserveSentinel value
// in `in` with the corresponding entry from `existing`. Keys whose
// preserve target is missing from existing are DROPPED from the
// returned map (preserving a non-existent key is meaningless and
// would otherwise persist the sentinel string as a real secret).
//
// Returns a fresh map; the input is not mutated so callers can hand
// in a payload that's still bound to a request body without
// surprising other readers.
func resolvePreserveSentinels(in, existing map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		if v != SecretPreserveSentinel {
			out[k] = v
			continue
		}
		if ev, ok := existing[k]; ok {
			out[k] = ev
		}
		// else: drop — see godoc.
	}
	return out
}

// encodeProfileSecrets seals each value with the cipher and stores
// the result hex-encoded inside a JSONB object so reads can pull
// individual keys without unmarshaling the whole bag. Empty/nil
// input → "{}", no cipher needed (same fast path as project secrets).
func encodeProfileSecrets(cipher *crypto.Cipher, in map[string]string) ([]byte, error) {
	if len(in) == 0 {
		return []byte("{}"), nil
	}
	if cipher == nil {
		return nil, errors.New("store: profile secrets: cipher not configured")
	}
	enc := make(map[string]string, len(in))
	for k, v := range in {
		ct, err := cipher.Encrypt([]byte(v))
		if err != nil {
			return nil, fmt.Errorf("store: encrypt profile secret %q: %w", k, err)
		}
		enc[k] = hex.EncodeToString(ct)
	}
	b, err := json.Marshal(enc)
	if err != nil {
		return nil, fmt.Errorf("store: marshal profile secrets: %w", err)
	}
	return b, nil
}

// decodeProfileSecrets reverses encodeProfileSecrets, decrypting
// every value. Used on the dispatch path where the scheduler needs
// the actual secret strings to inject into the assignment env.
func decodeProfileSecrets(cipher *crypto.Cipher, raw []byte) (map[string]string, error) {
	if len(raw) == 0 {
		return map[string]string{}, nil
	}
	enc := map[string]string{}
	if err := json.Unmarshal(raw, &enc); err != nil {
		return nil, fmt.Errorf("store: unmarshal profile secrets: %w", err)
	}
	if len(enc) == 0 {
		return map[string]string{}, nil
	}
	if cipher == nil {
		return nil, errors.New("store: profile secrets: cipher not configured")
	}
	out := make(map[string]string, len(enc))
	for k, v := range enc {
		ct, err := hex.DecodeString(v)
		if err != nil {
			return nil, fmt.Errorf("store: hex-decode profile secret %q: %w", k, err)
		}
		plain, err := cipher.Decrypt(ct)
		if err != nil {
			return nil, fmt.Errorf("store: decrypt profile secret %q: %w", k, err)
		}
		out[k] = string(plain)
	}
	return out, nil
}

// decodeProfileSecretKeys returns just the configured secret names,
// sorted, without touching the cipher. Used on the read/list path
// for the admin UI — the values stay encrypted at rest and never
// leave the server's process memory through this surface.
func decodeProfileSecretKeys(raw []byte) ([]string, error) {
	if len(raw) == 0 {
		return []string{}, nil
	}
	enc := map[string]string{}
	if err := json.Unmarshal(raw, &enc); err != nil {
		return nil, fmt.Errorf("store: unmarshal profile secret keys: %w", err)
	}
	keys := make([]string, 0, len(enc))
	for k := range enc {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

// toPgUUID is the inverse of fromPgUUID for the rare path that
// crafts a row directly (most code carries pgtype.UUID through).
func toPgUUID(id uuid.UUID) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: true}
}

// normalizeTags coerces a nil slice to an empty one so the NOT
// NULL `tags TEXT[]` column accepts the row. pgx maps nil → SQL
// NULL but []string{} → '{}'::text[] which is what we want.
func normalizeTags(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
