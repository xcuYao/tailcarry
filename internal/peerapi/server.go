// Package peerapi is the receiving side of tsdrop: an HTTP server bound to
// this device's Tailscale addresses that accepts files and messages from
// other tailnet devices.
package peerapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tailcarry/internal/events"
	"tailcarry/internal/tsclient"
)

// Protocol constants shared with the sender.
const (
	DefaultPort    = 7799
	HeaderSize     = "X-Tsdrop-Size"
	TrailerSHA256  = "X-Tsdrop-Sha256"
	MaxMessageSize = 64 << 10
)

// Hello is returned by GET /api/v1/hello.
type Hello struct {
	App     string `json:"app"`
	Version string `json:"version"`
	Name    string `json:"name"`
	OS      string `json:"os"`
}

// Server handles peer requests.
type Server struct {
	TS      tsclient.Client
	Store   *Store
	Events  *events.Log
	Allow   AllowList
	Version string
	Logf    func(format string, args ...any)

	// TrustAddr decides whether a remote IP may even be looked up.
	// Defaults to tsclient.IsTailscaleAddr; tests override it.
	TrustAddr func(netip.Addr) bool

	mu sync.RWMutex
}

// SetInbox atomically switches the active Store and Events log at runtime.
func (s *Server) SetInbox(st *Store, ev *events.Log) {
	s.mu.Lock()
	s.Store = st
	s.Events = ev
	s.mu.Unlock()
}

func (s *Server) inbox() (*Store, *events.Log) {
	s.mu.RLock()
	st, ev := s.Store, s.Events
	s.mu.RUnlock()
	return st, ev
}

type ctxKey struct{}

// PeerFrom returns the authenticated peer of a request.
func PeerFrom(ctx context.Context) (tsclient.Peer, bool) {
	p, ok := ctx.Value(ctxKey{}).(tsclient.Peer)
	return p, ok
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	} else {
		log.Printf(format, args...)
	}
}

// Handler returns the HTTP handler for the peer API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/hello", s.handleHello)
	mux.HandleFunc("POST /api/v1/message", s.handleMessage)
	mux.HandleFunc("PUT /api/v1/file", s.handleFile)
	return s.auth(mux)
}

func (s *Server) auth(next http.Handler) http.Handler {
	trust := s.TrustAddr
	if trust == nil {
		trust = tsclient.IsTailscaleAddr
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ap, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil || !trust(ap.Addr()) {
			writeErr(w, http.StatusForbidden, "only tailnet devices may connect")
			return
		}
		peer, err := s.TS.WhoIs(context.WithoutCancel(r.Context()), ap.Addr().Unmap())
		if err != nil {
			s.logf("refused %s: whois failed: %v", ap.Addr(), err)
			writeErr(w, http.StatusForbidden, "unknown tailnet device")
			return
		}
		if !s.Allow.Match(peer) {
			s.logf("refused %s (%s): not in allow list", peer.Name, ap.Addr())
			writeErr(w, http.StatusForbidden, "this device is not allowed to send here")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, peer)))
	})
}

func (s *Server) handleHello(w http.ResponseWriter, r *http.Request) {
	self, _ := s.TS.Self(r.Context())
	writeJSON(w, http.StatusOK, Hello{App: "tsdrop", Version: s.Version, Name: self.Name, OS: self.OS})
}

