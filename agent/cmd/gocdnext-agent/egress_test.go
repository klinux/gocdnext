package main

import (
	"strings"
	"testing"
	"time"

	"github.com/gocdnext/gocdnext/agent/internal/egress"
)

func TestLoadEgressConfig(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		mode    egress.Mode
		entries int
		wantErr bool
	}{
		{name: "defaults refuse everything", mode: egress.ModeEnforce},
		{name: "commas and newlines", env: map[string]string{"GOCDNEXT_EGRESS_ALLOW": "a.example.com, b.example.com:8443\n*.example.org\n"}, mode: egress.ModeEnforce, entries: 3},
		{name: "observe", env: map[string]string{"GOCDNEXT_EGRESS_MODE": "observe"}, mode: egress.ModeObserve},
		{name: "bad entry", env: map[string]string{"GOCDNEXT_EGRESS_ALLOW": "https://a.example.com"}, wantErr: true},
		{name: "bad drain", env: map[string]string{"GOCDNEXT_EGRESS_DRAIN": "soon"}, wantErr: true},
		{name: "negative drain", env: map[string]string{"GOCDNEXT_EGRESS_DRAIN": "-1s"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadEgressConfig(func(k string) string { return tt.env[k] })
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			if cfg.mode != tt.mode || cfg.policy.Len() != tt.entries || cfg.drain != 5*time.Minute {
				t.Fatalf("got mode=%s entries=%d drain=%s", cfg.mode, cfg.policy.Len(), cfg.drain)
			}
		})
	}
}

func TestJobEgressProxy(t *testing.T) {
	const proxy = "http://proxy.ci.svc:3128"
	tests := []struct {
		name        string
		env         map[string]string
		wantProxy   string
		wantNoProxy string
		wantErr     bool
	}{
		{name: "off", env: map[string]string{"KUBERNETES_SERVICE_HOST": "10.0.0.1"}},
		{
			name: "api server is always direct",
			env: map[string]string{
				"GOCDNEXT_K8S_EGRESS_PROXY": proxy, "GOCDNEXT_K8S_EGRESS_NO_PROXY": ".svc, ,x.example",
				"KUBERNETES_SERVICE_HOST": "10.0.0.1",
			},
			wantProxy: proxy, wantNoProxy: ".svc x.example 10.0.0.1",
		},
		{name: "outside a cluster", env: map[string]string{"GOCDNEXT_K8S_EGRESS_PROXY": proxy}, wantProxy: proxy},
		{name: "bad url", env: map[string]string{"GOCDNEXT_K8S_EGRESS_PROXY": "proxy:3128"}, wantErr: true},
		{name: "list without a proxy", env: map[string]string{"GOCDNEXT_K8S_EGRESS_NO_PROXY": ".svc"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, noProxy, err := jobEgressProxy(func(k string) string { return tt.env[k] })
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.wantProxy || strings.Join(noProxy, " ") != tt.wantNoProxy {
				t.Errorf("got %q %q, want %q %q", got, noProxy, tt.wantProxy, tt.wantNoProxy)
			}
		})
	}
}
