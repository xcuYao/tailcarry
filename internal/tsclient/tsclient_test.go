package tsclient

import (
	"net/netip"
	"testing"
)

func TestIsTailscaleAddr(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"100.64.0.10", true},
		{"100.64.0.1", true},
		{"100.127.255.254", true},
		{"fd7a:115c:a1e0::1", true},
		{"127.0.0.1", false},
		{"192.168.1.10", false},
		{"8.8.8.8", false},
		{"::1", false},
	}
	for _, tc := range cases {
		got := IsTailscaleAddr(netip.MustParseAddr(tc.ip))
		if got != tc.want {
			t.Errorf("IsTailscaleAddr(%s) = %v, want %v", tc.ip, got, tc.want)
		}
	}
}

func TestFind(t *testing.T) {
	peers := []Peer{
		{Name: "win-pc", DNSName: "win-pc.tail0000.ts.net", HostName: "WIN-PC", IPs: []netip.Addr{netip.MustParseAddr("100.64.0.11")}},
		{Name: "my-nas", DNSName: "my-nas.tail0000.ts.net", HostName: "My-NAS", IPs: []netip.Addr{netip.MustParseAddr("100.64.0.12")}},
		{Name: "my-server", DNSName: "my-server.tail0000.ts.net", HostName: "my-server", IPs: []netip.Addr{netip.MustParseAddr("100.64.0.13")}},
	}
	if p, err := Find(peers, "My-NAS"); err != nil || p.Name != "my-nas" {
		t.Fatalf("Find by hostname = (%v, %v)", p, err)
	}
	if p, err := Find(peers, "100.64.0.11"); err != nil || p.Name != "win-pc" {
		t.Fatalf("Find by IP = (%v, %v)", p, err)
	}
	if p, err := Find(peers, "my-n"); err != nil || p.Name != "my-nas" {
		t.Fatalf("Find by prefix = (%v, %v)", p, err)
	}
	if _, err := Find(peers, "my-"); err == nil {
		t.Fatal("expected ambiguous error for 'my-'")
	}
	if _, err := Find(peers, "missing"); err == nil {
		t.Fatal("expected not found error")
	}
}

func TestParsePingLine(t *testing.T) {
	r1, ok := ParsePingLine("pong from my-nas (100.64.0.12) via 198.51.100.10:25574 in 34ms")
	if !ok || !r1.Direct || r1.Endpoint != "198.51.100.10:25574" || r1.Latency.Milliseconds() != 34 {
		t.Fatalf("direct v4 parse failed: %+v ok=%v", r1, ok)
	}
	r2, ok := ParsePingLine("pong from win-pc (100.64.0.11) via [2001:db8::1]:41641 in 4ms")
	if !ok || !r2.Direct || r2.Endpoint != "[2001:db8::1]:41641" || r2.Latency.Milliseconds() != 4 {
		t.Fatalf("direct v6 parse failed: %+v ok=%v", r2, ok)
	}
	r3, ok := ParsePingLine("pong from srv (100.64.0.13) via DERP(hkg) in 58.5ms")
	if !ok || r3.Direct || r3.Relay != "hkg" || r3.Latency.Microseconds() != 58500 {
		t.Fatalf("derp parse failed: %+v ok=%v", r3, ok)
	}
	if _, ok := ParsePingLine("timed out waiting for pong"); ok {
		t.Fatal("expected timeout line not to parse")
	}

	// DERP-only output ends with "direct connection not established" (exit 1),
	// but must still parse the last valid DERP pong.
	derpOut := "pong from win-pc (100.64.0.11) via DERP(ubt) in 82ms\n" +
		"pong from win-pc (100.64.0.11) via DERP(ubt) in 84ms\n" +
		"2026/12/11 08:09:56 direct connection not established\n"
	r4, ok := ParsePingOutput(derpOut)
	if !ok || r4.Direct || r4.Relay != "ubt" || r4.Latency.Milliseconds() != 84 {
		t.Fatalf("ParsePingOutput DERP fallback failed: %+v ok=%v", r4, ok)
	}
}
