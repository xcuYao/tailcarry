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
