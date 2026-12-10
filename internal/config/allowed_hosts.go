package config

import (
	"errors"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// maxHostLength is the longest host name the DNS allows.
const maxHostLength = 253

var hostNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// parseAllowedHosts reads the Host header values the MCP routes accept besides
// loopback names: a comma-separated list of entries, each a host name or IP
// address with an optional port. Blank entries are skipped. The error says
// what an entry looks like and never quotes one: a pasted URL may carry a
// credential.
func parseAllowedHosts(raw string) ([]string, error) {
	var hosts []string
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if !validAllowedHost(entry) {
			return nil, errors.New("each entry is a host name or IP address with an optional port, such as mcp.example.com, mcp.example.com:8088 or [::1]:8088")
		}
		hosts = append(hosts, entry)
	}
	return hosts, nil
}

// validAllowedHost reports whether entry is a host name or IP address, with a
// port from 1 to 65535 if it has one. An IPv6 address needs brackets to carry
// a port and may have them without. It is no scheme, path, user or pattern.
func validAllowedHost(entry string) bool {
	host, port, err := net.SplitHostPort(entry)
	if err == nil {
		if !validPort(port) {
			return false
		}
		// "[mcp.example.com]:8088" is no Host header: only an IPv6 address has brackets.
		if strings.HasPrefix(entry, "[") && !strings.Contains(host, ":") {
			return false
		}
	} else {
		host = entry
		if strings.HasPrefix(host, "[") || strings.HasSuffix(host, "]") {
			if !strings.HasPrefix(host, "[") || !strings.HasSuffix(host, "]") {
				return false
			}
			host = host[1 : len(host)-1]
			if !strings.Contains(host, ":") {
				return false
			}
		}
	}
	if host == "" || len(host) > maxHostLength {
		return false
	}
	if strings.Contains(host, ":") {
		addr, err := netip.ParseAddr(host)
		return err == nil && addr.Zone() == ""
	}
	return hostNamePattern.MatchString(host)
}

// validPort accepts a port in its canonical form, without a sign or leading
// zeros. mcp-go compares ports as text, so "08088" would be accepted here and
// then never match the "8088" a client sends.
func validPort(port string) bool {
	if port == "" || strings.Trim(port, "0123456789") != "" {
		return false
	}
	number, err := strconv.Atoi(port)
	return err == nil && number >= 1 && number <= 65535 && strconv.Itoa(number) == port
}
