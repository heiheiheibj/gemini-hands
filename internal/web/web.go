package web

import (
	"crypto/rand"
	"encoding/base64"
	"html"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/luckfu/gemini-hands/internal/auth"
	"github.com/luckfu/gemini-hands/internal/diag"
	"github.com/luckfu/gemini-hands/internal/i18n"
	"github.com/luckfu/gemini-hands/internal/runtime"
	"github.com/luckfu/gemini-hands/internal/upgrade"
)

const (
	cookieName    = "gemini_hands_web"
	sessionTTL    = 12 * time.Hour
	maxSessions   = 64
	maxFailures   = 10
	failureWindow = time.Minute
	maxTracked    = 256
	maxFormBytes  = 64 * 1024
)

func setWebSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
}

// Gate protects the audit, status, and configuration pages with the owner password.
type Gate struct {
	mu       sync.Mutex
	owner    string
	rt       *runtime.Runtime
	sessions map[string]time.Time
	failures map[string][]time.Time
	secure   bool

	console      ConsoleOptions
	diagRunMu    sync.Mutex
	diagMu       sync.Mutex
	diagCached   *diag.Report
	diagAt       time.Time
	updateRunMu  sync.Mutex
	updateMu     sync.Mutex
	updateCached *upgrade.ReleaseInfo
	updateErr    string
	updateAt     time.Time
}

// NewGate returns a gate. secure sets the Secure cookie attribute.
func NewGate(owner string, rt *runtime.Runtime, secure bool) *Gate {
	return &Gate{owner: owner, rt: rt, sessions: map[string]time.Time{}, failures: map[string][]time.Time{}, secure: secure}
}

// ConfigureConsole attaches live server metadata and callbacks for /web/status and /web/config.
func (g *Gate) ConfigureConsole(opt ConsoleOptions) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.console = opt
}

// Routes mounts /web, /web/status, /web/config, /web/stop, and the icon files.
func (g *Gate) Routes(mux *http.ServeMux) {
	mux.HandleFunc("/web/login", g.login)
	mux.HandleFunc("/web", g.page)
	mux.HandleFunc("/web/", g.page)
	mux.HandleFunc("/web/approve", g.decide(true))
	mux.HandleFunc("/web/deny", g.decide(false))
	mux.HandleFunc("/web/kill", g.kill)
	mux.HandleFunc("/web/status", g.statusPage)
	mux.HandleFunc("/web/status/run-diag", g.runDiag)
	mux.HandleFunc("/web/status/check-update", g.checkUpdate)
	mux.HandleFunc("/web/config", g.configPage)
	mux.HandleFunc("/web/config/save", g.configSave)
	mux.HandleFunc("/web/stop", g.stopServer)
	mux.HandleFunc("/web/restart", g.restartServer)
	png := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(iconPNG())
	}
	svg := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = w.Write([]byte(strings.TrimSpace(iconSVG)))
	}
	mux.HandleFunc("/icon.png", png)
	mux.HandleFunc("/favicon.png", png)
	mux.HandleFunc("/favicon.ico", png)
	mux.HandleFunc("/icon.svg", svg)
}

func safeNext(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.HasPrefix(raw, "/web") || strings.HasPrefix(raw, "//") || strings.Contains(raw, "\\") || strings.ContainsAny(raw, "\r\n") {
		return "/web"
	}
	return raw
}

func redirectToLogin(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.URL.Path)
	if next == "/web" {
		http.Redirect(w, r, "/web/login", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/web/login?next="+url.QueryEscape(next), http.StatusSeeOther)
}

// csrfOK validates browser-supplied CSRF headers on mutating POST endpoints.
func (g *Gate) csrfOK(r *http.Request) bool {
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" {
		if sfs != "same-origin" && sfs != "none" {
			return false
		}
	}
	hostAllowed := func(candidate string) bool {
		if candidate == "" {
			return false
		}
		if strings.EqualFold(candidate, r.Host) {
			return true
		}
		if pub := strings.TrimSpace(g.consoleSnapshot().PublicBaseURL); pub != "" {
			if pu, err := url.Parse(pub); err == nil && pu.Host != "" && strings.EqualFold(candidate, pu.Host) {
				return true
			}
		}
		if fwd := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); fwd != "" {
			host := r.RemoteAddr
			if i := strings.LastIndex(host, ":"); i >= 0 {
				host = host[:i]
			}
			host = strings.Trim(host, "[]")
			if host == "127.0.0.1" || host == "::1" {
				if strings.EqualFold(candidate, fwd) {
					return true
				}
			}
		}
		return false
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !hostAllowed(u.Host) {
			return false
		}
		return true
	}
	if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || !hostAllowed(u.Host) {
			return false
		}
	}
	return true
}

