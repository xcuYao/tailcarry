// Package tsclient talks to the locally installed Tailscale through its CLI.
// tsdrop never bundles Tailscale; it only shells out to `tailscale status`
// and `tailscale whois`.
package tsclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Peer describes a device in the tailnet.
type Peer struct {
	Name     string       `json:"name"`     // short MagicDNS label, e.g. "my-nas"
	DNSName  string       `json:"dnsName"`  // full MagicDNS name without trailing dot
	HostName string       `json:"hostName"` // OS hostname as reported by the device
	IPs      []netip.Addr `json:"ips"`
	OS       string       `json:"os"`
	Online   bool         `json:"online"`
	Tags     []string     `json:"tags,omitempty"`
	Login    string       `json:"login"` // owner login name, "tagged-devices" for tagged nodes
	CurAddr  string       `json:"curAddr,omitempty"`
	Relay    string       `json:"relay,omitempty"`
	Self     bool         `json:"self"`
}

// PingResult holds latency and route info from `tailscale ping`.
type PingResult struct {
	Latency  time.Duration `json:"latency"`
	Direct   bool          `json:"direct"`
	Relay    string        `json:"relay,omitempty"`
	Endpoint string        `json:"endpoint,omitempty"`
}

// PrimaryIP returns the first IPv4 Tailscale address, or the first address.
func (p Peer) PrimaryIP() (netip.Addr, bool) {
	for _, ip := range p.IPs {
		if ip.Is4() {
			return ip, true
		}
	}
	if len(p.IPs) > 0 {
		return p.IPs[0], true
	}
	return netip.Addr{}, false
}

// Client is the subset of Tailscale functionality tsdrop needs.
type Client interface {
	Self(ctx context.Context) (Peer, error)
	Peers(ctx context.Context) ([]Peer, error) // all peers, excluding self
	WhoIs(ctx context.Context, ip netip.Addr) (Peer, error)
	Ping(ctx context.Context, ip netip.Addr) (PingResult, error)
	Netcheck(ctx context.Context) (NetcheckReport, error)
	DERPNodeIPs(ctx context.Context) (map[string]string, error)
	ServeStatus(ctx context.Context) ([]ServeEntry, error)
	ServeStart(ctx context.Context, target string, port int, useHTTPS bool) error
	ServeReset(ctx context.Context) error
	WhoIsDetail(ctx context.Context, ip netip.Addr) (PeerDetail, error)
}

// ErrNotRunning is returned when Tailscale is installed but not connected.
var ErrNotRunning = errors.New("tailscale is not running or not logged in")

// FindCLI locates the tailscale CLI binary.
func FindCLI() (string, error) {
	if p := os.Getenv("TAILCARRY_TAILSCALE"); p != "" {
		return p, nil
	}
	if p := os.Getenv("TSDROP_TAILSCALE"); p != "" {
		return p, nil
	}
	if p, err := exec.LookPath("tailscale"); err == nil {
		return p, nil
	}
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{
			"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
			"/usr/local/bin/tailscale",
			"/opt/homebrew/bin/tailscale",
		}
	case "windows":
		pf := os.Getenv("ProgramFiles")
		if pf == "" {
			pf = `C:\Program Files`
		}
		candidates = []string{pf + `\Tailscale\tailscale.exe`}
	default:
		candidates = []string{"/usr/bin/tailscale", "/usr/local/bin/tailscale", "/usr/sbin/tailscale"}
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c, nil
		}
	}
	return "", errors.New("tailscale CLI not found: install Tailscale, or set TAILCARRY_TAILSCALE to the tailscale binary path")
}

// CLI implements Client by invoking the tailscale binary.
type CLI struct {
	Path string

	mu    sync.Mutex
	whois map[netip.Addr]whoisEntry
}

type whoisEntry struct {
	peer    Peer
	err     error
	expires time.Time
}

// NewCLI finds the tailscale binary and returns a client for it.
func NewCLI() (*CLI, error) {
	p, err := FindCLI()
	if err != nil {
		return nil, err
	}
	return &CLI{Path: p, whois: map[netip.Addr]whoisEntry{}}, nil
}

func (c *CLI) run(ctx context.Context, args ...string) ([]byte, error) {
	out, err := c.runRaw(ctx, args...)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// runRaw runs the tailscale CLI and returns stdout even when the command exits
// with a non-zero status (e.g. `tailscale ping` exits 1 when only DERP pongs
// succeeded and no direct path was established).
func (c *CLI) runRaw(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Path, args...)
	hideWindow(cmd)
	// On macOS, Tailscale.app's binary decides CLI vs GUI mode by checking
	// whether TERM is set. Finder-launched .app bundles have no TERM.
	if os.Getenv("TERM") == "" {
		cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return stdout.Bytes(), fmt.Errorf("tailscale %s: %v: %s", strings.Join(args, " "), err, msg)
	}
	return stdout.Bytes(), nil
}

