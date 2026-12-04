package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsNewer(t *testing.T) {
	cases := []struct {
		cand, cur string
		want      bool
	}{
		{"0.4.0", "0.3.1", true},
		{"v1.0.0", "0.9.9", true},
		{"0.3.1", "0.3.1", false},
		{"0.3.0", "0.3.1", false},
		{"0.4.0", "0.4.0", false},
		{"0.10.0", "0.9.5", true},
	}
	for _, tc := range cases {
		if got := IsNewer(tc.cand, tc.cur); got != tc.want {
			t.Errorf("IsNewer(%q, %q) = %v, want %v", tc.cand, tc.cur, got, tc.want)
		}
	}
}

func TestParseChecksums(t *testing.T) {
	raw := "abcdef0123456789  tsdrop-desktop-windows-amd64.exe\n11223344  *dist/tsdrop-desktop-darwin-arm64\n"
	got := ParseChecksums(strings.NewReader(raw))
	if got["tsdrop-desktop-windows-amd64.exe"] != "abcdef0123456789" {
		t.Fatalf("unexpected windows hash: %q", got["tsdrop-desktop-windows-amd64.exe"])
	}
	if got["tsdrop-desktop-darwin-arm64"] != "11223344" {
		t.Fatalf("unexpected darwin hash: %q", got["tsdrop-desktop-darwin-arm64"])
	}
}

func TestDownloadFileAndSHA(t *testing.T) {
	payload := []byte("fake binary payload for updater test")
	sum := sha256.Sum256(payload)
	want := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dst := filepath.Join(t.TempDir(), "bin")
	var last int64
	got, err := downloadFile(context.Background(), srv.URL, dst, func(done, total int64) {
		last = done
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != want || last != int64(len(payload)) {
		t.Fatalf("got sha=%s bytes=%d, want sha=%s bytes=%d", got, last, want, len(payload))
	}
}
