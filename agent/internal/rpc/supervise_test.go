package rpc_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/gocdnext/gocdnext/agent/internal/engine"
	"github.com/gocdnext/gocdnext/agent/internal/rpc"
	gocdnextv1 "github.com/gocdnext/gocdnext/proto/gen/go/gocdnext/v1"
)

// droppingServer assigns one job per stream and, once the job is running, ends
// the stream the way a replaced server does.
type droppingServer struct {
	gocdnextv1.UnimplementedAgentServiceServer
	registers   atomic.Int32
	registerErr error
	jobRunning  chan struct{}
}

func (s *droppingServer) Register(context.Context, *gocdnextv1.RegisterRequest) (*gocdnextv1.RegisterResponse, error) {
	s.registers.Add(1)
	if s.registerErr != nil {
		return nil, s.registerErr
	}
	return &gocdnextv1.RegisterResponse{SessionId: "s", HeartbeatSeconds: 1}, nil
}

func (s *droppingServer) Connect(stream gocdnextv1.AgentService_ConnectServer) error {
	if err := stream.Send(&gocdnextv1.ServerMessage{Kind: &gocdnextv1.ServerMessage_Assign{
		Assign: &gocdnextv1.JobAssignment{
			RunId: "run", JobId: "job", Name: "build",
			Tasks: []*gocdnextv1.TaskSpec{{Kind: &gocdnextv1.TaskSpec_Script{Script: "true"}}},
		},
	}}); err != nil {
		return err
	}
	select {
	case <-s.jobRunning:
	case <-stream.Context().Done():
	}
	return status.Error(codes.Unavailable, "server going away")
}

// slowCleanupEngine stands in for a job pod: it runs until cancelled and then
// takes `cleanup` to remove what it created.
type slowCleanupEngine struct {
	fakeEngine
	cleanup time.Duration
	running chan struct{}
	cleaned atomic.Int32
}

func (e *slowCleanupEngine) RunScript(ctx context.Context, _ engine.ScriptSpec) (int, error) {
	e.running <- struct{}{}
	<-ctx.Done()
	time.Sleep(e.cleanup)
	e.cleaned.Add(1)
	return -1, ctx.Err()
}

func dropFixture(t *testing.T, cleanup time.Duration) (*droppingServer, *slowCleanupEngine, rpc.Config) {
	t.Helper()
	running := make(chan struct{})
	srv := &droppingServer{jobRunning: running}
	eng := &slowCleanupEngine{fakeEngine: "kubernetes", cleanup: cleanup, running: running}
	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	gocdnextv1.RegisterAgentServiceServer(gs, srv)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	return srv, eng, rpc.Config{
		ServerAddr: "passthrough:///bufnet", AgentID: "a", Token: "t", Capacity: 1,
		Heartbeat: 20 * time.Millisecond, WorkspaceRoot: t.TempDir(), Engine: eng,
		DialOpts: []grpc.DialOption{
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		},
	}
}

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// Returning before the job removed its pod lets the process exit and orphan it.
func TestRun_WaitsForJobCleanupWhenStreamDrops(t *testing.T) {
	_, eng, cfg := dropFixture(t, 300*time.Millisecond)
	err := rpc.New(cfg, discardLog()).Run(context.Background(), make(chan struct{}))
	if got := eng.cleaned.Load(); got != 1 {
		t.Fatalf("Run returned with %d of 1 jobs cleaned up", got)
	}
	if status.Code(err) != codes.Unavailable {
		t.Errorf("err = %v, want the server's Unavailable", err)
	}
}

func TestRun_BoundsTheWaitForJobCleanup(t *testing.T) {
	_, eng, cfg := dropFixture(t, 2*time.Second)
	cfg.JobStopTimeout = 50 * time.Millisecond
	start := time.Now()
	err := rpc.New(cfg, discardLog()).Run(context.Background(), make(chan struct{}))
	if !errors.Is(err, rpc.ErrJobsNotStopped) {
		t.Errorf("err = %v, want ErrJobsNotStopped", err)
	}
	if eng.cleaned.Load() != 0 || time.Since(start) > 1500*time.Millisecond {
		t.Errorf("Run waited %s past a 50ms limit", time.Since(start))
	}
}

func TestSupervise_ReconnectsAfterStreamDrop(t *testing.T) {
	srv, eng, cfg := dropFixture(t, 0)
	cfg.ReconnectMin = time.Millisecond
	drain := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- rpc.Supervise(context.Background(), cfg, discardLog(), drain) }()

	deadline := time.Now().Add(5 * time.Second)
	for eng.cleaned.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := srv.registers.Load(); got < 3 {
		t.Fatalf("registered %d times, want a new session per drop", got)
	}
	close(drain)
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("err after drain = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Supervise ignored the drain trigger")
	}
}

func TestSupervise_DrainInterruptsBackoff(t *testing.T) {
	srv, _, cfg := dropFixture(t, 0)
	srv.registerErr = status.Error(codes.Internal, "db down")
	cfg.ReconnectMin = time.Hour
	drain := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- rpc.Supervise(context.Background(), cfg, discardLog(), drain) }()
	for srv.registers.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	close(drain)
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("err = %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("drain did not interrupt the backoff")
	}
}

// Retrying these can't help: exit so the supervisor makes the misconfiguration
// visible. A leftover job also needs the process to end.
func TestSupervise_ReturnsPermanentErrors(t *testing.T) {
	for _, code := range []codes.Code{codes.NotFound, codes.Unauthenticated, codes.PermissionDenied, codes.InvalidArgument} {
		t.Run(code.String(), func(t *testing.T) {
			srv, _, cfg := dropFixture(t, 0)
			srv.registerErr = status.Error(code, "no")
			cfg.ReconnectMin = time.Millisecond
			err := rpc.Supervise(context.Background(), cfg, discardLog(), make(chan struct{}))
			if status.Code(err) != code || srv.registers.Load() != 1 {
				t.Errorf("err = %v after %d registers, want %s after 1", err, srv.registers.Load(), code)
			}
		})
	}
	t.Run("jobs not stopped", func(t *testing.T) {
		_, _, cfg := dropFixture(t, time.Second)
		cfg.JobStopTimeout, cfg.ReconnectMin = 10*time.Millisecond, time.Millisecond
		if err := rpc.Supervise(context.Background(), cfg, discardLog(), make(chan struct{})); !errors.Is(err, rpc.ErrJobsNotStopped) {
			t.Errorf("err = %v, want ErrJobsNotStopped", err)
		}
	})
	t.Run("invalid config", func(t *testing.T) {
		if err := rpc.Supervise(context.Background(), rpc.Config{}, discardLog(), make(chan struct{})); err == nil {
			t.Error("invalid config accepted")
		}
	})
}
