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
	"time"

	"github.com/luckfu/gemini-hands/internal/config"
)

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

// withRequestLog logs one line per HTTP request for remote mode, to stdout and
// to ~/.gemini-hands/requests.log. Secrets (tokens, passwords, codes) are never
// logged; only the auth scheme, status, and OAuth error codes are included.
func withRequestLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		cap := &statusCapture{ResponseWriter: w}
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
		if r.Method == http.MethodPost && (r.URL.Path == "/token" || r.URL.Path == "/register" || r.URL.Path == "/oauth/approve") {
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
		next.ServeHTTP(cap, r)
		status := cap.status
		if status == 0 {
			status = http.StatusOK
		}
		line := fmt.Sprintf("[HTTP] %s %s %s -> %d (%s) auth=%s%s",
			start.Format("15:04:05.000"), r.Method, r.URL.Path, status,
			time.Since(start).Round(time.Microsecond), authFlag, extra)
		if status >= 300 && status < 400 {
			if loc := cap.Header().Get("Location"); loc != "" {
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
			body := cap.buf.String()
			if i := strings.Index(body, `"error"`); i >= 0 {
				end := i + 60
				if end > len(body) {
					end = len(body)
				}
				line += " resp=" + strings.ReplaceAll(body[i:end], "\n", " ")
			}
		}
		fmt.Println(line)
		logFile := filepath.Join(config.Dir(), "requests.log")
		if f, err := os.OpenFile(logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.WriteString(line + "\n")
			_ = f.Close()
		}
	})
}
