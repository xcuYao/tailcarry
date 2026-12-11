// Package events records sent and received items in the inbox and fans
// them out to live subscribers (the web UI, desktop notifications).
package events

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Direction of an event.
const (
	In  = "in"
	Out = "out"
)

// Kinds of an event.
const (
	KindFile    = "file"
	KindMessage = "message"
)

// Event is one sent or received file or message.
type Event struct {
	ID       string    `json:"id"`
	Time     time.Time `json:"time"`
	Dir      string    `json:"dir"`  // "in" or "out"
	Kind     string    `json:"kind"` // "file" or "message"
	Peer     string    `json:"peer"` // short name of the other device
	PeerOS   string    `json:"peerOS,omitempty"`
	Text     string    `json:"text,omitempty"`
	FileName string    `json:"fileName,omitempty"` // name requested by the sender
	SavedAs  string    `json:"savedAs,omitempty"`  // name stored in the inbox
	Size     int64     `json:"size,omitempty"`
	SHA256   string    `json:"sha256,omitempty"`
	Error    string    `json:"error,omitempty"`
}

// NewID returns a random event ID.
func NewID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Log appends events to <inbox>/.tailcarry/events.jsonl (or legacy
// <inbox>/.tsdrop/events.jsonl when present) and messages to
// <inbox>/messages.log, and broadcasts them to subscribers.
type Log struct {
	Inbox   string
	metaDir string

	mu   sync.Mutex
	subs map[chan Event]struct{}
}

func resolveMetaDir(inbox string) string {
	newDir := filepath.Join(inbox, ".tailcarry")
	if _, err := os.Stat(newDir); err == nil {
		return newDir
	}
	legacyDir := filepath.Join(inbox, ".tsdrop")
	if _, err := os.Stat(legacyDir); err == nil {
		return legacyDir
	}
	return newDir
}

// Open prepares the inbox directory and returns a Log.
// Existing legacy .tsdrop event directories are reused in place so no history is lost.
func Open(inbox string) (*Log, error) {
	metaDir := resolveMetaDir(inbox)
	if err := os.MkdirAll(metaDir, 0o755); err != nil {
		return nil, err
	}
	return &Log{Inbox: inbox, metaDir: metaDir, subs: map[chan Event]struct{}{}}, nil
}

func (l *Log) eventsPath() string { return filepath.Join(l.metaDir, "events.jsonl") }

// MessagesPath is the human-readable message log.
func (l *Log) MessagesPath() string { return filepath.Join(l.Inbox, "messages.log") }

// Add fills in ID/Time if missing, persists the event and broadcasts it.
func (l *Log) Add(e Event) (Event, error) {
	if e.ID == "" {
		e.ID = NewID()
	}
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	line, err := json.Marshal(e)
	if err != nil {
		return e, err
	}
	l.mu.Lock()
	err = appendLine(l.eventsPath(), string(line))
	if err == nil && e.Kind == KindMessage && e.Dir == In && e.Error == "" {
		err = appendLine(l.MessagesPath(), FormatMessageLine(e))
	}
	for ch := range l.subs {
		select {
		case ch <- e:
		default: // slow subscriber: drop rather than block transfers
		}
	}
	l.mu.Unlock()
	return e, err
}

// FormatMessageLine renders a received message for messages.log.
func FormatMessageLine(e Event) string {
	who := e.Peer
	if e.PeerOS != "" {
		who = fmt.Sprintf("%s (%s)", e.Peer, e.PeerOS)
	}
	text := strings.ReplaceAll(e.Text, "\n", "\n    ")
	return fmt.Sprintf("%s  %s  →  %s", e.Time.Local().Format("2006-01-02 15:04:05"), who, text)
}

func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Subscribe returns a channel of new events; call the returned func to stop.
func (l *Log) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 64)
	l.mu.Lock()
	l.subs[ch] = struct{}{}
	l.mu.Unlock()
	return ch, func() {
		l.mu.Lock()
		if _, ok := l.subs[ch]; ok {
			delete(l.subs, ch)
			close(ch)
		}
		l.mu.Unlock()
	}
}

// Recent returns up to limit most recent events, oldest first. If peer is
// non-empty only events with that peer are returned.
func (l *Log) Recent(peer string, limit int) ([]Event, error) {
	return ReadRecent(l.eventsPath(), peer, limit)
}

// ReadRecent reads an events.jsonl file.
func ReadRecent(path, peer string, limit int) ([]Event, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var all []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		if peer != "" && e.Peer != peer {
			continue
		}
		all = append(all, e)
		if limit > 0 && len(all) > 4*limit {
			all = append([]Event(nil), all[len(all)-limit:]...)
		}
	}
	if limit > 0 && len(all) > limit {
		all = all[len(all)-limit:]
	}
	return all, sc.Err()
}

// EventsPath returns the events file for an inbox directory.
func EventsPath(inbox string) string { return filepath.Join(resolveMetaDir(inbox), "events.jsonl") }
