// Package egress is a forward proxy that only opens connections to an
// allow-list of host:port destinations. It runs as its own pod, so a job's
// NetworkPolicy can make it the only way out: a script that ignores the proxy
// settings gets no network at all instead of a way around the list.
//
// TLS is tunnelled, never decrypted. The list therefore decides on the host the
// client asks to connect to, not on paths or payloads.
package egress

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

const (
	defaultAllowPort = 443
	maxHostLen       = 253 // RFC 1035 limit for a full domain name
	maxLabelLen      = 63
)

var errBadTarget = errors.New("egress: malformed destination")

// target is a validated, normalised destination: lower-case host without a
// trailing dot, or a canonical IP literal.
type target struct {
	host string
	port uint16
}

func (t target) String() string {
	return net.JoinHostPort(t.host, strconv.Itoa(int(t.port)))
}

// Policy is an immutable allow-list, safe for concurrent use.
type Policy struct {
	exact map[target]struct{}
	// wildcard is keyed by the parent domain of a `*.parent` entry.
	wildcard map[target]struct{}
}

// ParsePolicy reads entries of the form `host`, `host:port`, `*.parent` or
// `*.parent:port`; the port defaults to 443. A wildcard covers every depth of
// subdomain but not the parent itself. Blank entries are skipped; any malformed
// one is an error, since a typo silently dropped would surface as a broken build.
func ParsePolicy(entries []string) (Policy, error) {
	p := Policy{
		exact:    make(map[target]struct{}, len(entries)),
		wildcard: make(map[target]struct{}),
	}
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		rest, isWildcard := strings.CutPrefix(entry, "*.")
		t, err := parseTarget(rest, defaultAllowPort)
		if err != nil {
			return Policy{}, fmt.Errorf("egress: allow entry %q: want host[:port] or *.domain[:port]", entry)
		}
		if !isWildcard {
			p.exact[t] = struct{}{}
			continue
		}
		// `*.com` would allow nearly everything while looking like a restriction.
		if _, err := netip.ParseAddr(t.host); err == nil || !strings.Contains(t.host, ".") {
			return Policy{}, fmt.Errorf("egress: allow entry %q: a wildcard needs a domain with at least two labels", entry)
		}
		p.wildcard[t] = struct{}{}
	}
	return p, nil
}

// Len is the number of distinct entries.
func (p Policy) Len() int { return len(p.exact) + len(p.wildcard) }

func (p Policy) allows(t target) bool {
	if _, ok := p.exact[t]; ok {
		return true
	}
	if len(p.wildcard) == 0 {
		return false
	}
	for parent := t.host; ; {
		_, rest, ok := strings.Cut(parent, ".")
		if !ok {
			return false
		}
		if _, ok := p.wildcard[target{host: rest, port: t.port}]; ok {
			return true
		}
		parent = rest
	}
}

// parseTarget validates `host[:port]`. defaultPort 0 makes the port mandatory.
func parseTarget(authority string, defaultPort uint16) (target, error) {
	host, port := authority, defaultPort
	if h, portText, err := net.SplitHostPort(authority); err == nil {
		n, err := strconv.ParseUint(portText, 10, 16)
		if err != nil {
			return target{}, errBadTarget
		}
		host, port = h, uint16(n)
	} else if strings.HasPrefix(authority, "[") && strings.HasSuffix(authority, "]") {
		host = authority[1 : len(authority)-1]
	}
	if port == 0 {
		return target{}, errBadTarget
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return target{}, errBadTarget
		}
		return target{host: addr.Unmap().String(), port: port}, nil
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if !validHostname(host) {
		return target{}, errBadTarget
	}
	return target{host: host, port: port}, nil
}

// validHostname accepts ASCII DNS names, including the underscore some internal
// names use. Internationalised names must be given in punycode, so a look-alike
// can't differ between what is listed and what is resolved.
func validHostname(host string) bool {
	if host == "" || len(host) > maxHostLen {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if label == "" || len(label) > maxLabelLen {
			return false
		}
		for i := range len(label) {
			c := label[i]
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
				return false
			}
		}
	}
	return true
}
