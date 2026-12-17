package store_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/gocdnext/gocdnext/server/internal/dbtest"
	"github.com/gocdnext/gocdnext/server/internal/store"
	"github.com/gocdnext/gocdnext/server/pkg/domain"
)

// A run's snapshot holds the notifications it was created with, inherited or not,
// and creation never turns "declared empty" (opt-out) into "inherit".
func TestCreateRun_SnapshotsEffectiveNotifications(t *testing.T) {
	project := []domain.Notification{{On: domain.NotifyOnAlways, Uses: "example.com/project@v1"}}
	own := []domain.Notification{{On: domain.NotifyOnAlways, Uses: "example.com/own@v1"}}
	tests := []struct {
		name              string
		pipeline, project []domain.Notification
		want              []string
		wantNil           bool
	}{
		{"inherited", nil, project, []string{"example.com/project@v1"}, false},
		{"pipeline wins", own, project, []string{"example.com/own@v1"}, false},
		{"pipeline opts out", []domain.Notification{}, project, nil, false},
		{"none anywhere", nil, nil, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool := dbtest.SetupPool(t)
			ctx := t.Context()
			s := store.New(pool)
			pipelineID, materialID, _ := seedPipeline(t, pool, false)
			p, err := s.GetPipelineByID(ctx, pipelineID)
			if err != nil {
				t.Fatalf("pipeline: %v", err)
			}
			p.Notifications = tt.pipeline
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if _, err := pool.Exec(ctx, `UPDATE pipelines SET definition=$2 WHERE id=$1`, pipelineID, raw); err != nil {
				t.Fatalf("set pipeline notifications: %v", err)
			}
			notifs, err := json.Marshal(tt.project)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if _, err := pool.Exec(ctx, `UPDATE projects SET notifications=$1`, notifs); err != nil {
				t.Fatalf("set project notifications: %v", err)
			}
			run, err := s.CreateRunFromModification(ctx, store.CreateRunFromModificationInput{
				PipelineID: pipelineID, MaterialID: materialID, Revision: "rev1", Branch: "main",
				Provider: "github", Delivery: "d1", TriggeredBy: "system:webhook",
			})
			if err != nil {
				t.Fatalf("create run: %v", err)
			}
			var got domain.Pipeline
			if err := json.Unmarshal([]byte(runDefinitionText(t, pool, ctx, run.RunID)), &got); err != nil {
				t.Fatalf("decode snapshot: %v", err)
			}
			if (got.Notifications == nil) != tt.wantNil {
				t.Errorf("notifications = %#v, want nil %v", got.Notifications, tt.wantNil)
			}
			if len(got.Notifications) != len(tt.want) {
				t.Fatalf("notifications = %+v, want %v", got.Notifications, tt.want)
			}
			for i, uses := range tt.want {
				if got.Notifications[i].Uses != uses {
					t.Errorf("notification %d = %q, want %q", i, got.Notifications[i].Uses, uses)
				}
			}
			if len(got.Jobs) != len(p.Jobs) || len(got.Materials) != len(p.Materials) {
				t.Errorf("snapshot lost part of the pipeline: %+v", got)
			}
		})
	}
}

// config_digest identifies the definition a PR-head run executes, so it has to
// cover the inherited notifications as well.
func TestCreatePRHeadRun_DigestCoversInheritedNotifications(t *testing.T) {
	s, ctx, projectID, materialID, pool := seedPRHead(t)
	enablePRHead(t, s, ctx)
	if err := s.SetProjectNotifications(ctx, projectID, []domain.Notification{
		{On: domain.NotifyOnAlways, Uses: "example.com/project@v1"},
	}); err != nil {
		t.Fatalf("notifications: %v", err)
	}
	run, _, err := s.CreatePRHeadRun(ctx, prHeadInput(projectID, materialID, prHeadDef()))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	var stored domain.Pipeline
	if err := json.Unmarshal([]byte(runDefinitionText(t, pool, ctx, run.RunID)), &stored); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(stored.Notifications) != 1 {
		t.Fatalf("snapshot notifications = %+v, want the project's", stored.Notifications)
	}
	// JSONB does not keep the original bytes, so hash a re-serialisation.
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	sum := sha256.Sum256(raw)
	var digest string
	if err := pool.QueryRow(ctx, `SELECT cause_detail->>'config_digest' FROM runs WHERE id=$1`, run.RunID).Scan(&digest); err != nil {
		t.Fatalf("digest: %v", err)
	}
	if want := hex.EncodeToString(sum[:]); digest != want {
		t.Fatalf("config_digest = %s, want %s", digest, want)
	}
}
