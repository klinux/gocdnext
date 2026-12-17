package rpc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/gocdnext/gocdnext/agent/internal/metrics"
)

const (
	defaultJobStopTimeout = 30 * time.Second
	// drainJobStopTimeout is shorter because a drain races SIGKILL: the chart
	// guarantees only 40s past budget+flush, and cleanup workers may use 30.
	drainJobStopTimeout = 8 * time.Second

	defaultReconnectMin = time.Second
	maxReconnectDelay   = 30 * time.Second
	// healthySession is how long a session must last to reset the backoff, so two
	// agents sharing a name don't evict each other in a tight loop.
	healthySession = time.Minute
)

var (
	// ErrRejected marks a registration the server will keep refusing.
	ErrRejected = errors.New("rpc: registration rejected")
	// ErrJobsNotStopped means jobs outlived their cancellation, so the process must
	// exit rather than run new work beside them.
	ErrJobsNotStopped = errors.New("rpc: jobs still running after the stream ended")
)

// Supervise runs sessions until drainTrigger closes, reconnecting when one ends
// (typically a server restart). Jobs do not survive a lost session: the server
// requeues them when the agent registers again. It returns an error only when
// retrying in this process can't help.
func Supervise(ctx context.Context, cfg Config, log *slog.Logger, drainTrigger <-chan struct{}) error {
	if err := cfg.validate(); err != nil {
		return err
	}
	if log == nil {
		log = slog.Default()
	}
	first := cfg.ReconnectMin
	if first <= 0 {
		first = defaultReconnectMin
	}
	delay := first
	for {
		start := time.Now()
		// A Client is single-use: its queues and workers end with Run.
		err := New(cfg, log).Run(ctx, drainTrigger)
		if ctx.Err() != nil || errors.Is(err, ErrRejected) || errors.Is(err, ErrJobsNotStopped) {
			return err
		}
		select {
		case <-drainTrigger:
			// Shutting down anyway. A session that broke at the same moment is not a
			// failed shutdown: its jobs were stopped and the server requeues them.
			if err != nil {
				log.Warn("session ended during shutdown", "err", err)
			}
			return nil
		default:
		}
		if time.Since(start) >= healthySession {
			delay = first
		}
		log.Warn("session ended; reconnecting", "err", err, "in", delay)
		metrics.Reconnects.Inc()
		select {
		case <-drainTrigger:
			return nil
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
		delay = min(delay*2, maxReconnectDelay)
	}
}

func registerError(err error) error {
	switch status.Code(err) {
	case codes.NotFound, codes.Unauthenticated, codes.PermissionDenied, codes.InvalidArgument:
		return fmt.Errorf("%w: %w", ErrRejected, err)
	}
	return err
}

// stopJobs waits for cancelled jobs to finish their own cleanup. Returning
// earlier lets the process exit first and leaves their pods running with no owner.
func (c *Client) stopJobs(draining bool) error {
	limit := c.cfg.JobStopTimeout
	if limit <= 0 {
		limit = defaultJobStopTimeout
	}
	if draining {
		limit = min(limit, drainJobStopTimeout)
	}
	if c.waitJobs(limit) {
		return nil
	}
	c.jobsMu.Lock()
	left := len(c.running)
	c.jobsMu.Unlock()
	c.log.Error("jobs did not stop in time; their pods may be left behind until this agent starts again",
		"jobs", left, "waited", limit)
	return ErrJobsNotStopped
}
