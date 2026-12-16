package egress

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func TestPolicy_Allows(t *testing.T) {
	p, err := ParsePolicy([]string{
		"github.com", " Registry.Example.COM.:5000 ", "", "*.example.org:443", "10.0.0.5:8080", "[2001:db8::1]:443",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if p.Len() != 5 {
		t.Fatalf("len = %d, want 5", p.Len())
	}
	tests := []struct {
		authority string
		want      bool
	}{
		{"github.com:443", true},
		{"GitHub.com.:443", true},
		{"github.com:80", false},
		{"api.github.com:443", false},
		{"evilgithub.com:443", false},
		{"github.com.evil.com:443", false},
		{"registry.example.com:5000", true},
		{"a.example.org:443", true},
		{"a.b.example.org:443", true},
		{"example.org:443", false},
		{"badexample.org:443", false},
		{"a.example.org:8443", false},
		{"10.0.0.5:8080", true},
		{"[::ffff:10.0.0.5]:8080", true},
		{"[2001:db8:0::1]:443", true},
	}
	for _, tt := range tests {
		t.Run(tt.authority, func(t *testing.T) {
			got, err := parseTarget(tt.authority, 0)
			if err != nil {
				t.Fatalf("parse target: %v", err)
			}
			if p.allows(got) != tt.want {
				t.Fatalf("allows = %v, want %v", !tt.want, tt.want)
			}
		})
	}
}

func TestParsePolicy_RejectsMalformedEntries(t *testing.T) {
	for _, entry := range []string{
		"*", "*.", "*.com", "*.10.0.0.5", "a.*.com", "https://github.com", "github.com/path", "github.com:0",
		"github.com:99999", "github.com:https", "exämple.com", "a..b", "host name", ":443",
		strings.Repeat("a", 64) + ".com", strings.Repeat("a.", 127) + "com",
	} {
		t.Run(entry, func(t *testing.T) {
			if _, err := ParsePolicy([]string{"ok.example.com", entry}); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestParseTarget_Rejects(t *testing.T) {
	for _, authority := range []string{"", "github.com", "github.com:", "user@github.com:443", "[fe80::1%eth0]:443", "a\r\nb:443", "::1"} {
		t.Run(authority, func(t *testing.T) {
			if _, err := parseTarget(authority, 0); !errors.Is(err, errBadTarget) {
				t.Fatalf("err = %v, want errBadTarget", err)
			}
		})
	}
}

func TestBlockedAddr(t *testing.T) {
	tests := map[string]bool{
		"127.0.0.1": true, "::1": true, "0.0.0.0": true, "::": true,
		"169.254.169.254": true, "::ffff:169.254.169.254": true, "64:ff9b::a9fe:a9fe": true,
		"fe80::1": true, "fe80::1%eth0": true, "fd00:ec2::254": true, "100.100.100.200": true, "224.0.0.1": true,
		"10.0.0.1": false, "192.168.1.1": false, "fd12::1": false, "1.1.1.1": false, "64:ff9b::101:101": false,
	}
	for addr, want := range tests {
		if got := blockedAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("blockedAddr(%s) = %v, want %v", addr, got, want)
		}
	}
}

func FuzzParseTarget(f *testing.F) {
	for _, s := range []string{"github.com:443", "[::1]:80", "a:b:c", "*.x:1", "\x00:1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := parseTarget(s, 443)
		if err != nil {
			return
		}
		again, err := parseTarget(got.String(), 0)
		if err != nil || again != got {
			t.Fatalf("not stable: %q -> %v -> %v (%v)", s, got, again, err)
		}
	})
}