func (s *Server) handleMessage(w http.ResponseWriter, r *http.Request) {
	peer, _ := PeerFrom(r.Context())
	var body struct {
		Text string `json:"text"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxMessageSize+1024))
	if err := dec.Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid message body")
		return
	}
	if strings.TrimSpace(body.Text) == "" || len(body.Text) > MaxMessageSize || !utf8.ValidString(body.Text) {
		writeErr(w, http.StatusBadRequest, "message must be non-empty UTF-8 text up to 64KB")
		return
	}
	_, evLog := s.inbox()
	ev, err := evLog.Add(events.Event{
		Dir: events.In, Kind: events.KindMessage, Peer: peer.Name, PeerOS: peer.OS, Text: body.Text,
	})
	if err != nil {
		s.logf("record message: %v", err)
	}
	s.logf("message from %s (%d bytes)", peer.Name, len(body.Text))
	writeJSON(w, http.StatusOK, map[string]string{"id": ev.ID})
}

func (s *Server) handleFile(w http.ResponseWriter, r *http.Request) {
	peer, _ := PeerFrom(r.Context())
	name := r.URL.Query().Get("name")
	if name == "" {
		writeErr(w, http.StatusBadRequest, "missing name")
		return
	}
	size := int64(-1)
	if v := r.Header.Get(HeaderSize); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeErr(w, http.StatusBadRequest, "invalid "+HeaderSize)
			return
		}
		size = n
	} else if r.ContentLength >= 0 {
		size = r.ContentLength
	}
	store, evLog := s.inbox()
	if store.MaxSize > 0 && size > store.MaxSize {
		writeErr(w, http.StatusRequestEntityTooLarge, ErrTooLarge.Error())
		return
	}

	start := time.Now()
	saved, err := store.Save(name, r.Body, size, func() string {
		if v := r.Trailer.Get(TrailerSHA256); v != "" {
			return v
		}
		return r.Header.Get(TrailerSHA256)
	})
	ev := events.Event{
		Dir: events.In, Kind: events.KindFile, Peer: peer.Name, PeerOS: peer.OS,
		FileName: name, SavedAs: saved.Name, Size: saved.Size, SHA256: saved.SHA256,
	}
	if err != nil {
		s.logf("file %q from %s failed: %v", name, peer.Name, err)
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, ErrTooLarge):
			status = http.StatusRequestEntityTooLarge
		case errors.Is(err, ErrChecksum), errors.Is(err, ErrShort):
			status = http.StatusBadRequest
		}
		// Don't record aborted uploads (e.g. sender cancelled) as events
		// unless they were integrity failures worth surfacing.
		if status != http.StatusInternalServerError {
			ev.Error = err.Error()
			evLog.Add(ev)
		}
		writeErr(w, status, err.Error())
		return
	}
	if _, err := evLog.Add(ev); err != nil {
		s.logf("record file: %v", err)
	}
	s.logf("file %q from %s saved as %q (%d bytes, %s)", name, peer.Name, saved.Name, saved.Size, time.Since(start).Round(time.Millisecond))
	writeJSON(w, http.StatusOK, saved)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// ListenAndServe binds the peer API to this device's Tailscale addresses on
// port and serves until ctx is cancelled. If Tailscale is not up yet it
// keeps retrying, so tsdrop may start before Tailscale at boot.
func (s *Server) ListenAndServe(ctx context.Context, port int) error {
	h := s.Handler()
	var wg sync.WaitGroup
	defer wg.Wait()
	bound := map[netip.Addr]*http.Server{}
	died := make(chan netip.Addr, 8)
	defer func() {
		for _, srv := range bound {
			srv.Close()
		}
	}()
	var lastErr string
	for {
		self, err := s.TS.Self(ctx)
		if err != nil {
			if msg := err.Error(); msg != lastErr {
				s.logf("waiting for Tailscale: %v", err)
				lastErr = msg
			}
		} else {
			for _, ip := range self.IPs {
				if _, ok := bound[ip]; ok {
					continue
				}
				addr := netip.AddrPortFrom(ip, uint16(port)).String()
				ln, err := net.Listen("tcp", addr)
				if err != nil {
					if msg := err.Error(); msg != lastErr {
						s.logf("listen %s: %v (will retry)", addr, err)
						lastErr = msg
					}
					continue
				}
				srv := &http.Server{Handler: h, ReadHeaderTimeout: 15 * time.Second}
				bound[ip] = srv
				s.logf("listening for tailnet peers on %s", addr)
				wg.Add(1)
				go func(ip netip.Addr, addr string) {
					defer wg.Done()
					if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
						s.logf("peer listener %s stopped: %v", addr, err)
					}
					select {
					case died <- ip:
					default:
					}
				}(ip, addr)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case ip := <-died:
			delete(bound, ip)
		case <-time.After(5 * time.Second):
		}
	}
}
