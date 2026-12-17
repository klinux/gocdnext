package projects_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gocdnext/gocdnext/server/internal/api/authapi"
	"github.com/gocdnext/gocdnext/server/internal/api/projects"
	"github.com/gocdnext/gocdnext/server/internal/dbtest"
	"github.com/gocdnext/gocdnext/server/internal/store"
)

func environmentsRouter(t *testing.T) (http.Handler, *store.Store, *pgxpool.Pool) {
	t.Helper()
	pool := dbtest.SetupPool(t)
	s := store.New(pool)
	h := projects.NewHandler(s, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r := chi.NewRouter()
	r.Get("/api/v1/projects/{slug}/environments", h.ListEnvironments)
	r.Get("/api/v1/projects/{slug}/environments/{envID}/deployments", h.ListEnvironmentDeployments)
	r.Post("/api/v1/projects/{slug}/environments/{envID}/rollback", h.RollbackEnvironment)
	r.Post("/api/v1/projects/{slug}/environments/{envID}/redeploy", h.RedeployCurrentEnvironment)
	r.Delete("/api/v1/projects/{slug}/environments/{envID}", h.DeleteEnvironment)
	return r, s, pool
}

// deleteEnvReq issues DELETE /environments/{envID}; a nil user models auth
// disabled (treated as admin), otherwise the user rides the request context.
func deleteEnvReq(t *testing.T, router http.Handler, slug, envID string, user *store.User) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete,
		"/api/v1/projects/"+slug+"/environments/"+envID, nil)
	if user != nil {
		req = req.WithContext(authapi.WithUser(req.Context(), *user))
	}
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	return rr.Code
}

func postRollback(t *testing.T, router http.Handler, slug, envID, toRevision string) int {
	t.Helper()
	body := strings.NewReader(`{"to_revision_id":"` + toRevision + `"}`)
	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/projects/"+slug+"/environments/"+envID+"/rollback", body)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	return rr.Code
}

func postRedeploy(t *testing.T, router http.Handler, slug, envID string) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/projects/"+slug+"/environments/"+envID+"/redeploy", nil)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	return rr.Code
}

// mustMarkSuccess finalizes a revision to success directly — the
// dispatch/result wiring is exercised in the scheduler/store tests;
// here we only need a finalized row for the read path.
func mustMarkSuccess(t *testing.T, pool *pgxpool.Pool, revID uuid.UUID) {
	t.Helper()
	_, err := pool.Exec(context.Background(),
		`UPDATE deployment_revisions SET status='success', finished_at=NOW() WHERE id=$1`, revID)
	if err != nil {
		t.Fatalf("mark success: %v", err)
	}
}

func seedProjectForEnv(t *testing.T, s *store.Store, slug string) uuid.UUID {
	t.Helper()
	if _, err := s.ApplyProject(t.Context(), store.ApplyProjectInput{Slug: slug, Name: slug}); err != nil {
		t.Fatalf("seed project %s: %v", slug, err)
	}
	d, err := s.GetProjectDetail(t.Context(), slug, 1)
	if err != nil {
		t.Fatalf("project detail %s: %v", slug, err)
	}
	return d.Project.ID
}

