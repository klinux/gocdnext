package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/gocdnext/gocdnext/agent/internal/engine"
)

// deleteOrphans clears job pods a crashed predecessor left behind. A failure is
// not fatal: the pods waste resources but don't affect new jobs.
func deleteOrphans(k *engine.Kubernetes, logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	n, err := k.DeleteOrphanedJobPods(ctx)
	if err != nil {
		logger.Warn("orphaned job pods: cleanup incomplete", "deleted", n, "err", err)
		return
	}
	if n > 0 {
		logger.Info("orphaned job pods deleted", "deleted", n)
	}
}