func isDestructiveApproval(reason, command string) bool {
	upper := strings.ToUpper(reason + " " + command)
	for _, kw := range []string{"REBOOT", "SHUTDOWN", "POWEROFF", "FORMAT", "DISKPART", "RM -RF", "DEL /F", "RD /S", "DESTRUCTIVE"} {
		if strings.Contains(upper, kw) {
			return true
		}
	}
	return false
}

func (g *Gate) login(w http.ResponseWriter, r *http.Request) {
	setWebSecurityHeaders(w)
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	next := safeNext(r.URL.Query().Get("next"))
	message := ""
	status := http.StatusOK
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
		key := clientKey(r)
		if g.throttled(key) {
			message = "Too many failed login attempts. Try again in a minute."
			status = http.StatusTooManyRequests
		} else if err := r.ParseForm(); err == nil && auth.Match(r.FormValue("owner_token"), g.owner) {
			if formNext := strings.TrimSpace(r.FormValue("next")); formNext != "" {
				next = safeNext(formNext)
			}
			g.clear(key)
			token := g.issue()
			http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, HttpOnly: true, Secure: g.secure, SameSite: http.SameSiteStrictMode, Path: "/web"})
			http.Redirect(w, r, next, http.StatusSeeOther)
			return
		} else {
			if formNext := strings.TrimSpace(r.FormValue("next")); formNext != "" {
				next = safeNext(formNext)
			}
			g.fail(key)
			message = i18n.T("web.bad_password", nil)
			status = http.StatusUnauthorized
		}
	}
	extra := ""
	if message != "" {
		extra = "<p style='color:#b00'>" + html.EscapeString(message) + "</p>"
	}
	hiddenNext := ""
	if next != "/web" {
		hiddenNext = "<input type=\"hidden\" name=\"next\" value=\"" + html.EscapeString(next) + "\">"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><title>Gemini Hands</title><main><h1>Gemini Hands</h1>" + extra +
		"<p>" + html.EscapeString(i18n.T("web.hint", nil)) + " <code>gemini-hands password</code></p>" +
		"<form method=\"post\">" + hiddenNext + "<label>" + html.EscapeString(i18n.T("web.password", nil)) +
		" <input name=\"owner_token\" type=\"password\" autofocus required></label><button>" +
		html.EscapeString(i18n.T("web.enter", nil)) + "</button></form></main>"))
}