func TestDeleteEnvironment_Handler(t *testing.T) {
	router, s, _ := environmentsRouter(t)
	ctx := t.Context()
	projectID := seedProjectForEnv(t, s, "envdel")

	// Malformed id → 400 before any authz/store work.
	if code := deleteEnvReq(t, router, "envdel", "not-a-uuid", nil); code != http.StatusBadRequest {
		t.Fatalf("malformed id: got %d, want 400", code)
	}

	envID, err := s.EnsureEnvironment(ctx, projectID, "prod")
	if err != nil {
		t.Fatalf("EnsureEnvironment: %v", err)
	}

	// A maintainer is refused (403) and the env survives — the cascade is admin-only.
	maintainer := store.User{ID: uuid.New(), Role: store.RoleMaintainer}
	if code := deleteEnvReq(t, router, "envdel", envID.String(), &maintainer); code != http.StatusForbidden {
		t.Fatalf("maintainer delete: got %d, want 403", code)
	}
	if envs, _ := s.ListEnvironments(ctx, projectID); len(envs) != 1 {
		t.Fatalf("403 path removed the env: %+v", envs)
	}

	admin := store.User{ID: uuid.New(), Role: store.RoleAdmin}

	// An admin naming an absent env → 404.
	if code := deleteEnvReq(t, router, "envdel", uuid.New().String(), &admin); code != http.StatusNotFound {
		t.Fatalf("absent env: got %d, want 404", code)
	}

	// The admin deletes the real env → 204, and it's gone.
	if code := deleteEnvReq(t, router, "envdel", envID.String(), &admin); code != http.StatusNoContent {
		t.Fatalf("admin delete: got %d, want 204", code)
	}
	if envs, _ := s.ListEnvironments(ctx, projectID); len(envs) != 0 {
		t.Fatalf("env survived admin delete: %+v", envs)
	}

	// Auth disabled (no user in context) is treated as admin.
	envID2, err := s.EnsureEnvironment(ctx, projectID, "prod")
	if err != nil {
		t.Fatalf("EnsureEnvironment (re-create): %v", err)
	}
	if code := deleteEnvReq(t, router, "envdel", envID2.String(), nil); code != http.StatusNoContent {
		t.Fatalf("auth-disabled delete: got %d, want 204", code)
	}

	// An env with an in-flight deploy (an in_progress revision) → 409 even for an
	// admin: deleting it would cascade the revision out from under the running job.
	active, err := s.EnsureEnvironment(ctx, projectID, "prod-active")
	if err != nil {
		t.Fatalf("EnsureEnvironment (active): %v", err)
	}
	if _, err := s.CreateDeploymentRevision(ctx, store.CreateDeploymentRevisionInput{
		EnvironmentID: active, Attempt: 0, Version: "9.9.inflight",
	}); err != nil {
		t.Fatalf("CreateDeploymentRevision: %v", err)
	}
	if code := deleteEnvReq(t, router, "envdel", active.String(), &admin); code != http.StatusConflict {
		t.Fatalf("active-deploy delete: got %d, want 409", code)
	}
	if envs, _ := s.ListEnvironments(ctx, projectID); len(envs) != 1 {
		t.Fatalf("409 path removed the active env: %+v", envs)
	}
}

