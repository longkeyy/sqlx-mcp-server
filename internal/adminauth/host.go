package adminauth

import (
	"net"
	"net/netip"
	"strings"
)

// allowedHost says whether a setup request may carry this Host header.
//
// Whoever opens the page first sets the password, from any address, so the one
// thing left to refuse is a page that made a visitor's browser speak for it.
// DNS rebinding does that: the page's own domain is pointed at this server, and
// the requests that follow carry that domain in Host. A request is therefore
// accepted when its Host is
//   - localhost, in any case;
//   - an IP address, loopback or not: a page cannot make a browser send an
//     address for a domain it controls, only a name that resolves to one;
//   - a name in ALLOWED_HOSTS, read the way mcp-go reads the same list for the
//     MCP routes, so one setting covers both.
//
// This is mcp-go's rule with one change: it lets in loopback addresses only,
// where a machine reached at 192.168.1.5 has no other way to be set up.
// host_test.go runs mcp-go's own handler to keep the two from drifting apart.
func allowedHost(hostHeader string, allowed []string) bool {
	if isLocalAuthority(hostHeader) {
		return true
	}
	host, port := splitAuthority(hostHeader)
	if host == "" {
		return false
	}
	for _, entry := range allowed {
		name, entryPort := splitAuthority(entry)
		if name != host {
			continue
		}
		switch {
		case entryPort == "", entryPort == port:
			return true
		case port == "" && (entryPort == "80" || entryPort == "443"):
			// Browsers leave the default port out of the Host header.
			return true
		}
	}
	return false
}

// isLocalAuthority says whether a Host header is localhost or an IP address,
// with or without a port.
func isLocalAuthority(hostHeader string) bool {
	host, _, err := net.SplitHostPort(hostHeader)
	if err != nil {
		// A bare host, or an IPv6 address in brackets without a port.
		host = strings.Trim(hostHeader, "[]")
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	_, err = netip.ParseAddr(host)
	return err == nil
}

// splitAuthority splits a Host header or an ALLOWED_HOSTS entry into a
// lowercase host and a port that may be empty. The list is for names: an IP
// address never needs an entry, because allowedHost accepts every one.
func splitAuthority(authority string) (host, port string) {
	authority = strings.ToLower(strings.TrimSpace(authority))
	host, port, err := net.SplitHostPort(authority)
	if err != nil {
		host, port = strings.Trim(authority, "[]"), ""
	}
	return host, port
}