func (g *Gate) page(w http.ResponseWriter, r *http.Request) {
	setWebSecurityHeaders(w)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !g.allow(r) {
		http.Redirect(w, r, "/web/login", http.StatusSeeOther)
		return
	}
	var rows strings.Builder
	activity := g.rt.Activity()
	for i := len(activity) - 1; i >= 0; i-- {
		call := activity[i]
		mark := i18n.T("web.ok", nil)
		if call.IsError {
			mark = i18n.T("web.error", nil)
		}
		sid := shortID(call.SessionID, 12)
		rows.WriteString("<tr><td>" + html.EscapeString(call.At) + "</td><td>" + html.EscapeString(sid) + "</td><td>" +
			html.EscapeString(call.Tool) + "</td><td><pre>" + html.EscapeString(call.Args) + "</pre></td><td>" +
			html.EscapeString(mark) + "</td><td><pre>" + html.EscapeString(call.Output) + "</pre></td></tr>")
	}
	if rows.Len() == 0 {
		rows.WriteString("<tr><td colspan=6>" + html.EscapeString(i18n.T("web.empty", nil)) + "</td></tr>")
	}
	var approvals strings.Builder
	for _, item := range g.rt.PendingApprovals() {
		sid := shortID(item.SessionID, 12)
		destructive := isDestructiveApproval(item.Reason, item.Command)
		boxStyle := "margin:8px 0;padding:10px;border:1px solid #d99;background:#fff8f8;border-radius:4px"
		badge := ""
		if destructive {
			boxStyle = "margin:8px 0;padding:10px;border:2px solid #c00;background:#fff0f0;border-radius:4px"
			badge = " <span style='color:#c00;font-weight:bold'>[高危/破坏性操作]</span>"
		}
		rememberOpt := ""
		if prefix := runtime.SafeApprovalPrefix(item.Command); prefix != "" {
			rememberOpt = " <label style='margin-left:6px;font-size:12px;color:#333'><input type='checkbox' name='remember_prefix' value='1'> 本会话记住前缀 <code>" + html.EscapeString(prefix) + "</code></label>"
		}
		approvals.WriteString("<div style='" + boxStyle + "'><strong>" + html.EscapeString(item.ID) + "</strong> (" + html.EscapeString(sid) + ")" + badge +
			"<div style='margin:4px 0;color:#600'><strong>原因/上下文:</strong> " + html.EscapeString(item.Reason) + "</div>" +
			"<pre style='margin:6px 0;padding:6px;background:#fff;border:1px solid #eee'>" + html.EscapeString(item.Command) + "</pre>" +
			"<form method='post' action='/web/approve' style='display:inline;margin-right:8px'><input type='hidden' name='approval_id' value='" + html.EscapeString(item.ID) +
			"'><button>" + html.EscapeString(i18n.T("web.approve", nil)) + "</button>" + rememberOpt + "</form>" +
			"<form method='post' action='/web/deny' style='display:inline'><input type='hidden' name='approval_id' value='" + html.EscapeString(item.ID) +
			"'><button>" + html.EscapeString(i18n.T("web.deny", nil)) + "</button></form></div>")
	}
	noticeBanner := ""
	switch r.URL.Query().Get("notice") {
	case "approved":
		noticeBanner = "<div style='margin:10px 0;padding:8px 12px;border:1px solid #2e7d32;background:#edf7ed;color:#1b5e20;border-radius:4px'>已批准命令 <code>" + html.EscapeString(r.URL.Query().Get("id")) + "</code>。</div>"
	case "denied":
		noticeBanner = "<div style='margin:10px 0;padding:8px 12px;border:1px solid #c62828;background:#ffebee;color:#b71c1c;border-radius:4px'>已拒绝命令 <code>" + html.EscapeString(r.URL.Query().Get("id")) + "</code>。</div>"
	}
	pending := "<p>" + html.EscapeString(i18n.T("web.no_approvals", nil)) + "</p>"
	if approvals.Len() > 0 {
		pending = "<h2>" + html.EscapeString(i18n.T("web.approvals", nil)) + "</h2>" + approvals.String()
	}
	var kills strings.Builder
	for _, task := range g.rt.RunningTasks() {
		kills.WriteString("<form method='post' action='/web/kill'><input type='hidden' name='task_id' value='" + html.EscapeString(task.ID) +
			"'><button>" + html.EscapeString(i18n.T("web.stop", map[string]any{"task": task.ID})) + "</button> " + html.EscapeString(task.Command) + "</form>")
	}
	running := "<p>" + html.EscapeString(i18n.T("web.idle", nil)) + "</p>"
	if kills.Len() > 0 {
		running = kills.String()
	}
	var plansHTML strings.Builder
	for _, plan := range g.rt.ActivePlans() {
		sid := shortID(plan.SessionID, 12)
		plansHTML.WriteString("<div style='margin:8px 0;padding:8px;border:1px solid #cdd;background:#f8fbfc'><strong>" +
			html.EscapeString(sid) + "</strong>")
		if plan.Goal != "" {
			plansHTML.WriteString(" — " + html.EscapeString(plan.Goal))
		}
		plansHTML.WriteString(" <small>(" + html.EscapeString(plan.UpdatedAt) + ")</small>")
		if len(plan.Steps) > 0 {
			plansHTML.WriteString("<ol style='margin:6px 0 4px 20px'>")
			for _, step := range plan.Steps {
				plansHTML.WriteString("<li><code>[" + html.EscapeString(step.Status) + "]</code> " + html.EscapeString(step.Title))
				if step.Note != "" {
					plansHTML.WriteString(" — <small>" + html.EscapeString(step.Note) + "</small>")
				}
				plansHTML.WriteString("</li>")
			}
			plansHTML.WriteString("</ol>")
		}
		if len(plan.Findings) > 0 {
			plansHTML.WriteString("<div style='margin-top:4px'><em>" + html.EscapeString(i18n.T("web.findings", nil)) + ":</em><ul style='margin:2px 0 0 20px'>")
			for _, f := range plan.Findings {
				plansHTML.WriteString("<li>" + html.EscapeString(f) + "</li>")
			}
			plansHTML.WriteString("</ul></div>")
		}
		plansHTML.WriteString("</div>")
	}
	plansSection := ""
	if plansHTML.Len() > 0 {
		plansSection = "<h2>" + html.EscapeString(i18n.T("web.plans", nil)) + "</h2>" + plansHTML.String()
	}
	var memHTML strings.Builder
	for _, ms := range g.rt.ActiveMemorySummaries() {
		sid := shortID(ms.SessionID, 12)
		memHTML.WriteString("<li><strong>" + html.EscapeString(sid) + "</strong>: " +
			html.EscapeString(i18n.T("web.memory_summary", map[string]any{"keys": ms.Keys, "bytes": ms.TotalBytes, "at": ms.UpdatedAt})) + "</li>")
	}
	memSection := ""
	if memHTML.Len() > 0 {
		memSection = "<h2>" + html.EscapeString(i18n.T("web.memory", nil)) + "</h2><ul style='margin:4px 0 12px 20px'>" + memHTML.String() + "</ul>"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><title>Gemini Hands</title>" +
		"<style>body{font:14px sans-serif;margin:24px}table{border-collapse:collapse;width:100%}" +
		"td,th{border-bottom:1px solid #ddd;text-align:left;vertical-align:top;padding:6px}" +
		"pre{white-space:pre-wrap;margin:0;word-break:break-word}</style>" +
		g.navHTML("/web") +
		"<h1>" + html.EscapeString(i18n.T("web.title", nil)) + "</h1>" + noticeBanner + pending + running + plansSection + memSection +
		"<table><tr><th>" + html.EscapeString(i18n.T("web.time", nil)) + "</th><th>" + html.EscapeString(i18n.T("web.session", nil)) +
		"</th><th>" + html.EscapeString(i18n.T("web.tool", nil)) + "</th><th>" + html.EscapeString(i18n.T("web.args", nil)) +
		"</th><th>" + html.EscapeString(i18n.T("web.result", nil)) + "</th><th>" + html.EscapeString(i18n.T("web.output", nil)) +
		"</th></tr>" + rows.String() + "</table>"))
}

