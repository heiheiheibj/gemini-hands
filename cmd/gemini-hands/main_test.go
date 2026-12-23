package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/luckfu/gemini-hands/internal/config"
	"github.com/luckfu/gemini-hands/internal/i18n"
	"github.com/luckfu/gemini-hands/internal/tunnel"
)

func TestLaunchBareDelegatesToServe(t *testing.T) {
	orig := serveRunner
	defer func() { serveRunner = orig }()
	called := false
	serveRunner = func(args []string) int {
		called = true
		if len(args) != 0 {
			t.Fatalf("bare launch should pass no args, got %#v", args)
		}
		return 7
	}
	if code := launchBare(); code != 7 || !called {
		t.Fatalf("launchBare code=%d called=%v, want 7/true", code, called)
	}
}

func TestExtraWorkspacesFromFlagsAndEnv(t *testing.T) {
	dir := t.TempDir()
	extra1 := t.TempDir()
	extra2 := t.TempDir()
	cfgExtra := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("HOME", dir)
	t.Setenv("GEMINI_HANDS_WORKSPACES", extra1+string(os.PathListSeparator)+extra2)
	cfg, code := resolve("", 0, 0)
	if code != 0 {
		t.Fatalf("resolve failed: %d", code)
	}
	if len(cfg.Workspaces) != 2 || cfg.Workspaces[0] != extra1 || cfg.Workspaces[1] != extra2 {
		t.Fatalf("env workspaces %#v, want [%s %s]", cfg.Workspaces, extra1, extra2)
	}
	rawCfg, err := json.Marshal(map[string]any{
		"connect":    "local",
		"workspace":  "~",
		"workspaces": []string{cfgExtra},
		"listenPort": 7676,
		"holdMs":     45000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.Path(), rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg2, code := resolve("", 0, 0)
	if code != 0 {
		t.Fatalf("resolve failed: %d", code)
	}
	if len(cfg2.Workspaces) != 2 || cfg2.Workspaces[0] != extra1 || cfg2.Workspaces[1] != extra2 {
		t.Fatalf("env should override config workspaces: %#v", cfg2.Workspaces)
	}
}

func TestServeTrayAndWatchdogOptIn(t *testing.T) {
	t.Setenv("GEMINI_HANDS_TRAY", "")
	t.Setenv("GEMINI_HANDS_FUNNEL_WATCHDOG", "")
	t.Setenv("GEMINI_HANDS_NO_TRAY", "")

	// Default: both off.
	var buf bytes.Buffer
	fs, fl := newServeFlagSet(&buf)
	if err := fs.Parse(nil); err != nil {
		t.Fatalf("parse empty args: %v", err)
	}
	if resolveTrayEnabled(*fl.tray) || resolveWatchdogEnabled(*fl.watchdog) {
		t.Fatalf("expected tray and watchdog off by default, got tray=%v watchdog=%v",
			resolveTrayEnabled(*fl.tray), resolveWatchdogEnabled(*fl.watchdog))
	}

	// --tray enables tray only; watchdog stays off.
	fs2, fl2 := newServeFlagSet(&buf)
	if err := fs2.Parse([]string{"--tray"}); err != nil {
		t.Fatalf("parse --tray: %v", err)
	}
	if !resolveTrayEnabled(*fl2.tray) || resolveWatchdogEnabled(*fl2.watchdog) {
		t.Fatalf("--tray should enable tray only, got tray=%v watchdog=%v",
			resolveTrayEnabled(*fl2.tray), resolveWatchdogEnabled(*fl2.watchdog))
	}

	// --watchdog enables watchdog only; tray stays off.
	fs3, fl3 := newServeFlagSet(&buf)
	if err := fs3.Parse([]string{"--watchdog"}); err != nil {
		t.Fatalf("parse --watchdog: %v", err)
	}
	if resolveTrayEnabled(*fl3.tray) || !resolveWatchdogEnabled(*fl3.watchdog) {
		t.Fatalf("--watchdog should enable watchdog only, got tray=%v watchdog=%v",
			resolveTrayEnabled(*fl3.tray), resolveWatchdogEnabled(*fl3.watchdog))
	}

	// Env vars enable independently.
	t.Setenv("GEMINI_HANDS_TRAY", "1")
	if !resolveTrayEnabled(false) || resolveWatchdogEnabled(false) {
		t.Fatalf("GEMINI_HANDS_TRAY=1 should enable tray only")
	}
	t.Setenv("GEMINI_HANDS_TRAY", "")
	t.Setenv("GEMINI_HANDS_FUNNEL_WATCHDOG", "1")
	if resolveTrayEnabled(false) || !resolveWatchdogEnabled(false) {
		t.Fatalf("GEMINI_HANDS_FUNNEL_WATCHDOG=1 should enable watchdog only")
	}
}

func TestDevNullIsNotATTY(t *testing.T) {
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeCharDevice == 0 {
		t.Fatal("/dev/null was not a character device; the old check would not have misfired")
	}
	if fileIsTerminal(file) {
		t.Fatal("/dev/null looked like a terminal")
	}
}

func TestStdioMCPConfigJSON(t *testing.T) {
	t.Setenv("GEMINI_HANDS_HOME", t.TempDir())

	raw := stdioMCPConfigJSON(stdioStartupOptions{
		Command:   "/usr/local/bin/gemini-hands",
		Workspace: "/work/demo",
	})
	var parsed map[string]map[string]map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("invalid stdio config JSON: %v\n%s", err, raw)
	}
	entry := parsed["mcpServers"]["gemini-hands"]
	if entry["command"] != "/usr/local/bin/gemini-hands" {
		t.Fatalf("unexpected command: %#v", entry)
	}
	args, _ := entry["args"].([]any)
	if len(args) != 3 || args[0] != "stdio" || args[1] != "--workspace" || args[2] != "/work/demo" {
		t.Fatalf("unexpected default args: %#v", args)
	}

	rawCustom := stdioMCPConfigJSON(stdioStartupOptions{
		Command:        "",
		Workspace:      "/work/demo",
		HoldMs:         12000,
		DisableAudit:   true,
		DisableSandbox: true,
	})
	var custom map[string]map[string]map[string]any
	if err := json.Unmarshal([]byte(rawCustom), &custom); err != nil {
		t.Fatalf("invalid custom stdio config JSON: %v\n%s", err, rawCustom)
	}
	customEntry := custom["mcpServers"]["gemini-hands"]
	if customEntry["command"] != "gemini-hands" {
		t.Fatalf("expected fallback command name, got %#v", customEntry["command"])
	}
	customArgsText := rawCustom
	for _, flag := range []string{"--hold-ms", "12000", "--no-audit-log", "--no-sandbox"} {
		if !strings.Contains(customArgsText, flag) {
			t.Fatalf("expected flag %q in %s", flag, customArgsText)
		}
	}

	roRaw := stdioMCPConfigJSON(stdioStartupOptions{
		Command:   "gemini-hands",
		Workspace: "/work/demo",
		SandboxRO: []string{"/opt/cfg", "/home/me/.npmrc"},
	})
	for _, want := range []string{"--sandbox-ro", "/opt/cfg", "/home/me/.npmrc"} {
		if !strings.Contains(roRaw, want) {
			t.Fatalf("expected %q in %s", want, roRaw)
		}
	}
	if strings.Contains(stdioMCPConfigJSON(stdioStartupOptions{
		Command:        "gemini-hands",
		Workspace:      "/work/demo",
		DisableSandbox: true,
		SandboxRO:      []string{"/opt/cfg"},
	}), "--sandbox-ro") {
		t.Fatalf("--sandbox-ro should be omitted when --no-sandbox is set")
	}

	summary := formatStdioStartup(stdioStartupOptions{
		Command:     "gemini-hands",
		Workspace:   "/work/demo",
		AuditPath:   "/tmp/audit.jsonl",
		SandboxMode: "seatbelt",
		SandboxRO:   []string{"/opt/cfg"},
	})
	for _, want := range []string{"Workspace: /work/demo", "Sandbox:   seatbelt", "Sandbox RO: /opt/cfg", "Audit log: /tmp/audit.jsonl", `"mcpServers"`, `"gemini-hands"`, "--audit-log"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("missing %q in stdio startup summary:\n%s", want, summary)
		}
	}

	t.Setenv("GEMINI_HANDS_SANDBOX_RO", strings.Join([]string{"/env/one", "/env/two"}, string(os.PathListSeparator)))
	mergedRO := resolveSandboxRO([]string{"/flag/one"})
	if len(mergedRO) != 3 || mergedRO[0] != "/env/one" || mergedRO[1] != "/env/two" || mergedRO[2] != "/flag/one" {
		t.Fatalf("unexpected resolveSandboxRO: %#v", mergedRO)
	}
}