type statusJSON struct {
	BackendState string                 `json:"BackendState"`
	Self         *peerStatus            `json:"Self"`
	Peer         map[string]*peerStatus `json:"Peer"`
	User         map[string]struct {
		LoginName string `json:"LoginName"`
	} `json:"User"`
}

type peerStatus struct {
	HostName      string   `json:"HostName"`
	DNSName       string   `json:"DNSName"`
	OS            string   `json:"OS"`
	TailscaleIPs  []string `json:"TailscaleIPs"`
	Online        bool     `json:"Online"`
	UserID        int64    `json:"UserID"`
	Tags          []string `json:"Tags"`
	CurAddr       string   `json:"CurAddr"`
	Relay         string   `json:"Relay"`
	TxBytes       int64    `json:"TxBytes"`
	RxBytes       int64    `json:"RxBytes"`
	LastHandshake string   `json:"LastHandshake"`
	LastSeen      string   `json:"LastSeen"`
}

func (c *CLI) status(ctx context.Context) (*statusJSON, error) {
	out, err := c.run(ctx, "status", "--json")
	if err != nil {
		return nil, err
	}
	var st statusJSON
	if err := json.Unmarshal(out, &st); err != nil {
		return nil, fmt.Errorf("parse tailscale status: %w", err)
	}
	if st.BackendState != "Running" || st.Self == nil {
		return nil, fmt.Errorf("%w (state: %s)", ErrNotRunning, st.BackendState)
	}
	return &st, nil
}

func (st *statusJSON) toPeer(ps *peerStatus, self bool) Peer {
	p := Peer{
		Name:     ShortName(ps.DNSName, ps.HostName),
		DNSName:  strings.TrimSuffix(ps.DNSName, "."),
		HostName: ps.HostName,
		OS:       ps.OS,
		Online:   ps.Online || self,
		Tags:     ps.Tags,
		CurAddr:  ps.CurAddr,
		Relay:    ps.Relay,
		Self:     self,
	}
	if u, ok := st.User[strconv.FormatInt(ps.UserID, 10)]; ok {
		p.Login = u.LoginName
	}
	if len(ps.Tags) > 0 {
		p.Login = "tagged-devices"
	}
	for _, s := range ps.TailscaleIPs {
		if ip, err := netip.ParseAddr(s); err == nil {
			p.IPs = append(p.IPs, ip)
		}
	}
	return p
}

// Self returns this device.
func (c *CLI) Self(ctx context.Context) (Peer, error) {
	st, err := c.status(ctx)
	if err != nil {
		return Peer{}, err
	}
	return st.toPeer(st.Self, true), nil
}

// Peers returns all other devices in the tailnet.
func (c *CLI) Peers(ctx context.Context) ([]Peer, error) {
	st, err := c.status(ctx)
	if err != nil {
		return nil, err
	}
	peers := make([]Peer, 0, len(st.Peer))
	for _, ps := range st.Peer {
		peers = append(peers, st.toPeer(ps, false))
	}
	return peers, nil
}

