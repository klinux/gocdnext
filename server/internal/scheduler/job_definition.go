package scheduler

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gocdnext/gocdnext/server/internal/store"
	"github.com/gocdnext/gocdnext/server/pkg/domain"
)

// maxNotificationDelay is how long after a run's last user job its notifications
// may still be sent. A run that closes later than this was stuck, and the message
// would announce something long past.
const maxNotificationDelay = 24 * time.Hour

// errJobNotInDefinition is terminal: the definition a run executes does not
// change, so a job missing from it can never be dispatched.
var errJobNotInDefinition = errors.New("is not in this run's definition, start a new run")

func decodeRunDefinition(run store.RunForDispatch) (domain.Pipeline, error) {
	var def domain.Pipeline
	if err := json.Unmarshal(run.Definition, &def); err != nil {
		return domain.Pipeline{}, fmt.Errorf("scheduler: decode pipeline: %w", err)
	}
	return def, nil
}

// jobDefinition returns the definition of one of the run's jobs. Synthetic
// notification jobs are not in def.Jobs: theirs is built from the notification at
// the index their name encodes, with the same image, settings and secrets.
func jobDefinition(def domain.Pipeline, projectNotifs []byte, jobName string) (domain.Job, error) {
	if job, ok := findJob(def.Jobs, jobName); ok {
		return job, nil
	}
	idx, isNotif := domain.NotificationIndexFromName(jobName)
	if !isNotif {
		return domain.Job{}, fmt.Errorf("job %q %w", jobName, errJobNotInDefinition)
	}
	n, ok := effectiveNotificationAtIndex(def.Notifications, projectNotifs, idx)
	if !ok {
		return domain.Job{}, fmt.Errorf("notification %d %w", idx, errJobNotInDefinition)
	}
	image, err := domain.ResolvePluginRef(n.Uses)
	if err != nil {
		return domain.Job{}, fmt.Errorf("notification %d: %w", idx, err)
	}
	return domain.Job{
		Name:    jobName,
		Stage:   domain.NotificationStageName,
		Image:   image,
		Tasks:   []domain.Task{{Plugin: &domain.PluginStep{Image: image, Settings: n.With}}},
		Secrets: append([]string(nil), n.Secrets...),
	}, nil
}

// effectiveNotificationAtIndex mirrors the run-create precedence: the definition's
// own list wins whenever it is present (non-nil, even empty). Runs capture the
// list they inherit from the project in that definition; only runs created before
// they did reach the project's current list.
func effectiveNotificationAtIndex(pipelineNotifs []domain.Notification, projectNotifsRaw []byte, idx int) (domain.Notification, bool) {
	source := pipelineNotifs
	if source == nil && len(projectNotifsRaw) > 0 {
		var projectNs []domain.Notification
		if err := json.Unmarshal(projectNotifsRaw, &projectNs); err == nil {
			source = projectNs
		}
	}
	if idx < 0 || idx >= len(source) {
		return domain.Notification{}, false
	}
	return source[idx], true
}

// notificationDue reports whether a notification should be sent: its `on:` trigger
// matches the outcome and the outcome is recent. The age limit covers automatic
// sends only; rerunning the job (attempt > 0) asks for it explicitly.
func notificationDue(on domain.NotificationTrigger, o store.UserStageOutcome, attempt int32) bool {
	if attempt == 0 && o.FinishedAgo > maxNotificationDelay {
		return false
	}
	return store.NotificationTriggerMatches(on, o)
}
