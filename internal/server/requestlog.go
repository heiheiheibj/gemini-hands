package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/luckfu/gemini-hands/internal/config"
)

const (
	requestLogMaxBytes  = 5 * 1024 * 1024 // 5MB single-generation rotation
	requestRingCapacity = 200
)

var requestLogMu sync.Mutex

// RequestEntry is a single summarized HTTP request kept in the in-memory ring buffer.
type RequestEntry struct {
	Time   time.Time
	Method string
	Path   string
	Status int
	DurMs  int64
	Auth   string
}

// RequestRing is a thread-safe fixed-capacity ring buffer of recent HTTP requests.
type RequestRing struct {
	mu      sync.Mutex
	cap     int
	entries []RequestEntry
}

// NewRequestRing creates a RequestRing with the given capacity (defaults to 200).
func NewRequestRing(capacity int) *RequestRing {
	if capacity <= 0 {
		capacity = requestRingCapacity
	}
	return &RequestRing{
		cap:     capacity,
		entries: make([]RequestEntry, 0, capacity),
	}
}

// Append adds an entry, evicting the oldest entry when full.
func (r *RequestRing) Append(e RequestEntry) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.entries) >= r.cap {
		copy(r.entries, r.entries[1:])
		r.entries[len(r.entries)-1] = e
		return
	}
	r.entries = append(r.entries, e)
}

// Recent returns up to limit entries in reverse chronological order (newest first).
func (r *RequestRing) Recent(limit int) []RequestEntry {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(r.entries)
	if n == 0 {
		return nil
	}
	if limit <= 0 || limit > n {
		limit = n
	}
	out := make([]RequestEntry, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		out = append(out, r.entries[i])
	}
	return out
}

// LastBearer returns the timestamp of the latest auth=bearer entry in memory.
func (r *RequestRing) LastBearer() time.Time {
	if r == nil {
		return time.Time{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.entries) - 1; i >= 0; i-- {
		if r.entries[i].Auth == "bearer" {
			return r.entries[i].Time
		}
	}
	return time.Time{}
}

func appendRequestLog(path, line string, maxBytes int64) {
	requestLogMu.Lock()
	defer requestLogMu.Unlock()
	if maxBytes > 0 {
		if info, err := os.Stat(path); err == nil && info.Size() >= maxBytes {
			_ = os.Rename(path, path+".1")
		}
	}
	if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.WriteString(line + "\n")
		_ = f.Close()
	}
}

// statusCapture records the response status and a small prefix of the body
// for diagnostics without altering what the client receives.
type statusCapture struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (w *statusCapture) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCapture) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.buf.Len() < 4096 {
		w.buf.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

// Flush forwards streaming (SSE) responses without buffering them.
func (w *statusCapture) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// withRequestLog records requests into the in-memory ring buffer (all modes)
// and, when writeFile is true (remote mode), prints to stdout and appends to
// ~/.gemini-hands/requests.log with 5MB single-generation rotation.
// Secrets (tokens, passwords, codes) are never logged.
func withRequestLog(next http.Handler, ring *RequestRing, writeFile bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusCapture{ResponseWriter: w}
		authFlag := "none"
		if h := r.Header.Get("Authorization"); h != "" {
			switch {
			case strings.HasPrefix(h, "Bearer "):
				authFlag = "bearer"
			case strings.HasPrefix(h, "Basic "):
				authFlag = "basic"
			default:
				authFlag = "other"
			}
		}
		q := r.URL.Query()
		extra := ""
		if client := q.Get("client_id"); client != "" {
			extra += " client=" + client
		}
		if errParam := q.Get("error"); errParam != "" {
			extra += " err=" + errParam
		}
		// For OAuth endpoints, peek the form/JSON body for key fields (no secrets).
		if writeFile && r.Method == http.MethodPost && (r.URL.Path == "/token" || r.URL.Path == "/register" || r.URL.Path == "/oauth/approve") {
			if body, err := io.ReadAll(io.LimitReader(r.Body, 64*1024)); err == nil {
				r.Body = io.NopCloser(bytes.NewReader(body))
				vals, _ := url.ParseQuery(string(body))
				get := func(k string) string {
					if v := vals.Get(k); v != "" {
						return v
					}
					var m map[string]any
					if json.Unmarshal(body, &m) == nil {
						if s, ok := m[k].(string); ok {
							return s
						}
					}
					return ""
				}
				if gt := get("grant_type"); gt != "" {
					extra += " grant=" + gt
				}
				if cid := get("client_id"); cid != "" {
					extra += " cid=" + cid
				}
				if ru := get("redirect_uri"); ru != "" {
					extra += " redirect=" + ru
				}
			}
		}
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		elapsed := time.Since(start)

		// Skip self-polling of /web/status so refreshing the status page doesn't
		// evict real MCP/OAuth requests from the recent table.
		if ring != nil && !(r.Method == http.MethodGet && r.URL.Path == "/web/status") {
			ring.Append(RequestEntry{
				Time:   start,
				Method: r.Method,
				Path:   r.URL.Path,
				Status: status,
				DurMs:  elapsed.Milliseconds(),
				Auth:   authFlag,
			})
		}

		if !writeFile {
			return
		}

		line := fmt.Sprintf("[HTTP] %s %s %s -> %d (%s) auth=%s%s",
			start.Format("2006-01-02 15:04:05.000"), r.Method, r.URL.Path, status,
			elapsed.Round(time.Microsecond), authFlag, extra)
		if status >= 300 && status < 400 {
			if loc := rec.Header().Get("Location"); loc != "" {
				if u, err := url.Parse(loc); err == nil {
					keys := make([]string, 0)
					for k := range u.Query() {
						keys = append(keys, k)
					}
					line += " loc=" + u.Scheme + "://" + u.Host + u.Path + "?[" + strings.Join(keys, ",") + "]"
				} else {
					line += " loc=" + loc
				}
			}
		}
		if status >= 400 {
			if snippet := summarizeErrorBody(rec.buf.String()); snippet != "" {
				line += " resp=" + snippet
			}
		}
		printConsoleAsync(line)
		logFile := filepath.Join(config.Dir(), "requests.log")
		appendRequestLog(logFile, line, requestLogMaxBytes)
	})
}

var (
	consoleLogOnce sync.Once
	consoleLogCh   chan string
)

func printConsoleAsync(line string) {
	consoleLogOnce.Do(func() {
		consoleLogCh = make(chan string, 256)
		go func() {
			for msg := range consoleLogCh {
				fmt.Println(msg)
			}
		}()
	})
	select {
	case consoleLogCh <- line:
	default:
		// Drop terminal output if stdout is stalled (e.g. Windows QuickEdit)
		// so HTTP handlers never block; requests.log is still written.
	}
}

func summarizeErrorBody(body string) string {
	if i := strings.Index(body, `"error"`); i >= 0 {
		end := i + 60
		if end > len(body) {
			end = len(body)
		}
		return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(body[i:end], "\r", " "), "\n", " "))
	}
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "<!doctype") || strings.HasPrefix(lower, "<html") {
		return ""
	}
	collapsed := strings.Join(strings.Fields(trimmed), " ")
	if len(collapsed) > 80 {
		collapsed = collapsed[:80]
	}
	return collapsed
}
