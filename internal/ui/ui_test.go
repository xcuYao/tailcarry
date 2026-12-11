package ui_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"tailcarry/internal/events"
	"tailcarry/internal/sender"
	"tailcarry/internal/tsclient"
	"tailcarry/internal/ui"
)

func TestUISecurityGuards(t *testing.T) {
	dir := t.TempDir()
	ev, err := events.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	fake := &tsclient.Fake{
		SelfPeer: tsclient.Peer{Name: "mac", OS: "macOS", IPs: []netip.Addr{netip.MustParseAddr("100.64.0.10")}, Self: true},
	}
	srv := ui.NewServer(fake, sender.New(7799), ev, dir, "test")
	h := srv.Handler()

	// Evil Host header (DNS rebinding) must be rejected with 403.
	req := httptest.NewRequest(http.MethodGet, "http://evil.example.com/ui/peers", nil)
	req.Host = "evil.example.com:7798"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("evil host: got %d, want 403", rec.Code)
	}

	// Missing X-Tsdrop-Token on POST must be rejected with 403.
	req2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:7798/ui/send/message", bytes.NewBufferString(`{"peer":"win-pc","text":"hi"}`))
	req2.Host = "127.0.0.1:7798"
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("missing token: got %d, want 403", rec2.Code)
	}

	// Valid localhost GET / must inject the token into window.__TSDROP_TOKEN__ and return 200.
	req3 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7798/", nil)
	req3.Host = "127.0.0.1:7798"
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	wantSnippet := `window.__TSDROP_TOKEN__ = "` + srv.Token + `"`
	if rec3.Code != http.StatusOK || !bytes.Contains(rec3.Body.Bytes(), []byte(wantSnippet)) {
		t.Fatalf("GET / failed: code=%d hasSnippet=%v", rec3.Code, bytes.Contains(rec3.Body.Bytes(), []byte(wantSnippet)))
	}
}
