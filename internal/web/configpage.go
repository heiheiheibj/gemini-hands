package web

import (
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/luckfu/gemini-hands/internal/config"
)

type configFormValues struct {
	Connect       string
	ListenPort    string
	PublicBaseURL string
	Language      string
	HoldMs        string
	Workspace     string
	Workspaces    string
}

func formValuesFromConfig(cfg config.Config) configFormValues {
	return configFormValues{
		Connect:       cfg.Connect,
		ListenPort:    strconv.Itoa(cfg.ListenPort),
		PublicBaseURL: cfg.PublicBaseURL,
		Language:      cfg.Language,
		HoldMs:        strconv.Itoa(cfg.HoldMs),
		Workspace:     cfg.Workspace,
		Workspaces:    strings.Join(cfg.Workspaces, "\n"),
	}
}

func (g *Gate) runningConfig() config.Config {
	opt := g.consoleSnapshot()
	port := opt.ListenPort
	if port == 0 {
		port = config.DefaultPort
	}
	hold := opt.HoldMs
	if hold == 0 {
		hold = config.DefaultHold
	}
	lang := opt.Language
	if lang == "" {
		lang = "en"
	}
	return config.Config{
		Connect:       opt.Connect,
		ListenHost:    opt.ListenHost,
		ListenPort:    port,
		PublicBaseURL: opt.PublicBaseURL,
		HoldMs:        hold,
		Workspace:     opt.Workspace,
		Workspaces:    append([]string(nil), opt.Workspaces...),
		Language:      lang,
	}
}

func (g *Gate) configDiffersFromDisk() bool {
	saved, err := config.Load()
	if err != nil {
		return false
	}
	running := g.runningConfig()
	if running.Workspace == "" {
		return false
	}
	return len(configDiffLines(running, saved)) > 0
}

func configDiffLines(running, saved config.Config) []string {
	var diffs []string
	if running.Connect != saved.Connect {
		diffs = append(diffs, fmt.Sprintf("连接模式：%s → %s", running.Connect, saved.Connect))
	}
	if running.ListenPort != saved.ListenPort {
		diffs = append(diffs, fmt.Sprintf("监听端口：%d → %d", running.ListenPort, saved.ListenPort))
	}
	if running.PublicBaseURL != saved.PublicBaseURL {
		// tailscale / cloudflare auto-populate PublicBaseURL at runtime when
		// config.json leaves publicBaseUrl empty; do not flag that as drift.
		autoPopulated := saved.PublicBaseURL == "" && (saved.Connect == "tailscale" || saved.Connect == "cloudflare") && running.Connect == saved.Connect
		if !autoPopulated {
			diffs = append(diffs, fmt.Sprintf("公网地址：%s → %s", running.PublicBaseURL, saved.PublicBaseURL))
		}
	}
	if running.Language != saved.Language {
		diffs = append(diffs, fmt.Sprintf("语言：%s → %s", running.Language, saved.Language))
	}
	if running.HoldMs != saved.HoldMs {
		diffs = append(diffs, fmt.Sprintf("holdMs：%d → %d", running.HoldMs, saved.HoldMs))
	}
	if !strings.EqualFold(running.Workspace, saved.Workspace) {
		diffs = append(diffs, fmt.Sprintf("主目录：%s → %s", running.Workspace, saved.Workspace))
	}
	if !sameStringSliceFold(running.Workspaces, saved.Workspaces) {
		diffs = append(diffs, fmt.Sprintf("额外目录：%v → %v", running.Workspaces, saved.Workspaces))
	}
	return diffs
}

func sameStringSliceFold(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(a[i], b[i]) {
			return false
		}
	}
	return true
}

func splitWorkspacesInput(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	})
	var out []string
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func (g *Gate) configPage(w http.ResponseWriter, r *http.Request) {
	setWebSecurityHeaders(w)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !g.allow(r) {
		redirectToLogin(w, r)
		return
	}
	cfg, err := config.Load()
	if err != nil {
		cfg = g.runningConfig()
	}
	g.renderConfigPage(w, http.StatusOK, formValuesFromConfig(cfg), nil, "")
}

