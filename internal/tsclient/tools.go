package tsclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strings"
	"time"
)

// DERPRegion is one DERP relay region's latency from `tailscale netcheck`.
type DERPRegion struct {
	Code    string        `json:"code"`
	Name    string        `json:"name"`
	Latency time.Duration `json:"latency"` // 0 means unreachable / no response
}

// NetcheckReport holds parsed output from `tailscale netcheck`.
type NetcheckReport struct {
	UDP                   bool         `json:"udp"`
	IPv4                  string       `json:"ipv4"`
	IPv6                  string       `json:"ipv6"`
	MappingVariesByDestIP bool         `json:"mappingVariesByDestIP"`
	PortMapping           string       `json:"portMapping"`
	CaptivePortal         bool         `json:"captivePortal"`
	NearestDERP           string       `json:"nearestDERP"`
	Regions               []DERPRegion `json:"regions"`
}

// ServeEntry describes one active handler from `tailscale serve status --json`.
type ServeEntry struct {
	HostPort string `json:"hostPort"` // e.g. "my-mac.tail0000.ts.net:443"
	Mount    string `json:"mount"`    // e.g. "/"
	URL      string `json:"url"`      // e.g. "https://my-mac.tail0000.ts.net/"
	Target   string `json:"target"`   // proxy URL, local path, or text
	Funnel   bool   `json:"funnel"`
}

// PeerDetail holds extended diagnostic metadata for a tailnet peer.
type PeerDetail struct {
	Peer
	Endpoints     []string `json:"endpoints,omitempty"`
	HomeDERP      int      `json:"homeDERP,omitempty"`
	TxBytes       int64    `json:"txBytes,omitempty"`
	RxBytes       int64    `json:"rxBytes,omitempty"`
	LastHandshake string   `json:"lastHandshake,omitempty"`
	LastSeen      string   `json:"lastSeen,omitempty"`
}

// Netcheck runs `tailscale netcheck` and parses the report.
func (c *CLI) Netcheck(ctx context.Context) (NetcheckReport, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := c.run(ctx, "netcheck")
	if len(out) == 0 && err != nil {
		return NetcheckReport{}, err
	}
	rep := ParseNetcheck(string(out))
	if rep.IPv4 == "" && rep.NearestDERP == "" && len(rep.Regions) == 0 && err != nil {
		return NetcheckReport{}, err
	}
	return rep, nil
}

// DERPNodeIPs runs `tailscale debug derp-map` and returns a map of lowercase
// region code -> IPv4 address (falling back to resolving HostName if IPv4 is empty).
// Used to geolocate custom/private DERP relays on the 3D globe.
func (c *CLI) DERPNodeIPs(ctx context.Context) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := c.run(ctx, "debug", "derp-map")
	if err != nil {
		return nil, err
	}
	return ParseDERPMapIPs(out), nil
}

// ParseDERPMapIPs parses the JSON output of `tailscale debug derp-map`.
func ParseDERPMapIPs(raw []byte) map[string]string {
	var dm struct {
		Regions map[string]struct {
			RegionCode string `json:"RegionCode"`
			Nodes      []struct {
				IPv4     string `json:"IPv4"`
				HostName string `json:"HostName"`
			} `json:"Nodes"`
		} `json:"Regions"`
	}
	if err := json.Unmarshal(raw, &dm); err != nil {
		return nil
	}
	res := map[string]string{}
	for _, r := range dm.Regions {
		code := strings.ToLower(strings.TrimSpace(r.RegionCode))
		if code == "" || len(r.Nodes) == 0 {
			continue
		}
		for _, n := range r.Nodes {
			if ip := strings.TrimSpace(n.IPv4); ip != "" {
				res[code] = ip
				break
			}
			if h := strings.TrimSpace(n.HostName); h != "" {
				if ips, err := net.LookupIP(h); err == nil {
					for _, ip := range ips {
						if v4 := ip.To4(); v4 != nil {
							res[code] = v4.String()
							break
						}
					}
				}
				if res[code] != "" {
					break
				}
			}
		}
	}
	return res
}

