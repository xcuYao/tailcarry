package peerapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd":    "passwd",
		`C:\Windows\foo.exe`:  "foo.exe",
		"CON":                 "_CON",
		"con.txt":             "_con.txt",
		"NUL":                 "_NUL",
		"a<b>c:d|e?f*g.txt":   "a_b_c_d_e_f_g.txt",
		"...hidden...":        "hidden",
		"   ":                 "file",
		"hello\x00world\u202e.txt": "helloworld.txt",
		"报告 2026.pdf":         "报告 2026.pdf",
	}
	for in, want := range cases {
		if got := SanitizeName(in); got != want {
			t.Errorf("SanitizeName(%q) = %q, want %q", in, got, want)
		}
	}
	long := strings.Repeat("a", 250) + ".tar.gz"
	if got := SanitizeName(long); len(got) > 200 || !strings.HasSuffix(got, ".gz") {
		t.Errorf("long name not truncated properly: len=%d got=%q", len(got), got)
	}
}

func TestStoreSaveCollisionsAndErrors(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir, 1024)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("hello tsdrop")
	h := sha256.Sum256(data)
	sum := hex.EncodeToString(h[:])

	s1, err := st.Save("note.txt", bytes.NewReader(data), int64(len(data)), func() string { return sum })
	if err != nil {
		t.Fatal(err)
	}
	if s1.Name != "note.txt" || s1.SHA256 != sum || s1.Size != int64(len(data)) {
		t.Fatalf("unexpected s1: %+v", s1)
	}

	s2, err := st.Save("note.txt", bytes.NewReader(data), int64(len(data)), nil)
	if err != nil || s2.Name != "note (1).txt" {
		t.Fatalf("expected collision rename, got (%+v, %v)", s2, err)
	}

	// Bad sha256 must fail and leave no .part file behind.
	_, err = st.Save("bad.txt", bytes.NewReader(data), int64(len(data)), func() string { return "0000" })
	if !errors.Is(err, ErrChecksum) {
		t.Fatalf("expected ErrChecksum, got %v", err)
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, ".tsdrop", "tmp")); len(ents) != 0 {
		t.Fatalf("expected tmp dir clean, got %d files", len(ents))
	}

	// Exceeding MaxSize must fail with ErrTooLarge.
	big := bytes.Repeat([]byte("x"), 2048)
	_, err = st.Save("big.bin", bytes.NewReader(big), -1, nil)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
}
