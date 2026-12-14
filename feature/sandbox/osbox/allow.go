package osbox

import (
	"net"
	"net/netip"
	"slices"
	"strings"
)

// AnyHost is the allowlist entry for unrestricted egress (public
// addresses only: a private or loopback destination still has to be listed
// exactly).
const AnyHost = "*"

// allowRule is one compiled allowlist entry. An entry without a port
// permits 80 and 443; "host:8443" permits that port only.
type allowRule struct {
	host string // lower-cased, no trailing dot
	port string // "" = 80 and 443
	ip   bool   // host is an IP literal: it matches only itself
}

// Allowlist is a compiled network allowlist. The match is
// suffix-based on the DNS name, the way the Docker egress proxy matches:
// "pypi.org" admits pypi.org and files.pypi.org, never notpypi.org, and never
// an IP literal unless the entry is that exact address.
type Allowlist struct {
	rules []allowRule
	any   bool
}

// NewAllowlist compiles entries; blank entries are ignored.
func NewAllowlist(entries []string) Allowlist {
	var a Allowlist
	for _, e := range entries {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if e == AnyHost {
			a.any = true
			continue
		}
		r := allowRule{host: e}
		if h, p, err := net.SplitHostPort(e); err == nil {
			r = allowRule{host: h, port: p}
		}
		r.host = strings.Trim(strings.TrimSuffix(r.host, "."), "[]")
		if r.host == "" {
			continue
		}
		_, err := netip.ParseAddr(r.host)
		r.ip = err == nil
		if !slices.Contains(a.rules, r) {
			a.rules = append(a.rules, r)
		}
	}
	return a
}

// NamesLoopback reports whether an entry names a loopback host, which the
// person routed through the proxy to a service on this machine.
func (a Allowlist) NamesLoopback() bool {
	for _, r := range a.rules {
		if r.host == "localhost" || strings.HasSuffix(r.host, ".localhost") {
			return true
		}
		if ip, err := netip.ParseAddr(r.host); err == nil && ip.IsLoopback() {
			return true
		}
	}
	return false
}

// Empty reports whether nothing at all is allowed (the sandbox is offline).
func (a Allowlist) Empty() bool { return !a.any && len(a.rules) == 0 }

// Permits reports whether host:port may be reached, and whether an entry
// names it exactly (the host itself, not a parent domain or "*"): only an
// exact entry may reach a private or loopback address.
func (a Allowlist) Permits(host, port string) (ok, exact bool) {
	host = strings.Trim(strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), ".")), "[]")
	if host == "" || port == "" {
		return false, false
	}
	_, err := netip.ParseAddr(host)
	literal := err == nil
	for _, r := range a.rules {
		if r.port != port && (r.port != "" || port != "80" && port != "443") {
			continue
		}
		if host == r.host {
			return true, true
		}
		if !literal && !r.ip && strings.HasSuffix(host, "."+r.host) {
			ok = true
		}
	}
	if ok {
		return true, false
	}
	// "*" opens public names; an IP literal still has to be listed.
	if a.any && !literal && (port == "80" || port == "443") {
		return true, false
	}
	return false, false
}

// Covers reports whether a denied destination, as a denial records it (a
// name, or name:port off the default ports), is now reachable: a pending
// request to allow it is moot.
func (a Allowlist) Covers(dest string) bool {
	host, port := dest, "443"
	if h, p, err := net.SplitHostPort(dest); err == nil {
		host, port = h, p
	}
	ok, _ := a.Permits(host, port)
	return ok
}

// blockedAddr reports whether addr is not ordinary public unicast: loopback,
// private, link-local (cloud metadata), CGNAT, multicast, unspecified, or an
// IPv6 prefix that embeds an IPv4 address an attacker may choose.
func blockedAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),  // CGNAT
	netip.MustParsePrefix("192.0.0.0/24"),   // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"),  // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),    // reserved
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64
	netip.MustParsePrefix("64:ff9b:1::/48"), // local NAT64
	netip.MustParsePrefix("2002::/16"),      // 6to4
	netip.MustParsePrefix("2001::/32"),      // Teredo
	netip.MustParsePrefix("::/96"),          // IPv4-compatible
}
