// Package updater checks GitHub Releases for newer versions of tsdrop-desktop,
// downloads the matching platform binary with SHA-256 verification, replaces
// the current executable in place, and relaunches the app.
package updater

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const DefaultRepo = "xcuYao/tsdrop"

// Release describes an available update on GitHub Releases.
type Release struct {
	Version     string // without leading "v", e.g. "0.4.0"
	TagName     string // e.g. "v0.4.0"
	HTMLURL     string
	AssetName   string
	AssetURL    string
	ChecksumURL string
}

// AssetNameFor returns the release asset filename for goos/goarch.
func AssetNameFor(goos, goarch string) (string, error) {
	switch goos {
	case "darwin":
		if goarch == "arm64" || goarch == "amd64" {
			return "tsdrop-desktop-darwin-" + goarch, nil
		}
	case "windows":
		if goarch == "amd64" {
			return "tsdrop-desktop-windows-amd64.exe", nil
		}
	}
	return "", fmt.Errorf("auto-update is not supported on %s/%s", goos, goarch)
}

type ghRelease struct {
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

// Check queries GitHub Releases for a version newer than currentVersion.
// Returns (nil, nil) if already up to date.
func Check(ctx context.Context, repo, currentVersion string) (*Release, error) {
	if repo == "" {
		repo = DefaultRepo
	}
	wantAsset, err := AssetNameFor(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://api.github.com/repos/"+repo+"/releases/latest", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "tsdrop-desktop/"+currentVersion)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github api returned %s", resp.Status)
	}
	var rel ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, err
	}
	latest := strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v")
	if latest == "" || !IsNewer(latest, currentVersion) {
		return nil, nil
	}

	out := &Release{
		Version:   latest,
		TagName:   rel.TagName,
		HTMLURL:   rel.HTMLURL,
		AssetName: wantAsset,
	}
	for _, a := range rel.Assets {
		switch a.Name {
		case wantAsset:
			out.AssetURL = a.BrowserDownloadURL
		case "checksums.txt":
			out.ChecksumURL = a.BrowserDownloadURL
		}
	}
	if out.AssetURL == "" {
		return nil, fmt.Errorf("release %s does not include %s", rel.TagName, wantAsset)
	}
	return out, nil
}

// Apply downloads rel, verifies its SHA-256 against checksums.txt, replaces
// the currently running executable, and starts the new version. The caller
// should quit the current process when Apply returns nil.
func Apply(ctx context.Context, rel *Release, progress func(downloaded, total int64)) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return err
	}

	var wantSHA string
	if rel.ChecksumURL != "" {
		sums, err := fetchChecksums(ctx, rel.ChecksumURL)
		if err != nil {
			return fmt.Errorf("fetch checksums: %w", err)
		}
		wantSHA = sums[rel.AssetName]
		if wantSHA == "" {
			return fmt.Errorf("checksums.txt has no entry for %s", rel.AssetName)
		}
	}

	dir := filepath.Dir(exe)
	tmpPath := filepath.Join(dir, ".tsdrop-update.tmp")
	_ = os.Remove(tmpPath)
	defer func() {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()

	gotSHA, err := downloadFile(ctx, rel.AssetURL, tmpPath, progress)
	if err != nil {
		return fmt.Errorf("download update: %w", err)
	}
	if wantSHA != "" && !strings.EqualFold(gotSHA, wantSHA) {
		return fmt.Errorf("sha256 mismatch: got %s, want %s", gotSHA, wantSHA)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmpPath, 0o755); err != nil {
			return err
		}
	}

	if err := swapExecutable(exe, tmpPath); err != nil {
		return fmt.Errorf("replace executable: %w", err)
	}
	tmpPath = "" // moved into place

	// On macOS, if running inside a .app bundle, refresh the ad-hoc signature
	// and update Info.plist version if possible, then relaunch the bundle.
	if runtime.GOOS == "darwin" {
		if appBundle := findMacAppBundle(exe); appBundle != "" {
			_ = exec.Command("codesign", "--force", "--deep", "--sign", "-", appBundle).Run()
			return exec.Command("open", "-n", appBundle).Start()
		}
	}

	return exec.Command(exe).Start()
}

// CleanupOld removes leftover .old binaries from a previous Windows update.
func CleanupOld() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	_ = os.Remove(exe + ".old")
}

func swapExecutable(exe, newPath string) error {
	if runtime.GOOS == "windows" {
		oldPath := exe + ".old"
		_ = os.Remove(oldPath)
		if err := os.Rename(exe, oldPath); err != nil {
			return err
		}
		if err := os.Rename(newPath, exe); err != nil {
			_ = os.Rename(oldPath, exe) // rollback
			return err
		}
		return nil
	}
	return os.Rename(newPath, exe)
}

func findMacAppBundle(exe string) string {
	// Expected layout: /path/to/tsdrop.app/Contents/MacOS/tsdrop-desktop
	macosDir := filepath.Dir(exe)
	if filepath.Base(macosDir) != "MacOS" {
		return ""
	}
	contentsDir := filepath.Dir(macosDir)
	if filepath.Base(contentsDir) != "Contents" {
		return ""
	}
	appDir := filepath.Dir(contentsDir)
	if strings.HasSuffix(appDir, ".app") {
		return appDir
	}
	return ""
}

func fetchChecksums(ctx context.Context, url string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	return ParseChecksums(resp.Body), nil
}

// ParseChecksums parses sha256sum output ("<hash>  <filename>").
func ParseChecksums(r io.Reader) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 {
			name := strings.TrimPrefix(fields[1], "*")
			out[filepath.Base(name)] = strings.ToLower(fields[0])
		}
	}
	return out
}

func downloadFile(ctx context.Context, url, dst string, progress func(downloaded, total int64)) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %s", resp.Status)
	}

	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	total := resp.ContentLength
	var downloaded int64
	buf := make([]byte, 32*1024)
	lastTick := time.Time{}

	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return "", werr
			}
			h.Write(buf[:n])
			downloaded += int64(n)
			if progress != nil {
				now := time.Now()
				if now.Sub(lastTick) >= 100*time.Millisecond {
					lastTick = now
					progress(downloaded, total)
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	if progress != nil {
		progress(downloaded, total)
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// IsNewer reports whether candidate is a strictly newer semver than current.
func IsNewer(candidate, current string) bool {
	a := parseSemver(candidate)
	b := parseSemver(current)
	for i := 0; i < 3; i++ {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

func parseSemver(v string) [3]int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	var out [3]int
	parts := strings.Split(v, ".")
	for i := 0; i < len(parts) && i < 3; i++ {
		out[i], _ = strconv.Atoi(parts[i])
	}
	return out
}
