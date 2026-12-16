package egress

import (
	"errors"
	"fmt"
	"net/netip"
	"syscall"
)

var errBlockedAddress = errors.New("egress: address is not reachable through the proxy")

var (
	// Metadata endpoints outside the link-local ranges.
	metadataV6      = netip.MustParsePrefix("fd00:ec2::/32")
	metadataAlibaba = netip.MustParseAddr("100.100.100.200")
	nat64           = netip.MustParsePrefix("64:ff9b::/96")
)

// blockedAddr reports addresses the proxy never dials, in any mode and whatever
// the allow-list says: its own loopback, and cloud metadata, which would hand a
// job the proxy's node identity. Private ranges are allowed on purpose, since
// internal registries live there.
func blockedAddr(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	if nat64.Contains(addr) {
		b := addr.As16()
		addr = netip.AddrFrom4([4]byte(b[12:16]))
	}
	return addr.IsLoopback() || addr.IsUnspecified() || addr.IsMulticast() ||
		addr.IsLinkLocalUnicast() || addr == metadataAlibaba || metadataV6.Contains(addr)
}

// guardDial is a net.Dialer.Control hook. It sees the address actually being
// connected to, after DNS, so a listed name that resolves (or rebinds) to a
// blocked address is still refused.
func guardDial(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("egress: parse dial address: %w", err)
	}
	if blockedAddr(ap.Addr()) {
		return errBlockedAddress
	}
	return nil
}