// ParseNetcheck parses the human-readable output of `tailscale netcheck`.
func ParseNetcheck(raw string) NetcheckReport {
	var rep NetcheckReport
	inDERP := false
	for _, line := range strings.Split(raw, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "Report:") {
			continue
		}
		if strings.HasPrefix(trim, "* ") {
			inDERP = false
			kv := strings.TrimPrefix(trim, "* ")
			colon := strings.IndexByte(kv, ':')
			if colon < 0 {
				continue
			}
			k := strings.TrimSpace(kv[:colon])
			v := strings.TrimSpace(kv[colon+1:])
			switch k {
			case "UDP":
				rep.UDP = strings.EqualFold(v, "true")
			case "IPv4":
				rep.IPv4 = v
			case "IPv6":
				rep.IPv6 = v
			case "MappingVariesByDestIP":
				rep.MappingVariesByDestIP = strings.EqualFold(v, "true")
			case "PortMapping":
				rep.PortMapping = v
			case "CaptivePortal":
				rep.CaptivePortal = strings.EqualFold(v, "true")
			case "Nearest DERP":
				rep.NearestDERP = v
			case "DERP latency":
				inDERP = true
			}
			continue
		}
		if inDERP && strings.HasPrefix(trim, "- ") {
			// Format: "-  hw: 24.8ms  (hw-ecs)" or "- sao:         (São Paulo)"
			item := strings.TrimSpace(strings.TrimPrefix(trim, "- "))
			colon := strings.IndexByte(item, ':')
			if colon < 0 {
				continue
			}
			code := strings.TrimSpace(item[:colon])
			rest := strings.TrimSpace(item[colon+1:])
			name := code
			latStr := rest
			if lp := strings.LastIndexByte(rest, '('); lp >= 0 && strings.HasSuffix(rest, ")") {
				name = strings.TrimSpace(rest[lp+1 : len(rest)-1])
				latStr = strings.TrimSpace(rest[:lp])
			}
			var dur time.Duration
			if latStr != "" {
				dur, _ = time.ParseDuration(latStr)
			}
			rep.Regions = append(rep.Regions, DERPRegion{
				Code:    code,
				Name:    name,
				Latency: dur,
			})
		}
	}
	sort.SliceStable(rep.Regions, func(i, j int) bool {
		a, b := rep.Regions[i].Latency, rep.Regions[j].Latency
		if a == 0 && b == 0 {
			return rep.Regions[i].Code < rep.Regions[j].Code
		}
		if a == 0 {
			return false
		}
		if b == 0 {
			return true
		}
		return a < b
	})
	return rep
}

// ServeStatus queries `tailscale serve status --json`.
func (c *CLI) ServeStatus(ctx context.Context) ([]ServeEntry, error) {
	out, err := c.run(ctx, "serve", "status", "--json")
	if err != nil {
		return nil, err
	}
	return ParseServeStatus(out)
}

type serveStatusJSON struct {
	TCP map[string]struct {
		HTTPS bool `json:"HTTPS"`
		HTTP  bool `json:"HTTP"`
	} `json:"TCP"`
	Web map[string]struct {
		Handlers map[string]struct {
			Proxy string `json:"Proxy"`
			Path  string `json:"Path"`
			Text  string `json:"Text"`
		} `json:"Handlers"`
	} `json:"Web"`
	AllowFunnel map[string]bool `json:"AllowFunnel"`
}