func (g *Gate) decide(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setWebSecurityHeaders(w)
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !g.allow(r) {
			redirectToLogin(w, r)
			return
		}
		if !g.csrfOK(r) {
			http.Error(w, "forbidden: cross-origin request", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
		_ = r.ParseForm()
		id := r.FormValue("approval_id")
		remember := approve && r.FormValue("remember_prefix") == "1"
		g.rt.DecideApprovalWithRemember(id, approve, remember)
		notice := "denied"
		if approve {
			notice = "approved"
		}
		http.Redirect(w, r, "/web?notice="+notice+"&id="+url.QueryEscape(id), http.StatusSeeOther)
	}
}

func (g *Gate) kill(w http.ResponseWriter, r *http.Request) {
	setWebSecurityHeaders(w)
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !g.allow(r) {
		redirectToLogin(w, r)
		return
	}
	if !g.csrfOK(r) {
		http.Error(w, "forbidden: cross-origin request", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	_ = r.ParseForm()
	id := r.FormValue("task_id")
	runtime.KillByID(g.rt, id)
	http.Redirect(w, r, "/web", http.StatusSeeOther)
}

func (g *Gate) allow(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	exp, ok := g.sessions[c.Value]
	if !ok || exp.Before(time.Now()) {
		delete(g.sessions, c.Value)
		return false
	}
	return true
}

func (g *Gate) issue() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	for key, exp := range g.sessions {
		if exp.Before(now) {
			delete(g.sessions, key)
		}
	}
	for len(g.sessions) >= maxSessions {
		for key := range g.sessions {
			delete(g.sessions, key)
			break
		}
	}
	buf := make([]byte, 24)
	_, _ = rand.Read(buf)
	token := base64.RawURLEncoding.EncodeToString(buf)
	g.sessions[token] = now.Add(sessionTTL)
	return token
}

func (g *Gate) throttled(key string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneFailures(key)
	return len(g.failures[key]) >= maxFailures
}

func (g *Gate) fail(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneFailures(key)
	g.failures[key] = append(g.failures[key], time.Now())
}

func (g *Gate) clear(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.failures, key)
}

func (g *Gate) pruneFailures(key string) {
	cutoff := time.Now().Add(-failureWindow)
	var kept []time.Time
	for _, stamp := range g.failures[key] {
		if stamp.After(cutoff) {
			kept = append(kept, stamp)
		}
	}
	if len(kept) == 0 {
		delete(g.failures, key)
	} else {
		g.failures[key] = kept
	}
	for len(g.failures) > maxTracked {
		for k := range g.failures {
			delete(g.failures, k)
			break
		}
	}
}

func shortID(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}

func clientKey(r *http.Request) string {
	host := r.RemoteAddr
	if i := strings.LastIndex(host, ":"); i >= 0 {
		host = host[:i]
	}
	host = strings.Trim(host, "[]")
	if host == "127.0.0.1" || host == "::1" || host == "testclient" {
		if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
			return cf
		}
		if fwd := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); fwd != "" {
			parts := strings.Split(fwd, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	if host == "" {
		return "unknown"
	}
	return host
}
