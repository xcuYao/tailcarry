package peerapi

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// ErrTooLarge is returned when an upload exceeds the size limit.
var ErrTooLarge = errors.New("file exceeds the size limit")

// ErrChecksum is returned when the received bytes don't match the sender's hash.
var ErrChecksum = errors.New("sha256 mismatch")

// ErrShort is returned when fewer/more bytes arrive than announced.
var ErrShort = errors.New("received size does not match announced size")

// Store writes received files into the inbox directory safely.
type Store struct {
	Dir     string
	MaxSize int64 // 0 = unlimited

	mu sync.Mutex // serializes final-name selection
}

// NewStore creates the inbox and temp directories and removes stale parts.
func NewStore(dir string, maxSize int64) (*Store, error) {
	tmp := filepath.Join(dir, ".tsdrop", "tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return nil, err
	}
	if ents, err := os.ReadDir(tmp); err == nil {
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".part") {
				os.Remove(filepath.Join(tmp, e.Name()))
			}
		}
	}
	return &Store{Dir: dir, MaxSize: maxSize}, nil
}

var windowsReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// SanitizeName turns an untrusted, sender-supplied file name into a safe
// single path component that is valid on macOS, Windows and Linux.
func SanitizeName(name string) string {
	// Take the last path element under both separator conventions.
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if !utf8.ValidString(name) {
		name = strings.ToValidUTF8(name, "_")
	}
	var b strings.Builder
	for _, r := range name {
		switch {
		case r < 0x20 || r == 0x7f || unicode.Is(unicode.Cf, r):
			// drop control and invisible format characters (e.g. RTL override)
		case strings.ContainsRune(`<>:"|?*`, r):
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	name = strings.TrimSpace(b.String())
	name = strings.TrimRight(name, ". ") // Windows strips trailing dots/spaces
	name = strings.TrimLeft(name, ".")   // no hidden files, no "." or ".."
	if name == "" {
		name = "file"
	}
	stem := name
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	if windowsReserved[strings.ToUpper(stem)] {
		name = "_" + name
	}
	if len(name) > 200 {
		ext := filepath.Ext(name)
		if len(ext) > 20 || !utf8.ValidString(ext) {
			ext = ""
		}
		name = truncateUTF8(name[:len(name)-len(ext)], 200-len(ext)) + ext
	}
	return name
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Saved describes a stored file.
type Saved struct {
	Name   string `json:"savedAs"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Save streams r into the inbox. size is the announced length (-1 if
// unknown). wantSHA is called after r hits EOF and may return the expected
// hex sha256 (or "" to skip verification); this allows HTTP trailers.
func (s *Store) Save(name string, r io.Reader, size int64, wantSHA func() string) (Saved, error) {
	name = SanitizeName(name)
	if s.MaxSize > 0 && size > s.MaxSize {
		return Saved{}, ErrTooLarge
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	tmpPath := filepath.Join(s.Dir, ".tsdrop", "tmp", hex.EncodeToString(rnd[:])+".part")
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return Saved{}, err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	limit := s.MaxSize
	src := r
	if limit > 0 {
		src = io.LimitReader(r, limit+1)
	}
	n, err := io.Copy(io.MultiWriter(f, h), src)
	if err != nil {
		return Saved{}, err
	}
	if limit > 0 && n > limit {
		return Saved{}, ErrTooLarge
	}
	if size >= 0 && n != size {
		return Saved{}, fmt.Errorf("%w: got %d bytes, expected %d", ErrShort, n, size)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if wantSHA != nil {
		if want := strings.ToLower(strings.TrimSpace(wantSHA())); want != "" && want != sum {
			return Saved{}, ErrChecksum
		}
	}
	if err := f.Sync(); err != nil {
		return Saved{}, err
	}
	if err := f.Close(); err != nil {
		return Saved{}, err
	}

	final, err := s.place(tmpPath, name)
	if err != nil {
		return Saved{}, err
	}
	ok = true
	return Saved{Name: final, Size: n, SHA256: sum}, nil
}

// place moves tmpPath to a unique name in the inbox: "a.zip", "a (1).zip", ...
func (s *Store) place(tmpPath, name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	if stem == "" { // e.g. name "tar.gz" with stem ""? keep whole name as stem
		stem, ext = name, ""
	}
	for i := 0; i < 10000; i++ {
		cand := name
		if i > 0 {
			cand = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		dst := filepath.Join(s.Dir, cand)
		// Reserve the name atomically so concurrent receivers never collide.
		ph, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		ph.Close()
		if err := os.Rename(tmpPath, dst); err != nil {
			os.Remove(dst)
			return "", err
		}
		return cand, nil
	}
	return "", errors.New("could not find a free file name")
}