func TestHTTPMCPConfigJSON(t *testing.T) {
	raw := httpMCPConfigJSON("http://127.0.0.1:7676/mcp")
	var parsed map[string]map[string]map[string]string
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("invalid http config JSON: %v\n%s", err, raw)
	}
	if parsed["mcpServers"]["gemini-hands"]["url"] != "http://127.0.0.1:7676/mcp" {
		t.Fatalf("unexpected http config: %#v", parsed)
	}
	summary := formatHTTPStartupConfig("/work/demo", "none", "", "https://example.ts.net/mcp")
	for _, want := range []string{"Workspace: /work/demo", "Sandbox:   none", "Audit log: disabled", "https://example.ts.net/mcp", `"mcpServers"`} {
		if !strings.Contains(summary, want) {
			t.Fatalf("missing %q in http startup summary:\n%s", want, summary)
		}
	}
}

func TestHelpOutputsAreComplete(t *testing.T) {
	for _, lang := range []string{"en", "zh"} {
		help := i18n.TLang(lang, "cli.help", nil)
		for _, want := range []string{"stdio", "--workspace", "GEMINI_HANDS_NO_SANDBOX", "mcpServers", "17", "code_outline", "session_memory", "manage_plan"} {
			if !strings.Contains(help, want) {
				t.Fatalf("cli.help (%s) missing %q:\n%s", lang, want, help)
			}
		}
	}

	var stdioBuf bytes.Buffer
	stdioFS, _ := newStdioFlagSet(&stdioBuf)
	if err := stdioFS.Parse([]string{"-h"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected flag.ErrHelp for stdio -h, got %v", err)
	}
	stdioOut := stdioBuf.String()
	for _, want := range []string{"Usage: gemini-hands stdio", "GEMINI_HANDS_NO_SANDBOX", "mcpServers"} {
		if !strings.Contains(stdioOut, want) {
			t.Fatalf("stdio -h missing %q:\n%s", want, stdioOut)
		}
	}

	var serveBuf bytes.Buffer
	serveFS, _ := newServeFlagSet(&serveBuf)
	serveFS.VisitAll(func(f *flag.Flag) {
		if strings.TrimSpace(f.Usage) == "" {
			t.Fatalf("serve flag -%s has empty usage", f.Name)
		}
	})
	if err := serveFS.Parse([]string{"-h"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected flag.ErrHelp for serve -h, got %v", err)
	}
	if !strings.Contains(serveBuf.String(), "Usage: gemini-hands serve") {
		t.Fatalf("serve -h missing usage:\n%s", serveBuf.String())
	}

	var helpBuf bytes.Buffer
	if code := runHelp([]string{"stdio"}, &helpBuf); code != 0 || !strings.Contains(helpBuf.String(), "Usage: gemini-hands stdio") {
		t.Fatalf("runHelp stdio failed: code=%d out=%s", code, helpBuf.String())
	}
	helpBuf.Reset()
	if code := runHelp([]string{"serve"}, &helpBuf); code != 0 || !strings.Contains(helpBuf.String(), "Usage: gemini-hands serve") {
		t.Fatalf("runHelp serve failed: code=%d out=%s", code, helpBuf.String())
	}
}

func TestHTTPMCPConfigWithBearerJSON(t *testing.T) {
	raw := httpMCPConfigWithBearerJSON("https://mcp.example.com/mcp", "gh_secret_123")
	var parsed map[string]map[string]map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, raw)
	}
	entry := parsed["mcpServers"]["gemini-hands"]
	if entry["url"] != "https://mcp.example.com/mcp" {
		t.Fatalf("unexpected url: %#v", entry)
	}
	headers, _ := entry["headers"].(map[string]any)
	if headers["Authorization"] != "Bearer gh_secret_123" {
		t.Fatalf("unexpected headers: %#v", headers)
	}
}

func TestInitAndConfigSetCloudflareSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")
	t.Setenv("HOME", home)

	tok := base64.StdEncoding.EncodeToString([]byte(`{"a":"acc-init","t":"tun-init-id","s":"raw-cf-secret-xyz"}`))

	origStdout := os.Stdout
	r1, w1, _ := os.Pipe()
	os.Stdout = w1
	code := runInit([]string{
		"--connect", "cloudflare",
		"--cf-token", tok,
		"--cf-protocol", "http2",
		"--cf-proxy", "http://alice:proxySecret99@127.0.0.1:7890",
		"--bearer-token", "auto",
	})
	_ = w1.Close()
	os.Stdout = origStdout
	out1, _ := io.ReadAll(r1)
	_ = r1.Close()
	if code != 0 {
		t.Fatalf("init with cf flags failed: code=%d out=%s", code, string(out1))
	}

	cfg, err := config.Load()
	if err != nil || cfg.Connect != "cloudflare" {
		t.Fatalf("expected cloudflare config, got %+v err=%v", cfg, err)
	}
	settings, err := tunnel.LoadCloudflareSettings()
	if err != nil {
		t.Fatalf("LoadCloudflareSettings failed: %v", err)
	}
	if settings.TunnelID != "tun-init-id" || settings.Protocol != "http2" || !strings.HasPrefix(settings.BearerToken, "gh_") {
		t.Fatalf("unexpected saved settings: %+v", settings)
	}

	// `config show` must not leak raw CF token, proxy password, or bearer token.
	r2, w2, _ := os.Pipe()
	os.Stdout = w2
	showCode := runConfig([]string{"show"})
	_ = w2.Close()
	os.Stdout = origStdout
	showOutBytes, _ := io.ReadAll(r2)
	_ = r2.Close()
	showOut := string(showOutBytes)
	if showCode != 0 {
		t.Fatalf("config show failed: %d", showCode)
	}
	if !strings.Contains(showOut, "tun-init-id") || !strings.Contains(showOut, "http2") {
		t.Fatalf("config show missing expected CF summary:\n%s", showOut)
	}
	for _, secret := range []string{tok, settings.BearerToken, "proxySecret99"} {
		if strings.Contains(showOut, secret) {
			t.Fatalf("config show leaked secret %q:\n%s", secret, showOut)
		}
	}

	// `config set cf-token=` clears token back to quick tunnel while preserving protocol.
	if c := runConfigSet([]string{"cf-token=", "cf-proxy=", "bearer-token="}); c != 0 {
		t.Fatalf("config set clear failed: %d", c)
	}
	cleared, err := tunnel.LoadCloudflareSettings()
	if err != nil {
		t.Fatalf("expected protocol to keep settings file: %v", err)
	}
	if cleared.Token != "" || cleared.Proxy != "" || cleared.BearerToken != "" || cleared.Protocol != "http2" {
		t.Fatalf("unexpected settings after clearing: %+v", cleared)
	}
}

