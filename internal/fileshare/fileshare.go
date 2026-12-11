// Package fileshare serves a local directory over HTTP with a clean,
// responsive web file browser (breadcrumbs, search, image lightbox, downloads).
package fileshare

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

//go:embed index.html
var pageHTML string

var pageTmpl = template.Must(template.New("fileshare").Parse(pageHTML))

// Entry represents one file or directory in a listing.
type Entry struct {
	Name    string `json:"name"`
	Href    string `json:"href"`
	RawURL  string `json:"rawUrl"`
	IsDir   bool   `json:"isDir"`
	IsImage bool   `json:"isImage"`
	Kind    string `json:"kind"`
	Size    int64  `json:"size"`
	SizeStr string `json:"sizeStr"`
	ModTime string `json:"modTime"`
}

// Crumb is one breadcrumb link segment.
type Crumb struct {
	Name string
	Href string
}

type pageData struct {
	RootName string
	RelPath  string
	Crumbs   []Crumb
	Entries  []Entry
	EntriesJ template.JS
	Count    int
}

// NewHandler returns an http.Handler serving dir with a styled web UI.
func NewHandler(dir string) http.Handler {
	absRoot, err := filepath.Abs(dir)
	if err != nil {
		absRoot = dir
	}
	rootName := filepath.Base(absRoot)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		cleanURLPath := path.Clean("/" + r.URL.Path)
		if strings.Contains(cleanURLPath, "..") {
			http.NotFound(w, r)
			return
		}
		rel := strings.TrimPrefix(cleanURLPath, "/")
		// Reject hidden path segments (e.g. .DS_Store, .git, .tsdrop).
		if rel != "" {
			for _, seg := range strings.Split(rel, "/") {
				if strings.HasPrefix(seg, ".") {
					http.NotFound(w, r)
					return
				}
			}
		}

		fsPath := filepath.Join(absRoot, filepath.FromSlash(rel))
		// Double-check containment inside absRoot.
		if fsPath != absRoot && !strings.HasPrefix(fsPath, absRoot+string(filepath.Separator)) {
			http.NotFound(w, r)
			return
		}

		info, err := os.Stat(fsPath)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if !info.IsDir() {
			if r.URL.Query().Get("download") == "1" {
				w.Header().Set("Content-Disposition",
					fmt.Sprintf("attachment; filename=%q", info.Name()))
			}
			http.ServeFile(w, r, fsPath)
			return
		}

		// Ensure trailing slash on directory URLs so relative links work cleanly.
		if !strings.HasSuffix(r.URL.Path, "/") {
			http.Redirect(w, r, r.URL.Path+"/", http.StatusMovedPermanently)
			return
		}

		dirEnts, err := os.ReadDir(fsPath)
		if err != nil {
			http.Error(w, "unable to read directory", http.StatusInternalServerError)
			return
		}

		entries := make([]Entry, 0, len(dirEnts))
		for _, de := range dirEnts {
			name := de.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			fi, err := de.Info()
			if err != nil {
				continue
			}
			isDir := fi.IsDir()
			escaped := url.PathEscape(name)
			href := escaped
			if isDir {
				href += "/"
			}
			rawURL := cleanURLPath
			if !strings.HasSuffix(rawURL, "/") {
				rawURL += "/"
			}
			rawURL += escaped
			isImg := !isDir && isImageName(name)
			sizeStr := "—"
			if !isDir {
				sizeStr = formatSize(fi.Size())
			}
			entries = append(entries, Entry{
				Name:    name,
				Href:    href,
				RawURL:  rawURL,
				IsDir:   isDir,
				IsImage: isImg,
				Kind:    classifyKind(name, isDir),
				Size:    fi.Size(),
				SizeStr: sizeStr,
				ModTime: fi.ModTime().Format("2006-01-02 15:04"),
			})
		}

		sort.Slice(entries, func(i, j int) bool {
			if entries[i].IsDir != entries[j].IsDir {
				return entries[i].IsDir
			}
			return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
		})

		crumbs := buildCrumbs(rootName, rel)
		rawJSON, _ := json.Marshal(entries)
		data := pageData{
			RootName: rootName,
			RelPath:  cleanURLPath,
			Crumbs:   crumbs,
			Entries:  entries,
			EntriesJ: template.JS(rawJSON),
			Count:    len(entries),
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = pageTmpl.Execute(w, data)
	})
}

func buildCrumbs(rootName, rel string) []Crumb {
	crumbs := []Crumb{{Name: rootName, Href: "/"}}
	if rel == "" {
		return crumbs
	}
	parts := strings.Split(rel, "/")
	acc := ""
	for _, p := range parts {
		if p == "" {
			continue
		}
		acc += "/" + url.PathEscape(p)
		crumbs = append(crumbs, Crumb{Name: p, Href: acc + "/"})
	}
	return crumbs
}

func isImageName(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".bmp", ".ico":
		return true
	}
	return false
}

func classifyKind(name string, isDir bool) string {
	if isDir {
		return "dir"
	}
	if isImageName(name) {
		return "image"
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".zip", ".tar", ".gz", ".7z", ".rar", ".dmg", ".pkg":
		return "archive"
	case ".mp4", ".mov", ".mkv", ".webm", ".avi":
		return "video"
	case ".mp3", ".wav", ".flac", ".m4a", ".ogg":
		return "audio"
	case ".md", ".txt", ".pdf", ".doc", ".docx", ".xls", ".xlsx", ".csv", ".json", ".yaml", ".yml", ".go", ".js", ".ts", ".py":
		return "doc"
	default:
		return "file"
	}
}

func formatSize(n int64) string {
	const u = 1024
	if n < u {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(u), 0
	for v := n / u; v >= u; v /= u {
		div *= u
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
