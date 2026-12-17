package scheduler

import (
	"context"

	"github.com/gocdnext/gocdnext/server/internal/store"
)

const derivedFromPullRequestError = "pull request: this run descends from a pull request, or its origin can no longer be verified, and does not have the pull request restrictions, so it can't execute. Start a new run from the branch"

// refuseDerivedFromPullRequest fails every ready job of a run that descends from a
// pull request, or has an unverifiable origin, under a trusted cause. The store no longer creates such runs; this
// covers the ones that already existed, whatever put them back in the queue.
//
// It is called before anything with an effect: secrets, id_tokens, cluster
// credentials, native deploys and agent assignment. Later stages, notifications
// included, get here when they become ready.
func (s *Scheduler) refuseDerivedFromPullRequest(ctx context.Context, jobs []store.DispatchableJob) {
	for _, job := range jobs {
		s.failJobWithError(ctx, job, derivedFromPullRequestError)
	}
}
