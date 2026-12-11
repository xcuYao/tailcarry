package peerapi

import (
	"strings"

	"tailcarry/internal/tsclient"
)

// AllowList restricts which tailnet devices may send to us.
// Entries: "tag:server" (ACL tag), "user@example.com" (owner login),
// or a device name / hostname / Tailscale IP. Empty means allow all.
type AllowList []string

// ParseAllowList splits a comma-separated list.
func ParseAllowList(s string) AllowList {
	var out AllowList
	for _, f := range strings.Split(s, ",") {
		if f = strings.ToLower(strings.TrimSpace(f)); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// Match reports whether p is allowed.
func (a AllowList) Match(p tsclient.Peer) bool {
	if len(a) == 0 {
		return true
	}
	for _, e := range a {
		switch {
		case strings.HasPrefix(e, "tag:"):
			for _, t := range p.Tags {
				if strings.ToLower(t) == e {
					return true
				}
			}
		case strings.Contains(e, "@"):
			if strings.ToLower(p.Login) == e {
				return true
			}
		default:
			if e == p.Name || e == strings.ToLower(p.HostName) || e == strings.ToLower(p.DNSName) {
				return true
			}
			for _, ip := range p.IPs {
				if ip.String() == e {
					return true
				}
			}
		}
	}
	return false
}