func TestPrintPublicEndpointBanner(t *testing.T) {
	var buf bytes.Buffer
	printPublicEndpointBanner(&buf, "cloudflare", "https://abc-xyz.trycloudflare.com", "127.0.0.1", 7676, tunnel.CloudflareSettings{
		Protocol: "http2",
		Proxy:    "http://user:pw@127.0.0.1:7890",
	})
	out := buf.String()
	for _, want := range []string{
		"Public Domain:   abc-xyz.trycloudflare.com",
		"Public Origin:   https://abc-xyz.trycloudflare.com",
		"Public MCP URL:  https://abc-xyz.trycloudflare.com/mcp",
		"Web Console:     https://abc-xyz.trycloudflare.com/web",
		"CF Protocol:     http2",
		"user:***@127.0.0.1:7890",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("banner missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, ":pw@") {
		t.Fatalf("banner leaked proxy password:\n%s", out)
	}
}

func TestYoloFlagsAndStartupFormatting(t *testing.T) {
	t.Setenv("GEMINI_HANDS_HOME", t.TempDir())

	var stdioBuf bytes.Buffer
	stdioFS, stdioFl := newStdioFlagSet(&stdioBuf)
	if err := stdioFS.Parse([]string{"--yolo", "--workspace", "/work/demo"}); err != nil {
		t.Fatalf("stdio --yolo parse: %v", err)
	}
	if !*stdioFl.yolo {
		t.Fatal("expected stdio --yolo flag to be true")
	}

	var serveBuf bytes.Buffer
	serveFS, serveFl := newServeFlagSet(&serveBuf)
	if err := serveFS.Parse([]string{"--yolo", "--port", "8080"}); err != nil {
		t.Fatalf("serve --yolo parse: %v", err)
	}
	if !*serveFl.yolo {
		t.Fatal("expected serve --yolo flag to be true")
	}

	yoloConfig := stdioMCPConfigJSON(stdioStartupOptions{
		Command:   "gemini-hands",
		Workspace: "/work/demo",
		Yolo:      true,
	})
	if !strings.Contains(yoloConfig, `"--yolo"`) {
		t.Fatalf("expected --yolo in stdio MCP config JSON:\n%s", yoloConfig)
	}
	stdioSummary := formatStdioStartup(stdioStartupOptions{
		Command:     "gemini-hands",
		Workspace:   "/work/demo",
		SandboxMode: "seatbelt",
		Yolo:        true,
	})
	if !strings.Contains(stdioSummary, "Mode:      yolo (confirmations disabled)") {
		t.Fatalf("missing YOLO mode line in stdio summary:\n%s", stdioSummary)
	}
	httpSummary := formatHTTPStartup("/work/demo", "none", "", "https://example.ts.net/mcp", true, false)
	if !strings.Contains(httpSummary, "Mode:      yolo (confirmations disabled)") {
		t.Fatalf("missing YOLO mode line in http summary:\n%s", httpSummary)
	}
	httpBearerSummary := formatHTTPStartupFull("/work/demo", "none", "", "https://example.ts.net/mcp", "gh_secret_123", true, false)
	if !strings.Contains(httpBearerSummary, "Mode:      yolo (confirmations disabled)") || !strings.Contains(httpBearerSummary, "Bearer gh_secret_123") {
		t.Fatalf("unexpected http bearer YOLO summary:\n%s", httpBearerSummary)
	}

	var helpBuf bytes.Buffer
	stdioHelpFS, _ := newStdioFlagSet(&helpBuf)
	_ = stdioHelpFS.Parse([]string{"-h"})
	if !strings.Contains(helpBuf.String(), "GEMINI_HANDS_YOLO=1") {
		t.Fatalf("stdio -h missing GEMINI_HANDS_YOLO=1:\n%s", helpBuf.String())
	}
	for _, lang := range []string{"en", "zh"} {
		if !strings.Contains(i18n.TLang(lang, "cli.help", nil), "GEMINI_HANDS_YOLO=1") {
			t.Fatalf("cli.help (%s) missing GEMINI_HANDS_YOLO=1", lang)
		}
	}

	var hideBuf bytes.Buffer
	hideFS, hideFl := newStdioFlagSet(&hideBuf)
	if err := hideFS.Parse([]string{"--sandbox-hide-secrets", "--workspace", "/work/demo"}); err != nil {
		t.Fatalf("stdio --sandbox-hide-secrets parse: %v", err)
	}
	if !*hideFl.hideSecrets {
		t.Fatal("expected stdio --sandbox-hide-secrets flag to be true")
	}
	var serveHideBuf bytes.Buffer
	serveFS, serveHideFl := newServeFlagSet(&serveHideBuf)
	if err := serveFS.Parse([]string{"--sandbox-hide-secrets"}); err != nil {
		t.Fatalf("serve --sandbox-hide-secrets parse: %v", err)
	}
	if !*serveHideFl.hideSecrets {
		t.Fatal("expected serve --sandbox-hide-secrets flag to be true")
	}
	hideConfig := stdioMCPConfigJSON(stdioStartupOptions{
		Command:     "gemini-hands",
		Workspace:   "/work/demo",
		HideSecrets: true,
		SandboxMode: "bwrap",
	})
	if !strings.Contains(hideConfig, `"--sandbox-hide-secrets"`) {
		t.Fatalf("expected --sandbox-hide-secrets in stdio MCP config JSON:\n%s", hideConfig)
	}
	if strings.Contains(stdioMCPConfigJSON(stdioStartupOptions{
		Command:        "gemini-hands",
		Workspace:      "/work/demo",
		HideSecrets:    true,
		DisableSandbox: true,
	}), "--sandbox-hide-secrets") {
		t.Fatal("--sandbox-hide-secrets should be omitted when --no-sandbox is set")
	}
	hideSummary := formatStdioStartup(stdioStartupOptions{
		Command:     "gemini-hands",
		Workspace:   "/work/demo",
		SandboxMode: "bwrap",
		HideSecrets: true,
	})
	if !strings.Contains(hideSummary, "Secrets:   hidden") {
		t.Fatalf("missing secrets line in stdio summary:\n%s", hideSummary)
	}
	offSummary := formatHTTPStartup("/work/demo", "none", "", "https://example.ts.net/mcp", false, true)
	if !strings.Contains(offSummary, "Secrets:   requested, not applied") {
		t.Fatalf("missing inactive secrets line:\n%s", offSummary)
	}
	hideBuf.Reset()
	helpFS, _ := newStdioFlagSet(&hideBuf)
	_ = helpFS.Parse([]string{"-h"})
	if !strings.Contains(hideBuf.String(), "sandbox-hide-secrets") || !strings.Contains(hideBuf.String(), "GEMINI_HANDS_SANDBOX_HIDE_SECRETS=1") {
		t.Fatalf("stdio -h missing secret-hiding flag or env:\n%s", hideBuf.String())
	}
	serveHideBuf.Reset()
	serveHelp, _ := newServeFlagSet(&serveHideBuf)
	_ = serveHelp.Parse([]string{"-h"})
	if !strings.Contains(serveHideBuf.String(), "sandbox-hide-secrets") || !strings.Contains(serveHideBuf.String(), "GEMINI_HANDS_SANDBOX_HIDE_SECRETS=1") {
		t.Fatalf("serve -h missing secret-hiding flag:\n%s", serveHideBuf.String())
	}
	for _, lang := range []string{"en", "zh"} {
		help := i18n.TLang(lang, "cli.help", nil)
		if !strings.Contains(help, "GEMINI_HANDS_SANDBOX_HIDE_SECRETS=1") {
			t.Fatalf("cli.help (%s) missing GEMINI_HANDS_SANDBOX_HIDE_SECRETS=1", lang)
		}
	}
}
