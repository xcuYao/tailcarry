package peerapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tailcarry/internal/events"
	"tailcarry/internal/peerapi"
	"tailcarry/internal/sender"
	"tailcarry/internal/tsclient"
)

func newTestServer(t *testing.T, allow string, trust func(netip.Addr) bool) (*httptest.Server, string, *tsclient.Fake) {
	t.Helper()
	dir := t.TempDir()
	st, err := peerapi.NewStore(dir, 10<<20)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := events.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	fake := &tsclient.Fake{
		SelfPeer: tsclient.Peer{Name: "mac", OS: "macOS", IPs: []netip.Addr{netip.MustParseAddr("100.64.0.10")}, Self: true},
		PeerList: []tsclient.Peer{
			{Name: "win-pc", OS: "windows", Login: "alice@example.com", IPs: []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")}},
		},
	}
	srv := &peerapi.Server{
		TS:        fake,
		Store:     st,
		Events:    ev,
		Allow:     peerapi.ParseAllowList(allow),
		Version:   "test",
		TrustAddr: trust,
		Logf:      func(string, ...any) {},
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, dir, fake
}

func TestAuthRejection(t *testing.T) {
	// Default TrustAddr rejects 127.0.0.1 (non-Tailscale IP).
	ts, _, _ := newTestServer(t, "", nil)
	resp, err := http.Get(ts.URL + "/api/v1/hello")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-tailscale IP: got %d, want 403", resp.StatusCode)
	}

	// WhoIs failure rejects.
	ts2, _, fake2 := newTestServer(t, "", func(netip.Addr) bool { return true })
	fake2.PeerList = nil
	resp, err = http.Get(ts2.URL + "/api/v1/hello")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unknown whois: got %d, want 403", resp.StatusCode)
	}

	// AllowList mismatch rejects.
	ts3, _, _ := newTestServer(t, "my-nas,tag:server", func(netip.Addr) bool { return true })
	resp, err = http.Get(ts3.URL + "/api/v1/hello")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("allowlist mismatch: got %d, want 403", resp.StatusCode)
	}
}

func TestEndToEndSenderToPeerAPI(t *testing.T) {
	ts, dir, _ := newTestServer(t, "win-pc", func(netip.Addr) bool { return true })
	cli := &sender.Client{BaseURL: ts.URL, HTTPClient: ts.Client()}
	target := tsclient.Peer{Name: "mac"}
	ctx := context.Background()

	// Probe
	h, err := cli.Probe(ctx, target)
	if err != nil || h.App != "tsdrop" || h.Name != "mac" {
		t.Fatalf("Probe = (%+v, %v)", h, err)
	}

	// Message
	if _, err := cli.SendMessage(ctx, target, "你好 tsdrop"); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	mlog, err := os.ReadFile(filepath.Join(dir, "messages.log"))
	if err != nil || !strings.Contains(string(mlog), "你好 tsdrop") {
		t.Fatalf("messages.log unexpected: %q (%v)", string(mlog), err)
	}

	// File
	srcDir := t.TempDir()
	payload := bytes.Repeat([]byte("tsdrop-payload-0123456789"), 2000)
	srcFile := filepath.Join(srcDir, "demo.bin")
	if err := os.WriteFile(srcFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])

	var lastSent int64
	saved, err := cli.SendFile(ctx, target, srcFile, func(sent, total int64) {
		lastSent = sent
	})
	if err != nil {
		t.Fatalf("SendFile: %v", err)
	}
	if saved.Name != "demo.bin" || saved.SHA256 != wantHex || saved.Size != int64(len(payload)) {
		t.Fatalf("unexpected saved: %+v", saved)
	}
	if lastSent != int64(len(payload)) {
		t.Fatalf("progress lastSent=%d, want %d", lastSent, len(payload))
	}
	gotBytes, err := os.ReadFile(filepath.Join(dir, saved.Name))
	if err != nil || !bytes.Equal(gotBytes, payload) {
		t.Fatalf("saved file content mismatch (%v)", err)
	}
}
