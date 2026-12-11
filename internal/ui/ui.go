// Package ui serves the local browser UI (bound to 127.0.0.1 only).
package ui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"tailcarry/internal/events"
	"tailcarry/internal/sender"
	"tailcarry/internal/tsclient"
)

//go:embed web/*
var webFS embed.FS

// DefaultAddr is the default localhost address for the web UI.
const DefaultAddr = "127.0.0.1:7798"

// Progress is broadcast over SSE while a file upload is being streamed to a peer.
type Progress struct {
	ID       string `json:"id"`
	Peer     string `json:"peer"`
	FileName string `json:"fileName"`
	Sent     int64  `json:"sent"`
	Total    int64  `json:"total"`
	Done     bool   `json:"done,omitempty"`
	Error    string `json:"error,omitempty"`
}

// Server serves the local web UI and its JSON/SSE API.
type Server struct {
	TS      tsclient.Client
	Sender  *sender.Client
	Events  *events.Log
	Inbox   string
	Version string
	Token   string

	mu       sync.Mutex
	progSubs map[chan Progress]struct{}
}

// NewServer creates a UI server with a fresh random CSRF token.
func NewServer(ts tsclient.Client, snd *sender.Client, ev *events.Log, inbox, version string) *Server {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return &Server{
		TS:       ts,
		Sender:   snd,
		Events:   ev,
		Inbox:    inbox,
		Version:  version,
		Token:    hex.EncodeToString(b[:]),
		progSubs: map[chan Progress]struct{}{},
	}
}

// Handler returns the HTTP handler for the local web UI.
func (s *Server) Handler() http.Handler {
	sub, _ := fs.Sub(webFS, "web")
	fileSrv := http.FileServer(http.FS(sub))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/index.html" {
			fileSrv.ServeHTTP(w, r)
			return
		}
		raw, err := webFS.ReadFile("web/index.html")
		if err != nil {
			http.Error(w, "missing index.html", http.StatusInternalServerError)
			return
		}
		html := strings.ReplaceAll(string(raw), "{{TSDROP_TOKEN}}", s.Token)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, html)
	})
	mux.HandleFunc("GET /ui/peers", s.handlePeers)
	mux.HandleFunc("GET /ui/history", s.handleHistory)
	mux.HandleFunc("GET /ui/events", s.handleEvents)
	mux.HandleFunc("POST /ui/send/message", s.requireToken(s.handleSendMessage))
	mux.HandleFunc("POST /ui/send/file", s.requireToken(s.handleSendFile))
	mux.HandleFunc("POST /ui/open-inbox", s.requireToken(s.handleOpenInbox))

	return s.guardHost(mux)
}

func (s *Server) guardHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		switch strings.ToLower(host) {
		case "127.0.0.1", "localhost", "::1":
			next.ServeHTTP(w, r)
		default:
			http.Error(w, "forbidden host", http.StatusForbidden)
		}
	})
}

func (s *Server) requireToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("X-Tsdrop-Token")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.Token)) != 1 {
			writeErr(w, http.StatusForbidden, "invalid or missing token")
			return
		}
		next(w, r)
	}
}

type peerView struct {
	tsclient.Peer
	Ready         bool   `json:"ready"`
	TsdropVersion string `json:"tsdropVersion,omitempty"`
}