func (g *Gate) configSave(w http.ResponseWriter, r *http.Request) {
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
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form body", http.StatusBadRequest)
		return
	}

	vals := configFormValues{
		Connect:       strings.TrimSpace(r.FormValue("connect")),
		ListenPort:    strings.TrimSpace(r.FormValue("listenPort")),
		PublicBaseURL: strings.TrimSpace(r.FormValue("publicBaseUrl")),
		Language:      strings.TrimSpace(r.FormValue("language")),
		HoldMs:        strings.TrimSpace(r.FormValue("holdMs")),
		Workspace:     strings.TrimSpace(r.FormValue("workspace")),
		Workspaces:    r.FormValue("workspaces"),
	}

	fieldErrs := map[string]string{}
	port, err := strconv.Atoi(vals.ListenPort)
	if err != nil || port < 1 || port > 65535 {
		fieldErrs["listenPort"] = "监听端口必须是 1 到 65535 之间的整数"
	}
	hold, err := strconv.Atoi(vals.HoldMs)
	if err != nil || hold < 500 || hold > 55000 {
		fieldErrs["holdMs"] = "holdMs 必须是 500 到 55000 之间的整数"
	}
	if vals.Workspace != "" {
		if _, err := config.ExpandWorkspace(vals.Workspace); err != nil {
			fieldErrs["workspace"] = err.Error()
		}
	}
	wsList := splitWorkspacesInput(vals.Workspaces)
	for _, item := range wsList {
		if _, err := config.ExpandWorkspace(item); err != nil {
			fieldErrs["workspaces"] = fmt.Sprintf("目录 %q 无效：%s", item, err.Error())
			break
		}
	}

	if len(fieldErrs) > 0 {
		g.renderConfigPage(w, http.StatusBadRequest, vals, fieldErrs, "")
		return
	}

	// Preserve unexposed fields (e.g. ListenHost) from existing config.json.
	base, loadErr := config.Load()
	if loadErr != nil {
		base = g.runningConfig()
	}
	var pub any
	if vals.Connect != "local" && vals.PublicBaseURL != "" {
		pub = vals.PublicBaseURL
	}
	updates := map[string]any{
		"connect":       vals.Connect,
		"listenPort":    port,
		"publicBaseUrl": pub,
		"language":      vals.Language,
		"holdMs":        hold,
		"workspace":     vals.Workspace,
		"workspaces":    wsList,
	}
	next, err := config.ApplyUpdates(base, updates)
	if err != nil {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "connect"):
			fieldErrs["connect"] = msg
		case strings.Contains(msg, "publicBaseUrl") || strings.Contains(msg, "https"):
			fieldErrs["publicBaseUrl"] = msg
		case strings.Contains(msg, "language"):
			fieldErrs["language"] = msg
		case strings.Contains(msg, "workspace"):
			fieldErrs["workspace"] = msg
		default:
			fieldErrs["_form"] = msg
		}
		g.renderConfigPage(w, http.StatusBadRequest, vals, fieldErrs, "")
		return
	}

	if _, err := config.Write(next); err != nil {
		fieldErrs["_form"] = "写入配置文件失败：" + err.Error()
		g.renderConfigPage(w, http.StatusInternalServerError, vals, fieldErrs, "")
		return
	}
	g.renderConfigPage(w, http.StatusOK, formValuesFromConfig(next), nil, "已保存，重启服务后生效。")
}