type whoisJSON struct {
	Node struct {
		Name      string   `json:"Name"`
		Addresses []string `json:"Addresses"`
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

// WhoIs identifies the tailnet device owning ip. Results are cached briefly.
func (c *CLI) WhoIs(ctx context.Context, ip netip.Addr) (Peer, error) {
	now := time.Now()
	c.mu.Lock()
	if e, ok := c.whois[ip]; ok && now.Before(e.expires) {
		c.mu.Unlock()
		return e.peer, e.err
	}
	c.mu.Unlock()

	p, err := c.whoisUncached(ctx, ip)
	ttl := 60 * time.Second
	if err != nil {
		ttl = 5 * time.Second
	}
	c.mu.Lock()
	c.whois[ip] = whoisEntry{peer: p, err: err, expires: now.Add(ttl)}
	c.mu.Unlock()
	return p, err
}

func (c *CLI) whoisUncached(ctx context.Context, ip netip.Addr) (Peer, error) {
	out, err := c.run(ctx, "whois", "--json", ip.String())
	if err != nil {
		return Peer{}, err
	}
	var w whoisJSON
	if err := json.Unmarshal(out, &w); err != nil {
		return Peer{}, fmt.Errorf("parse tailscale whois: %w", err)
	}
	if w.Node.Name == "" {
		return Peer{}, fmt.Errorf("whois %s: unknown node", ip)
	}
	p := Peer{
		Name:     ShortName(w.Node.Name, w.Node.Hostinfo.Hostname),
		DNSName:  strings.TrimSuffix(w.Node.Name, "."),
		HostName: w.Node.Hostinfo.Hostname,
		OS:       w.Node.Hostinfo.OS,
		Online:   w.Node.Online == nil || *w.Node.Online,
		Tags:     w.Node.Tags,
		Login:    w.UserProfile.LoginName,
	}
	for _, a := range w.Node.Addresses {
		if pfx, err := netip.ParsePrefix(a); err == nil {
			p.IPs = append(p.IPs, pfx.Addr())
		}
	}
	return p, nil
}

// Ping measures latency and route (P2P direct vs DERP relay) to a peer IP.
// It sends up to 3 pings and stops as soon as a direct path is established.
func (c *CLI) Ping(ctx context.Context, ip netip.Addr) (PingResult, error) {
	out, err := c.runRaw(ctx, "ping", "-c", "3", "--timeout=3s", ip.String())
	if res, ok := ParsePingOutput(string(out)); ok {
		return res, nil
	}
	if err != nil {
		return PingResult{}, err
	}
	return PingResult{}, fmt.Errorf("no pong received from %s", ip)
}

// ParsePingOutput extracts the last valid pong line from `tailscale ping` output.
func ParsePingOutput(out string) (PingResult, bool) {
	var (
		last PingResult
		ok   bool
	)
	for _, line := range strings.Split(out, "\n") {
		if res, parsed := ParsePingLine(line); parsed {
			last = res
			ok = true
		}
	}
	return last, ok
}

// ParsePingLine parses a line of `tailscale ping` output, e.g.:
//
//	pong from my-nas (100.64.0.12) via 198.51.100.10:25574 in 34ms
//	pong from my-server (100.64.0.13) via DERP(hkg) in 58ms
func ParsePingLine(line string) (PingResult, bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "pong ") {
		return PingResult{}, false
	}
	viaIdx := strings.Index(line, " via ")
	inIdx := strings.LastIndex(line, " in ")
	if viaIdx < 0 || inIdx <= viaIdx {
		return PingResult{}, false
	}
	via := strings.TrimSpace(line[viaIdx+5 : inIdx])
	durStr := strings.TrimSpace(line[inIdx+4:])
	dur, err := time.ParseDuration(durStr)
	if err != nil {
		return PingResult{}, false
	}
	if strings.HasPrefix(via, "DERP(") && strings.HasSuffix(via, ")") {
		return PingResult{
			Latency: dur,
			Direct:  false,
			Relay:   via[5 : len(via)-1],
		}, true
	}
	return PingResult{
		Latency:  dur,
		Direct:   true,
		Endpoint: via,
	}, true
}

// ShortName returns the first label of a MagicDNS name, falling back to a
// lowercased hostname.
func ShortName(dnsName, hostName string) string {
	if n := strings.TrimSuffix(dnsName, "."); n != "" {
		if i := strings.IndexByte(n, '.'); i > 0 {
			return strings.ToLower(n[:i])
		}
		return strings.ToLower(n)
	}
	return strings.ToLower(hostName)
}

var (
	cgnat  = netip.MustParsePrefix("100.64.0.0/10")
	tsULA  = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

// IsTailscaleAddr reports whether ip is in Tailscale's address ranges.
func IsTailscaleAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return cgnat.Contains(ip) || tsULA.Contains(ip)
}

// Find resolves a user-supplied peer reference (short name, MagicDNS name,
// OS hostname or Tailscale IP) against a list of peers.
func Find(peers []Peer, query string) (Peer, error) {
	q := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(query), "."))
	if q == "" {
		return Peer{}, errors.New("empty peer name")
	}
	if ip, err := netip.ParseAddr(q); err == nil {
		for _, p := range peers {
			for _, pip := range p.IPs {
				if pip == ip.Unmap() {
					return p, nil
				}
			}
		}
		return Peer{}, fmt.Errorf("no tailnet device has IP %s", q)
	}
	var matches []Peer
	for _, p := range peers {
		if p.Name == q || strings.ToLower(p.DNSName) == q || strings.ToLower(p.HostName) == q {
			return p, nil
		}
		if strings.HasPrefix(p.Name, q) {
			matches = append(matches, p)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return Peer{}, fmt.Errorf("no tailnet device named %q (try `tsdrop peers`)", query)
	default:
		names := make([]string, len(matches))
		for i, m := range matches {
			names[i] = m.Name
		}
		return Peer{}, fmt.Errorf("%q is ambiguous: %s", query, strings.Join(names, ", "))
	}
}