func TestListEnvironments_ShapeAndCurrent(t *testing.T) {
	router, s, pool := environmentsRouter(t)
	ctx := t.Context()
	projectID := seedProjectForEnv(t, s, "demo")

	// staging: no deploy → current must be explicit null.
	if _, err := s.EnsureEnvironment(ctx, projectID, "staging"); err != nil {
		t.Fatalf("ensure staging: %v", err)
	}
	// production: a successful deploy → current populated.
	prod, _ := s.EnsureEnvironment(ctx, projectID, "production")
	rev, err := s.CreateDeploymentRevision(ctx, store.CreateDeploymentRevisionInput{
		EnvironmentID: prod, Attempt: 0, Version: "1.42.abc", DeployedBy: "alice",
	})
	if err != nil {
		t.Fatalf("create revision: %v", err)
	}
	mustMarkSuccess(t, pool, rev)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/demo/environments", nil)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}

	body := rr.Body.String()
	// Contract: an undeployed env emits "current":null, never an
	// absent field (the TS type is DeploymentRecord | null).
	if !strings.Contains(body, `"current":null`) {
		t.Fatalf("expected an explicit \"current\":null in body, got: %s", body)
	}

	var resp struct {
		Environments []struct {
			Name         string `json:"name"`
			TotalDeploys int64  `json:"total_deploys"`
			Current      *struct {
				Version string `json:"version"`
				Status  string `json:"status"`
			} `json:"current"`
		} `json:"environments"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Environments) != 2 {
		t.Fatalf("got %d environments, want 2", len(resp.Environments))
	}
	byName := map[string]*struct {
		Version string `json:"version"`
		Status  string `json:"status"`
	}{}
	totalsByName := map[string]int64{}
	for _, e := range resp.Environments {
		byName[e.Name] = e.Current
		totalsByName[e.Name] = e.TotalDeploys
	}
	if byName["staging"] != nil {
		t.Errorf("staging.current = %+v, want null", byName["staging"])
	}
	if totalsByName["staging"] != 0 {
		t.Errorf("staging.total_deploys = %d, want 0", totalsByName["staging"])
	}
	if c := byName["production"]; c == nil || c.Version != "1.42.abc" || c.Status != "success" {
		t.Errorf("production.current = %+v, want version 1.42.abc / success", c)
	}
	if totalsByName["production"] != 1 {
		t.Errorf("production.total_deploys = %d, want 1", totalsByName["production"])
	}
}

func TestListEnvironmentDeployments_CrossProject404(t *testing.T) {
	router, s, _ := environmentsRouter(t)
	ctx := t.Context()
	seedProjectForEnv(t, s, "demo")
	otherID := seedProjectForEnv(t, s, "other")

	// An environment that belongs to "other", read through "demo".
	otherEnv, _ := s.EnsureEnvironment(ctx, otherID, "production")

	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/projects/demo/environments/"+otherEnv.String()+"/deployments", nil)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("cross-project read status = %d, want 404 (scope guard)", rr.Code)
	}
}

func TestListEnvironmentDeployments_IncludesTotal(t *testing.T) {
	router, s, pool := environmentsRouter(t)
	ctx := t.Context()
	projectID := seedProjectForEnv(t, s, "history-total")
	envID, _ := s.EnsureEnvironment(ctx, projectID, "production")

	var currentRev uuid.UUID
	for i, rev := range []struct {
		version   string
		createdAt string
	}{
		{"1.0.0", "2026-06-13T10:00:00Z"},
		{"1.1.0", "2026-06-13T11:00:00Z"},
		{"1.2.0", "2026-06-13T12:00:00Z"},
	} {
		revID, err := s.CreateDeploymentRevision(ctx, store.CreateDeploymentRevisionInput{
			EnvironmentID: envID,
			Version:       rev.version,
			Attempt:       int32(i),
		})
		if err != nil {
			t.Fatalf("create revision %s: %v", rev.version, err)
		}
		if _, err := pool.Exec(ctx,
			`UPDATE deployment_revisions SET created_at = $2::timestamptz WHERE id = $1`,
			revID, rev.createdAt,
		); err != nil {
			t.Fatalf("set created_at %s: %v", rev.version, err)
		}
		if rev.version == "1.2.0" {
			currentRev = revID
			mustMarkSuccess(t, pool, revID)
		}
	}

	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/projects/history-total/environments/"+envID.String()+"/deployments?limit=2", nil)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}

	var resp struct {
		Deployments []struct {
			Version string `json:"version"`
		} `json:"deployments"`
		Total       int64  `json:"total"`
		NextCursor  string `json:"next_cursor"`
		Environment struct {
			Name              string  `json:"name"`
			TotalDeploys      int64   `json:"total_deploys"`
			CurrentRevisionID *string `json:"current_revision_id"`
		} `json:"environment"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Deployments) != 2 {
		t.Fatalf("deployments len = %d, want limited page of 2", len(resp.Deployments))
	}
	if resp.Total != 3 {
		t.Fatalf("total = %d, want full history count 3", resp.Total)
	}
	if resp.NextCursor == "" {
		t.Fatal("next_cursor empty for limited first page")
	}
	if resp.Environment.Name != "production" || resp.Environment.TotalDeploys != 3 {
		t.Fatalf("environment = %+v, want production/3", resp.Environment)
	}
	if resp.Environment.CurrentRevisionID == nil || *resp.Environment.CurrentRevisionID != currentRev.String() {
		t.Fatalf("current_revision_id = %v, want %s", resp.Environment.CurrentRevisionID, currentRev)
	}

	req = httptest.NewRequest(http.MethodGet,
		"/api/v1/projects/history-total/environments/"+envID.String()+"/deployments?limit=2&cursor="+resp.NextCursor, nil)
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("second page status = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}
	var page2 struct {
		Deployments []struct {
			Version string `json:"version"`
		} `json:"deployments"`
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &page2); err != nil {
		t.Fatalf("decode second page: %v", err)
	}
	if len(page2.Deployments) != 1 || page2.Deployments[0].Version != "1.0.0" {
		t.Fatalf("second page deployments = %+v, want only 1.0.0", page2.Deployments)
	}
	if page2.NextCursor != "" {
		t.Fatalf("second page next_cursor = %q, want empty", page2.NextCursor)
	}

	req = httptest.NewRequest(http.MethodGet,
		"/api/v1/projects/history-total/environments/"+envID.String()+"/deployments?cursor=not-a-cursor", nil)
	rr = httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("malformed cursor status = %d, want 400", rr.Code)
	}
}