func (s *Server) handlePeers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	self, err := s.TS.Self(ctx)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	peers, err := s.TS.Peers(ctx)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	views := make([]peerView, len(peers))
	var wg sync.WaitGroup
	for i, p := range peers {
		views[i] = peerView{Peer: p}
		if !p.Online {
			continue
		}
		wg.Add(1)
		go func(idx int, peer tsclient.Peer) {
			defer wg.Done()
			if h, err := s.Sender.Probe(ctx, peer); err == nil {
				views[idx].Ready = true
				views[idx].TsdropVersion = h.Version
			}
		}(i, p)
	}
	wg.Wait()

	sort.Slice(views, func(i, j int) bool {
		if views[i].Ready != views[j].Ready {
			return views[i].Ready
		}
		if views[i].Online != views[j].Online {
			return views[i].Online
		}
		return views[i].Name < views[j].Name
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"self":    self,
		"peers":   views,
		"inbox":   s.Inbox,
		"version": s.Version,
	})
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	peer := r.URL.Query().Get("peer")
	limit := 200
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 1000 {
			limit = n
		}
	}
	items, err := s.Events.Recent(peer, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if items == nil {
		items = []events.Event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleSendMessage(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Peer string `json:"peer"`
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		writeErr(w, http.StatusBadRequest, "message cannot be empty")
		return
	}
	target, err := s.resolvePeer(r.Context(), body.Peer)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.Sender.SendMessage(r.Context(), target, body.Text); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	ev, _ := s.Events.Add(events.Event{
		Dir: events.Out, Kind: events.KindMessage, Peer: target.Name, PeerOS: target.OS, Text: body.Text,
	})
	writeJSON(w, http.StatusOK, ev)
}

func (s *Server) handleSendFile(w http.ResponseWriter, r *http.Request) {
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "expected multipart/form-data")
		return
	}
	var peerQuery string
	var announcedSize int64 = -1
	var transferID string

	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			writeErr(w, http.StatusBadRequest, "missing file field")
			return
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		switch part.FormName() {
		case "peer":
			b, _ := io.ReadAll(io.LimitReader(part, 512))
			peerQuery = strings.TrimSpace(string(b))
			part.Close()
		case "size":
			b, _ := io.ReadAll(io.LimitReader(part, 64))
			if n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil && n >= 0 {
				announcedSize = n
			}
			part.Close()
		case "id":
			b, _ := io.ReadAll(io.LimitReader(part, 128))
			transferID = strings.TrimSpace(string(b))
			part.Close()
		case "file":
			defer part.Close()
			if peerQuery == "" {
				peerQuery = r.URL.Query().Get("peer")
			}
			target, err := s.resolvePeer(r.Context(), peerQuery)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			fileName := part.FileName()
			if fileName == "" {
				fileName = "file"
			}
			if transferID == "" {
				transferID = events.NewID()
			}
			saved, err := s.Sender.SendStream(r.Context(), target, fileName, part, announcedSize, func(sent, total int64) {
				s.broadcastProgress(Progress{
					ID: transferID, Peer: target.Name, FileName: fileName, Sent: sent, Total: total,
				})
			})
			if err != nil {
				s.broadcastProgress(Progress{
					ID: transferID, Peer: target.Name, FileName: fileName, Total: announcedSize, Done: true, Error: err.Error(),
				})
				writeErr(w, http.StatusBadGateway, err.Error())
				return
			}
			s.broadcastProgress(Progress{
				ID: transferID, Peer: target.Name, FileName: fileName, Sent: saved.Size, Total: saved.Size, Done: true,
			})
			ev, _ := s.Events.Add(events.Event{
				Dir: events.Out, Kind: events.KindFile, Peer: target.Name, PeerOS: target.OS,
				FileName: fileName, SavedAs: saved.Name, Size: saved.Size, SHA256: saved.SHA256,
			})
			writeJSON(w, http.StatusOK, ev)
			return
		default:
			part.Close()
		}
	}
}

func (s *Server) handleOpenInbox(w http.ResponseWriter, r *http.Request) {
	if err := OpenPath(s.Inbox); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	evCh, unsubEv := s.Events.Subscribe()
	defer unsubEv()
	progCh, unsubProg := s.subscribeProgress()
	defer unsubProg()

	fmt.Fprintf(w, ": connected\n\n")
	flusher.Flush()

	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-evCh:
			if !ok {
				return
			}
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "event: item\ndata: %s\n\n", b)
			flusher.Flush()
		case p, ok := <-progCh:
			if !ok {
				return
			}
			b, _ := json.Marshal(p)
			fmt.Fprintf(w, "event: progress\ndata: %s\n\n", b)
			flusher.Flush()
		case <-keepalive.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) subscribeProgress() (<-chan Progress, func()) {
	ch := make(chan Progress, 32)
	s.mu.Lock()
	s.progSubs[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		if _, ok := s.progSubs[ch]; ok {
			delete(s.progSubs, ch)
			close(ch)
		}
		s.mu.Unlock()
	}
}

func (s *Server) broadcastProgress(p Progress) {
	s.mu.Lock()
	for ch := range s.progSubs {
		select {
		case ch <- p:
		default:
		}
	}
	s.mu.Unlock()
}

func (s *Server) resolvePeer(ctx context.Context, query string) (tsclient.Peer, error) {
	peers, err := s.TS.Peers(ctx)
	if err != nil {
		return tsclient.Peer{}, err
	}
	if self, err := s.TS.Self(ctx); err == nil {
		peers = append(peers, self)
	}
	return tsclient.Find(peers, query)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// OpenPath opens a directory or URL in the OS file manager / browser.
func OpenPath(target string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", target)
	case "windows":
		cmd = exec.Command("cmd", "/c", "start", "", target)
	default:
		cmd = exec.Command("xdg-open", target)
	}
	return cmd.Start()
}
