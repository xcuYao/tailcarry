// Package sender sends files and messages to peer tsdrop instances over
// the Tailscale network.
package sender

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"tailcarry/internal/peerapi"
	"tailcarry/internal/tsclient"
)

// Client talks to peer tsdrop servers.
type Client struct {
	Port       int
	HTTPClient *http.Client
	// BaseURL overrides the peer URL (used in tests).
	BaseURL string
}

// New returns a Client targeting port (defaults to peerapi.DefaultPort).
func New(port int) *Client {
	if port <= 0 {
		port = peerapi.DefaultPort
	}
	return &Client{
		Port:       port,
		HTTPClient: &http.Client{},
	}
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

func (c *Client) baseURL(to tsclient.Peer) (string, error) {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/"), nil
	}
	ip, ok := to.PrimaryIP()
	if !ok {
		return "", fmt.Errorf("peer %q has no Tailscale IP", to.Name)
	}
	port := c.Port
	if port <= 0 {
		port = peerapi.DefaultPort
	}
	return "http://" + netip.AddrPortFrom(ip, uint16(port)).String(), nil
}

// Probe checks if a peer is running tsdrop, with a short timeout.
func (c *Client) Probe(ctx context.Context, to tsclient.Peer) (peerapi.Hello, error) {
	base, err := c.baseURL(to)
	if err != nil {
		return peerapi.Hello{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/hello", nil)
	if err != nil {
		return peerapi.Hello{}, err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return peerapi.Hello{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return peerapi.Hello{}, readAPIError(resp)
	}
	var h peerapi.Hello
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		return peerapi.Hello{}, err
	}
	if h.App != "tsdrop" {
		return peerapi.Hello{}, fmt.Errorf("unexpected service on port %d", c.Port)
	}
	return h, nil
}

// SendMessage sends UTF-8 text to a peer.
func (c *Client) SendMessage(ctx context.Context, to tsclient.Peer, text string) (string, error) {
	base, err := c.baseURL(to)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/message", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", readAPIError(resp)
	}
	var res struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&res)
	return res.ID, nil
}

// SendFile sends a local file path to a peer, reporting progress as bytes are sent.
func (c *Client) SendFile(ctx context.Context, to tsclient.Peer, path string, progress func(sent, total int64)) (peerapi.Saved, error) {
	f, err := os.Open(path)
	if err != nil {
		return peerapi.Saved{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return peerapi.Saved{}, err
	}
	if st.IsDir() {
		return peerapi.Saved{}, fmt.Errorf("%s is a directory (only files are supported)", path)
	}
	return c.SendStream(ctx, to, filepath.Base(path), f, st.Size(), progress)
}

// SendStream streams r to a peer as a file with the given name and optional
// size (-1 if unknown). It computes SHA-256 on the fly and sends it as an
// HTTP trailer so the receiver verifies integrity without buffering.
func (c *Client) SendStream(ctx context.Context, to tsclient.Peer, name string, r io.Reader, size int64, progress func(sent, total int64)) (peerapi.Saved, error) {
	base, err := c.baseURL(to)
	if err != nil {
		return peerapi.Saved{}, err
	}
	u := base + "/api/v1/file?name=" + url.QueryEscape(name)

	h := sha256.New()
	trailers := http.Header{peerapi.TrailerSHA256: nil}
	body := &hashingReader{
		r:        r,
		h:        h,
		total:    size,
		trailers: trailers,
		progress: progress,
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, body)
	if err != nil {
		return peerapi.Saved{}, err
	}
	// Use chunked transfer encoding (ContentLength = -1) so HTTP/1.1 trailers
	// are sent after EOF, and pass the known size in X-Tsdrop-Size.
	req.ContentLength = -1
	req.Trailer = trailers
	if size >= 0 {
		req.Header.Set(peerapi.HeaderSize, strconv.FormatInt(size, 10))
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return peerapi.Saved{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return peerapi.Saved{}, readAPIError(resp)
	}
	var saved peerapi.Saved
	if err := json.NewDecoder(resp.Body).Decode(&saved); err != nil {
		return peerapi.Saved{}, fmt.Errorf("decode response: %w", err)
	}
	return saved, nil
}

type hashingReader struct {
	r        io.Reader
	h        hash.Hash
	sent     int64
	total    int64
	trailers http.Header
	progress func(sent, total int64)
	lastTick time.Time
	done     bool
}

func (hr *hashingReader) Read(p []byte) (int, error) {
	n, err := hr.r.Read(p)
	if n > 0 {
		hr.h.Write(p[:n])
		hr.sent += int64(n)
		if hr.progress != nil {
			now := time.Now()
			if now.Sub(hr.lastTick) >= 100*time.Millisecond {
				hr.lastTick = now
				hr.progress(hr.sent, hr.total)
			}
		}
	}
	if errors.Is(err, io.EOF) && !hr.done {
		hr.done = true
		hr.trailers.Set(peerapi.TrailerSHA256, hex.EncodeToString(hr.h.Sum(nil)))
		if hr.progress != nil {
			hr.progress(hr.sent, hr.total)
		}
	}
	return n, err
}

func readAPIError(resp *http.Response) error {
	var body struct {
		Error string `json:"error"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if json.Unmarshal(b, &body) == nil && body.Error != "" {
		return fmt.Errorf("peer returned %d: %s", resp.StatusCode, body.Error)
	}
	msg := strings.TrimSpace(string(b))
	if msg == "" {
		msg = resp.Status
	}
	return fmt.Errorf("peer returned %d: %s", resp.StatusCode, msg)
}
