package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gocdnext/gocdnext/agent/internal/egress"
	"github.com/gocdnext/gocdnext/agent/internal/engine"
)

type egressConfig struct {
	listen, adminListen string
	mode                egress.Mode
	policy              egress.Policy
	drain               time.Duration
}

// loadEgressConfig reads GOCDNEXT_EGRESS_*. GOCDNEXT_EGRESS_ALLOW takes entries
// separated by commas or newlines.
func loadEgressConfig(getenv func(string) string) (egressConfig, error) {
	or := func(name, def string) string {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			return v
		}
		return def
	}
	cfg := egressConfig{
		listen:      or("GOCDNEXT_EGRESS_LISTEN", ":3128"),
		adminListen: or("GOCDNEXT_EGRESS_ADMIN_LISTEN", ":9465"),
		mode:        egress.Mode(or("GOCDNEXT_EGRESS_MODE", string(egress.ModeEnforce))),
	}
	var err error
	if cfg.drain, err = time.ParseDuration(or("GOCDNEXT_EGRESS_DRAIN", "5m")); err != nil || cfg.drain < 0 {
		return egressConfig{}, errors.New("GOCDNEXT_EGRESS_DRAIN: want a non-negative duration such as 5m")
	}
	cfg.policy, err = egress.ParsePolicy(strings.FieldsFunc(getenv("GOCDNEXT_EGRESS_ALLOW"), func(r rune) bool {
		return r == ',' || r == '\n'
	}))
	if err != nil {
		return egressConfig{}, fmt.Errorf("GOCDNEXT_EGRESS_ALLOW: %w", err)
	}
	return cfg, nil
}

// runEgressProxy is the `egress-proxy` subcommand: the same image as the agent,
// deployed as its own pod.
func runEgressProxy(logger *slog.Logger, getenv func(string) string) error {
	cfg, err := loadEgressConfig(getenv)
	if err != nil {
		return err
	}
	proxy, err := egress.New(egress.Config{Mode: cfg.mode, Policy: cfg.policy, Logger: logger})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", cfg.listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	adminLn, err := lc.Listen(ctx, "tcp", cfg.adminListen)
	if err != nil {
		_ = ln.Close() // exiting anyway
		return fmt.Errorf("listen (admin): %w", err)
	}
	if cfg.mode == egress.ModeEnforce && cfg.policy.Len() == 0 {
		logger.Warn("egress: the allow-list is empty, every destination will be refused")
	}
	logger.Info("egress proxy started", "version", Version, "mode", string(cfg.mode),
		"allow_entries", cfg.policy.Len(), "listen", cfg.listen, "admin_listen", cfg.adminListen)
	return proxy.Serve(ctx, ln, adminLn, cfg.drain)
}

// jobEgressProxy reads the proxy that job pods are told to use, and what they
// reach without it. The cluster's API server is always in the second group: its
// in-cluster address is an IP, which only a network policy rule can allow.
func jobEgressProxy(getenv func(string) string) (proxy string, noProxy []string, err error) {
	proxy = strings.TrimSpace(getenv("GOCDNEXT_K8S_EGRESS_PROXY"))
	for _, e := range strings.Split(getenv("GOCDNEXT_K8S_EGRESS_NO_PROXY"), ",") {
		if e = strings.TrimSpace(e); e != "" {
			noProxy = append(noProxy, e)
		}
	}
	if err := engine.ValidateEgressProxy(proxy, noProxy); err != nil {
		return "", nil, fmt.Errorf("GOCDNEXT_K8S_EGRESS_PROXY / GOCDNEXT_K8S_EGRESS_NO_PROXY: %w", err)
	}
	if api := getenv("KUBERNETES_SERVICE_HOST"); proxy != "" && api != "" {
		noProxy = append(noProxy, api)
	}
	return proxy, noProxy, nil
}