func TestRollbackEnvironment_ErrorMapping(t *testing.T) {
	router, s, pool := environmentsRouter(t)
	ctx := t.Context()
	projectID := seedProjectForEnv(t, s, "demo")
	envID, _ := s.EnsureEnvironment(ctx, projectID, "production")

	// in_progress revision → 422 (not a successful deploy).
	inProgress, _ := s.CreateDeploymentRevision(ctx, store.CreateDeploymentRevisionInput{
		EnvironmentID: envID, Version: "wip",
	})
	// success revision but run garbage-collected (job_run NULL) → 422.
	runGone, _ := s.CreateDeploymentRevision(ctx, store.CreateDeploymentRevisionInput{
		EnvironmentID: envID, Version: "orphan",
	})
	if _, err := pool.Exec(ctx,
		`UPDATE deployment_revisions SET status='success', finished_at=NOW() WHERE id=$1`, runGone); err != nil {
		t.Fatalf("mark success: %v", err)
	}

	tests := []struct {
		name  string
		envID string
		rev   string
		want  int
	}{
		{"not a deploy success", envID.String(), inProgress.String(), http.StatusUnprocessableEntity},
		{"run garbage-collected", envID.String(), runGone.String(), http.StatusUnprocessableEntity},
		{"unknown revision", envID.String(), uuid.NewString(), http.StatusNotFound},
		{"malformed revision id", envID.String(), "not-a-uuid", http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := postRollback(t, router, "demo", tt.envID, tt.rev); got != tt.want {
				t.Fatalf("status = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestRedeployCurrentEnvironment_ErrorMapping(t *testing.T) {
	router, s, _ := environmentsRouter(t)
	ctx := t.Context()
	projectID := seedProjectForEnv(t, s, "redeploy-demo")
	envID, _ := s.EnsureEnvironment(ctx, projectID, "production")

	tests := []struct {
		name  string
		envID string
		want  int
	}{
		{"no current deploy", envID.String(), http.StatusUnprocessableEntity},
		{"unknown environment", uuid.NewString(), http.StatusNotFound},
		{"malformed environment id", "not-a-uuid", http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := postRedeploy(t, router, "redeploy-demo", tt.envID); got != tt.want {
				t.Fatalf("status = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestListEnvironments_UnknownProject404(t *testing.T) {
	router, _, _ := environmentsRouter(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/nope/environments", nil)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rr.Code)
	}
}

// A deploy made by a run that descends from a pull request must not be repeated by a
// rollback or a redeploy: both rerun its job.
func TestRollbackAndRedeploy_RefuseDeploysDerivedFromAPullRequest(t *testing.T) {
	router, s, pool := environmentsRouter(t)
	ctx := t.Context()
	projectID := seedProjectForEnv(t, s, "derived-demo")
	envID, err := s.EnsureEnvironment(ctx, projectID, "production")
	if err != nil {
		t.Fatalf("environment: %v", err)
	}
	var jobID uuid.UUID
	if err := pool.QueryRow(ctx, `
		WITH p AS (INSERT INTO pipelines (project_id, name, definition, definition_raw) VALUES ($1, 'release', '{}', '{}') RETURNING id),
		     r AS (INSERT INTO runs (pipeline_id, counter, cause, status, revisions, from_pull_request)
		           SELECT id, 1, 'upstream', 'success', '{}', true FROM p RETURNING id),
		     st AS (INSERT INTO stage_runs (run_id, name, ordinal, status) SELECT id, 'deploy', 0, 'success' FROM r RETURNING id, run_id)
		INSERT INTO job_runs (run_id, stage_run_id, name, status) SELECT run_id, id, 'ship', 'success' FROM st RETURNING id`,
		projectID).Scan(&jobID); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	revID, err := s.CreateDeploymentRevision(ctx, store.CreateDeploymentRevisionInput{EnvironmentID: envID, Version: "1.0.0"})
	if err != nil {
		t.Fatalf("revision: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE deployment_revisions SET status='success', finished_at=NOW(), job_run_id=$2 WHERE id=$1`, revID, jobID); err != nil {
		t.Fatalf("revision: %v", err)
	}

	if got := postRollback(t, router, "derived-demo", envID.String(), revID.String()); got != http.StatusUnprocessableEntity {
		t.Errorf("rollback status = %d, want 422", got)
	}
	if got := postRedeploy(t, router, "derived-demo", envID.String()); got != http.StatusUnprocessableEntity {
		t.Errorf("redeploy status = %d, want 422", got)
	}
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM job_runs WHERE id=$1`, jobID).Scan(&status); err != nil || status != "success" {
		t.Errorf("job status = %q (%v), want it untouched", status, err)
	}
}
