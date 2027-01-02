package observability

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

var sensitiveQueryKeys = map[string]struct{}{
	"api_key":        {},
	"apikey":         {},
	"access_token":   {},
	"accesstoken":    {},
	"token":               {},
	"secret":              {},
	"webhook_secret":      {},
	"emby_webhook_secret": {},
	"pass":                {},
	"x-emby-token":        {},
	"cookie":         {},
	"password":       {},
	"receive_code":   {},
	"sign":           {},
	"signature":      {},
	"authorization":  {},
	"x-amz-security": {},
}

var cookiePairRE = regexp.MustCompile(`(?i)\b(UID|CID|SEID|KID)=([^;\s]+)`)

// Redact removes sensitive tokens and 115 cookies from free-form log strings.
func Redact(s string) string {
	return cookiePairRE.ReplaceAllString(s, "$1=***")
}

// RedactURI masks sensitive query parameters in request URIs (matching Caddyfile rules).
func RedactURI(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery == "" {
		return Redact(raw)
	}
	q := u.Query()
	changed := false
	for k := range q {
		if _, ok := sensitiveQueryKeys[strings.ToLower(k)]; ok {
			q.Set(k, "***")
			changed = true
		}
	}
	if !changed {
		return Redact(raw)
	}
	u.RawQuery = q.Encode()
	return Redact(u.String())
}

// LogEntry represents a single live log item streamed via SSE.
type LogEntry struct {
	ID      int64  `json:"id"`
	Time    string `json:"time"`
	Level   string `json:"level"`
	Logger  string `json:"logger"`
	Message string `json:"message"`
}

// LiveLogBuffer is a bounded thread-safe ring buffer with SSE subscriber wakeups.
type LiveLogBuffer struct {
	mu      sync.Mutex
	maxSize int
	nextID  int64
	entries []LogEntry
	subs    map[chan struct{}]struct{}
}

// NewLiveLogBuffer allocates a buffer keeping at most maxSize entries.
func NewLiveLogBuffer(maxSize int) *LiveLogBuffer {
	if maxSize <= 0 {
		maxSize = 1000
	}
	return &LiveLogBuffer{
		maxSize: maxSize,
		entries: make([]LogEntry, 0, min(maxSize, 256)),
		subs:    make(map[chan struct{}]struct{}),
	}
}

// Append records a new redacted log entry and wakes active SSE listeners.
func (b *LiveLogBuffer) Append(level, loggerName, message string) LogEntry {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextID++
	entry := LogEntry{
		ID:      b.nextID,
		Time:    time.Now().Local().Format(time.RFC3339Nano),
		Level:   level,
		Logger:  loggerName,
		Message: Redact(message),
	}
	if len(b.entries) >= b.maxSize {
		copy(b.entries, b.entries[1:])
		b.entries[len(b.entries)-1] = entry
	} else {
		b.entries = append(b.entries, entry)
	}
	for ch := range b.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return entry
}

// After returns entries with ID strictly greater than seq.
func (b *LiveLogBuffer) After(seq int64) []LogEntry {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]LogEntry, 0)
	for _, e := range b.entries {
		if e.ID > seq {
			out = append(out, e)
		}
	}
	return out
}

// TailCursor returns the sequence cursor so After(cursor) yields at most limit entries.
func (b *LiveLogBuffer) TailCursor(limit int) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if limit <= 0 || len(b.entries) <= limit {
		if len(b.entries) == 0 {
			return b.nextID
		}
		return b.entries[0].ID - 1
	}
	return b.entries[len(b.entries)-limit].ID - 1
}

// Clear drops all buffered entries.
func (b *LiveLogBuffer) Clear() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entries = b.entries[:0]
}

// Subscribe returns a notification channel and unsubscribe callback.
func (b *LiveLogBuffer) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}
}

// EncodeSSE formats one entry as a Server-Sent Events frame.
func (e LogEntry) EncodeSSE() string {
	data, _ := json.Marshal(e)
	return fmt.Sprintf("id: %d\ndata: %s\n\n", e.ID, data)
}

type bufferHandler struct {
	next   slog.Handler
	buffer *LiveLogBuffer
	attrs  []slog.Attr
	group  string
}

// NewLogger creates a structured logger writing to w and mirroring redacted entries to buffer.
func NewLogger(w io.Writer, buffer *LiveLogBuffer, level slog.Level) *slog.Logger {
	base := slog.NewTextHandler(w, &slog.HandlerOptions{Level: level})
	if buffer == nil {
		return slog.New(base)
	}
	return slog.New(&bufferHandler{next: base, buffer: buffer})
}

func (h *bufferHandler) Enabled(ctx context.Context, lvl slog.Level) bool {
	return h.next.Enabled(ctx, lvl)
}

func (h *bufferHandler) Handle(ctx context.Context, r slog.Record) error {
	var parts []string
	parts = append(parts, r.Message)
	loggerName := "ministrm"
	for _, a := range h.attrs {
		if a.Key == "logger" {
			loggerName = a.Value.String()
			continue
		}
		parts = append(parts, fmt.Sprintf("%s=%v", a.Key, a.Value.Any()))
	}
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "logger" {
			loggerName = a.Value.String()
			return true
		}
		parts = append(parts, fmt.Sprintf("%s=%v", a.Key, a.Value.Any()))
		return true
	})
	h.buffer.Append(r.Level.String(), loggerName, strings.Join(parts, " "))
	return h.next.Handle(ctx, r)
}

func (h *bufferHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	merged := make([]slog.Attr, 0, len(h.attrs)+len(attrs))
	merged = append(merged, h.attrs...)
	merged = append(merged, attrs...)
	return &bufferHandler{next: h.next.WithAttrs(attrs), buffer: h.buffer, attrs: merged, group: h.group}
}

func (h *bufferHandler) WithGroup(name string) slog.Handler {
	return &bufferHandler{next: h.next.WithGroup(name), buffer: h.buffer, attrs: h.attrs, group: name}
}