func (g *Gate) renderConfigPage(w http.ResponseWriter, status int, vals configFormValues, fieldErrs map[string]string, notice string) {
	errHTML := func(key string) string {
		if msg := fieldErrs[key]; msg != "" {
			return "<div style='color:#c62828;font-size:12px;margin-top:4px'>" + html.EscapeString(msg) + "</div>"
		}
		return ""
	}
	optTag := func(current, val, label string) string {
		sel := ""
		if current == val {
			sel = " selected"
		}
		return "<option value='" + html.EscapeString(val) + "'" + sel + ">" + html.EscapeString(label) + "</option>"
	}

	banner := ""
	if notice != "" {
		banner = "<div style='margin:10px 0;padding:10px 12px;border:1px solid #2e7d32;background:#edf7ed;color:#1b5e20;border-radius:4px'>" + html.EscapeString(notice) + "</div>"
	}
	if formErr := fieldErrs["_form"]; formErr != "" {
		banner += "<div style='margin:10px 0;padding:10px 12px;border:1px solid #c62828;background:#ffebee;color:#b71c1c;border-radius:4px'>" + html.EscapeString(formErr) + "</div>"
	}

	diffHTML := ""
	if saved, err := config.Load(); err == nil {
		running := g.runningConfig()
		if running.Workspace != "" {
			if diffs := configDiffLines(running, saved); len(diffs) > 0 {
				var b strings.Builder
				b.WriteString("<div style='margin:12px 0;padding:10px 12px;border:1px solid #ffca2c;background:#fff8e1;color:#664d03;border-radius:4px'>")
				b.WriteString("<strong>已保存配置与当前运行配置存在差异（需重启生效）：</strong><ul style='margin:6px 0 0 18px'>")
				for _, d := range diffs {
					b.WriteString("<li>" + html.EscapeString(d) + "</li>")
				}
				b.WriteString("</ul></div>")
				diffHTML = b.String()
			}
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><title>Gemini Hands - 配置</title>" +
		"<style>body{font:14px sans-serif;margin:24px;max-width:860px}.row{margin:12px 0}" +
		"label{display:block;font-weight:bold;margin-bottom:4px}input,select,textarea{width:100%;max-width:560px;padding:6px 8px;box-sizing:border-box}" +
		"button{padding:7px 16px;cursor:pointer}</style>" +
		g.navHTML("/web/config") +
		"<h1>可视化配置</h1>" +
		banner + diffHTML +
		"<form method='post' action='/web/config/save'>" +
		"<div class='row'><label>连接模式 (connect)</label><select name='connect'>" +
		optTag(vals.Connect, "local", "local (仅本机)") +
		optTag(vals.Connect, "tailscale", "tailscale (Tailscale Funnel)") +
		optTag(vals.Connect, "cloudflare", "cloudflare (Cloudflare Tunnel)") +
		optTag(vals.Connect, "public", "public (公网反向代理)") +
		"</select>" + errHTML("connect") + "</div>" +
		"<div class='row'><label>监听端口 (listenPort)</label><input name='listenPort' value='" + html.EscapeString(vals.ListenPort) + "'>" + errHTML("listenPort") + "</div>" +
		"<div class='row'><label>公网地址 (publicBaseUrl，local 模式留空)</label><input name='publicBaseUrl' value='" + html.EscapeString(vals.PublicBaseURL) + "' placeholder='https://your-host.ts.net'>" + errHTML("publicBaseUrl") + "</div>" +
		"<div class='row'><label>界面语言 (language)</label><select name='language'>" +
		optTag(vals.Language, "zh", "zh (中文)") +
		optTag(vals.Language, "en", "en (English)") +
		"</select>" + errHTML("language") + "</div>" +
		"<div class='row'><label>命令等待毫秒 (holdMs，500–55000)</label><input name='holdMs' value='" + html.EscapeString(vals.HoldMs) + "'>" + errHTML("holdMs") + "</div>" +
		"<div class='row'><label>主工作目录 (workspace)</label><input name='workspace' value='" + html.EscapeString(vals.Workspace) + "'>" + errHTML("workspace") + "</div>" +
		"<div class='row'><label>额外工作目录 (workspaces，逗号或换行分隔)</label><textarea name='workspaces' rows='4' placeholder='D:\\project-a\nD:\\project-b'>" + html.EscapeString(vals.Workspaces) + "</textarea>" + errHTML("workspaces") + "</div>" +
		"<p style='color:#666;font-size:12px'>敏感项（如 Cloudflare Tunnel Token）不在网页编辑，请使用 CLI：<code>gemini-hands config set cf-token=...</code></p>" +
		"<button type='submit'>保存配置</button></form>" +
		"<hr style='margin:24px 0;border:none;border-top:1px solid #ddd'>" +
		"<section><h2>服务控制</h2>" +
		"<p style='color:#555'>保存配置不会热更新正在运行的实例。点击「重启服务」可自动优雅退出并重新拉起以应用新配置。</p>" +
		"<div style='display:flex;gap:12px;align-items:center'>" +
		"<form method='post' action='/web/restart' style='margin:0'><button type='submit' style='background:#1565c0;color:#fff;border:none;border-radius:4px'>重启服务</button></form>" +
		"<form method='post' action='/web/stop' style='margin:0'><button type='submit' style='background:#c62828;color:#fff;border:none;border-radius:4px'>停止服务</button></form>" +
		"</div></section>"))
}

func (g *Gate) restartServer(w http.ResponseWriter, r *http.Request) {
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
	opt := g.consoleSnapshot()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><meta http-equiv='refresh' content='3;url=/web/status'><title>Gemini Hands - 正在重启</title>" +
		"<main style='font:14px sans-serif;margin:24px'><h1>服务正在重启</h1>" +
		"<p>正在优雅关闭旧监听并重新拉起新实例，3 秒后将自动跳转回 <a href='/web/status'>运行状态页</a>。</p></main>"))
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	if opt.OnRestart != nil {
		time.AfterFunc(100*time.Millisecond, opt.OnRestart)
	} else if opt.OnStop != nil {
		time.AfterFunc(100*time.Millisecond, opt.OnStop)
	}
}

func (g *Gate) stopServer(w http.ResponseWriter, r *http.Request) {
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
	opt := g.consoleSnapshot()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><title>Gemini Hands - 正在停止</title>" +
		"<main style='font:14px sans-serif;margin:24px'><h1>服务正在优雅停止</h1>" +
		"<p>正在关闭监听、释放隧道并清理实例状态（http.json）。稍后请重新启动 <code>gemini-hands</code>。</p></main>"))
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	if opt.OnStop != nil {
		time.AfterFunc(100*time.Millisecond, opt.OnStop)
	}
}