// ParseServeStatus parses JSON output from `tailscale serve status --json`.
func ParseServeStatus(raw []byte) ([]ServeEntry, error) {
	s := strings.TrimSpace(string(raw))
	if idx := strings.IndexByte(s, '{'); idx >= 0 {
		s = s[idx:]
	}
	if s == "" || s == "{}" {
		return nil, nil
	}
	var st serveStatusJSON
	if err := json.Unmarshal([]byte(s), &st); err != nil {
		return nil, fmt.Errorf("parse serve status: %w", err)
	}
	var out []ServeEntry
	for hp, w := range st.Web {
		funnel := st.AllowFunnel[hp]
		scheme := "https"
		hostDisplay := hp
		port := ""
		if colon := strings.LastIndexByte(hp, ':'); colon >= 0 {
			port = hp[colon+1:]
		}
		if tcp, ok := st.TCP[port]; ok && tcp.HTTP && !tcp.HTTPS {
			scheme = "http"
		} else if port == "80" {
			scheme = "http"
		}
		if scheme == "https" && port == "443" {
			hostDisplay = strings.TrimSuffix(hp, ":443")
		} else if scheme == "http" && port == "80" {
			hostDisplay = strings.TrimSuffix(hp, ":80")
		}
		for mount, h := range w.Handlers {
			target := h.Proxy
			if target == "" && h.Path != "" {
				target = h.Path
			}
			if target == "" && h.Text != "" {
				target = "text: " + h.Text
			}
			u := fmt.Sprintf("%s://%s%s", scheme, hostDisplay, mount)
			out = append(out, ServeEntry{
				HostPort: hp,
				Mount:    mount,
				URL:      u,
				Target:   target,
				Funnel:   funnel,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].URL < out[j].URL })
	return out, nil
}

// ServeStart exposes target (port number, localhost URL, or directory path)
// in the background via `tailscale serve --bg`. When useHTTPS is false, it
// uses HTTP (no Let's Encrypt cert needed, encrypted by WireGuard).
func (c *CLI) ServeStart(ctx context.Context, target string, port int, useHTTPS bool) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return fmt.Errorf("empty serve target")
	}
	args := []string{"serve", "--bg"}
	if useHTTPS {
		if port <= 0 {
			port = 443
		}
		if port != 443 {
			args = append(args, fmt.Sprintf("--https=%d", port))
		}
	} else {
		if port <= 0 {
			port = 80
		}
		args = append(args, fmt.Sprintf("--http=%d", port))
	}
	args = append(args, target)
	_, err := c.run(ctx, args...)
	return err
}

// ServeReset stops all active `tailscale serve` / `funnel` handlers.
func (c *CLI) ServeReset(ctx context.Context) error {
	_, err := c.run(ctx, "serve", "reset")
	return err
}

// WhoIsDetail fetches extended peer info combining `whois --json` and `status --json`.
func (c *CLI) WhoIsDetail(ctx context.Context, ip netip.Addr) (PeerDetail, error) {
	out, err := c.run(ctx, "whois", "--json", ip.String())
	if err != nil {
		return PeerDetail{}, err
	}
	var w struct {
		Node struct {
			Name      string   `json:"Name"`
			Addresses []string `json:"Addresses"`
			Endpoints []string `json:"Endpoints"`
			HomeDERP  int      `json:"HomeDERP"`
			Tags      []string `json:"Tags"`
			Online    *bool    `json:"Online"`
			Hostinfo  struct {
				OS       string `json:"OS"`
				Hostname string `json:"Hostname"`
			} `json:"Hostinfo"`
		} `json:"Node"`
		UserProfile struct {
			LoginName string `json:"LoginName"`
		} `json:"UserProfile"`
	}
	if err := json.Unmarshal(out, &w); err != nil {
		return PeerDetail{}, fmt.Errorf("parse whois detail: %w", err)
	}
	det := PeerDetail{
		Peer: Peer{
			Name:     ShortName(w.Node.Name, w.Node.Hostinfo.Hostname),
			DNSName:  strings.TrimSuffix(w.Node.Name, "."),
			HostName: w.Node.Hostinfo.Hostname,
			OS:       w.Node.Hostinfo.OS,
			Online:   w.Node.Online == nil || *w.Node.Online,
			Tags:     w.Node.Tags,
			Login:    w.UserProfile.LoginName,
		},
		Endpoints: w.Node.Endpoints,
		HomeDERP:  w.Node.HomeDERP,
	}
	for _, a := range w.Node.Addresses {
		if pfx, err := netip.ParsePrefix(a); err == nil {
			det.IPs = append(det.IPs, pfx.Addr())
		}
	}
	// Enrich with Tx/Rx bytes and handshake time from `status --json` if available.
	if st, err := c.status(ctx); err == nil {
		for _, ps := range st.Peer {
			for _, s := range ps.TailscaleIPs {
				if pip, err := netip.ParseAddr(s); err == nil && pip == ip.Unmap() {
					det.TxBytes = ps.TxBytes
					det.RxBytes = ps.RxBytes
					det.CurAddr = ps.CurAddr
					det.Relay = ps.Relay
					det.LastHandshake = ps.LastHandshake
					det.LastSeen = ps.LastSeen
					break
				}
			}
		}
	}
	return det, nil
}
