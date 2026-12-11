package fileshare

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileShareHandler(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hi tsdrop"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".DS_Store"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	h := NewHandler(root)

	// Directory listing renders styled HTML and hides dotfiles.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "hello.txt") || !strings.Contains(body, "sub") {
		t.Fatalf("missing expected entries in listing")
	}
	if strings.Contains(body, ".DS_Store") {
		t.Fatalf("hidden file .DS_Store should not be listed")
	}

	// Direct request to dotfile must be rejected.
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/.DS_Store", nil))
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("GET /.DS_Store = %d, want 404", rec2.Code)
	}

	// Path traversal must be rejected.
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/../../etc/passwd", nil))
	if rec3.Code != http.StatusNotFound {
		t.Fatalf("traversal = %d, want 404", rec3.Code)
	}

	// File download sets attachment header.
	rec4 := httptest.NewRecorder()
	h.ServeHTTP(rec4, httptest.NewRequest(http.MethodGet, "/hello.txt?download=1", nil))
	if rec4.Code != http.StatusOK || rec4.Body.String() != "hi tsdrop" {
		t.Fatalf("download = (%d, %q)", rec4.Code, rec4.Body.String())
	}
	if !strings.Contains(rec4.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("expected attachment header, got %q", rec4.Header().Get("Content-Disposition"))
	}
}
