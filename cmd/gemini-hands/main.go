package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/term"

	"github.com/luckfu/gemini-hands/internal/auth"
	"github.com/luckfu/gemini-hands/internal/codemode"
	"github.com/luckfu/gemini-hands/internal/config"
	"github.com/luckfu/gemini-hands/internal/doctor"
	"github.com/luckfu/gemini-hands/internal/i18n"
	"github.com/luckfu/gemini-hands/internal/instance"
	"github.com/luckfu/gemini-hands/internal/runtime"
	"github.com/luckfu/gemini-hands/internal/server"
	"github.com/luckfu/gemini-hands/internal/serverlog"
	"github.com/luckfu/gemini-hands/internal/setup"
	"github.com/luckfu/gemini-hands/internal/tray"
	"github.com/luckfu/gemini-hands/internal/tui"
	"github.com/luckfu/gemini-hands/internal/tunnel"
	"github.com/luckfu/gemini-hands/internal/upgrade"
	"github.com/luckfu/gemini-hands/internal/version"
	"github.com/luckfu/gemini-hands/internal/web"
)

var serveRunner = runServe

func launchBare() int { return serveRunner(nil) }

func main() {
	defer func() {
		if r := recover(); r != nil {
			serverlog.LogPanic(r)
			panic(r)
		}
	}()
	if codemode.IsWorker(os.Args[1:]) {
		codemode.RunWorker()
		return
	}
	upgrade.CleanupOldBinary()
	i18n.Activate()
	if len(os.Args) < 2 {
		os.Exit(launchBare())
	}
	switch os.Args[1] {
	case "stdio":
		os.Exit(runStdio(os.Args[2:]))
	case "serve":
		os.Exit(runServe(os.Args[2:]))
	case "setup":
		os.Exit(runTUI(true, false, resolveAuditLog("", false)))
	case "init":
		os.Exit(runInit(os.Args[2:]))
	case "doctor", "status":
		os.Exit(runDoctor(os.Args[2:], os.Stdout, os.Stderr))
	case "logs":
		os.Exit(runLogs(os.Args[2:], os.Stdout, os.Stderr))
	case "diag-bundle":
		os.Exit(runDiagBundle(os.Args[2:], os.Stdout, os.Stderr))
	case "upgrade":
		os.Exit(runUpgrade(os.Args[2:], os.Stdout, os.Stderr))
	case "password":
		os.Exit(runPassword())
	case "url":
		os.Exit(runURL())
	case "stop":
		os.Exit(runStop())
	case "config":
		os.Exit(runConfig(os.Args[2:]))
	case "version", "--version", "-version":
		fmt.Printf("gemini-hands %s\n", version.Display())
	case "help", "--help", "-h":
		os.Exit(runHelp(os.Args[2:], os.Stdout))
	default:
		fmt.Println(i18n.T("cli.help", nil))
		os.Exit(2)
	}
}

func runHelp(args []string, out io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "stdio":
			fs, _ := newStdioFlagSet(out)
			fs.Usage()
			return 0
		case "serve":
			fs, _ := newServeFlagSet(out)
			fs.Usage()
			return 0
		case "init":
			_ = runInitWithOutput([]string{"-h"}, out)
			return 0
		case "config":
			fmt.Fprintln(out, "Usage: gemini-hands config [show|path|set <key=value ...>]")
			fmt.Fprintln(out, "Examples:")
			fmt.Fprintln(out, "  gemini-hands config show")
			fmt.Fprintln(out, "  gemini-hands config path")
			fmt.Fprintln(out, "  gemini-hands config set workspace=~/project language=zh")
			fmt.Fprintln(out, "  gemini-hands config set cf-token=<CF_TUNNEL_TOKEN> cf-protocol=http2 bearer-token=auto")
			return 0
		case "doctor", "status":
			fmt.Fprintln(out, "Usage: gemini-hands doctor [--net]")
			fmt.Fprintln(out, "  --net  Run live network path diagnostics (direct / system proxy / env proxy) and inbound activity check")
			return 0
		case "logs":
			fmt.Fprintln(out, "Usage: gemini-hands logs [--tail N] [--errors] [--tool-errors] [--since 10m] [--follow]")
			fmt.Fprintln(out, "  --tail N        Number of recent lines to display (default 30)")
			fmt.Fprintln(out, "  --errors        Show only 4xx/5xx HTTP error lines")
			fmt.Fprintln(out, "  --tool-errors   Show failed MCP tool calls from audit.jsonl")
			fmt.Fprintln(out, "  --since 10m     Only show entries newer than duration")
			fmt.Fprintln(out, "  --follow        Follow new log lines (500ms polling)")
			return 0
		case "diag-bundle":
			fmt.Fprintln(out, "Usage: gemini-hands diag-bundle [--out path] [--no-net]")
			fmt.Fprintln(out, "  Export a redacted diagnostics bundle (doctor, config, server.log, requests.log, audit errors)")
			return 0
		case "upgrade":
			fmt.Fprintln(out, "Usage: gemini-hands upgrade [--check] [--repo owner/name] [--force]")
			fmt.Fprintln(out, "  Check GitHub Releases and download/replace the local binary with SHA-256 verification")
			return 0
		}
	}
	fmt.Fprintln(out, i18n.T("cli.help", nil))
	return 0
}

func runDoctor(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(errOut)
	netCheck := fs.Bool("net", false, "Run live network path diagnostics (direct / system proxy / env proxy)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	code, text := doctor.ReportWithOptions(*netCheck)
	fmt.Fprintln(out, text)
	return code
}

func usage(out *os.File) { fmt.Fprintln(out, i18n.T("cli.help", nil)) }

func isTTY() bool {
	return fileIsTerminal(os.Stdin)
}

// fileIsTerminal matches Python sys.stdin.isatty. /dev/null is a character
// device, so a ModeCharDevice check would treat it as a terminal and the
// setup UI would then fail.
func fileIsTerminal(f *os.File) bool {
	return f != nil && term.IsTerminal(int(f.Fd()))
}

func runTUI(edit, startIfSaved bool, auditPath string) int {
	var existing *config.Config
	if cfg, err := config.Load(); err == nil {
		existing = &cfg
		i18n.ApplyConfig(cfg.Language)
	}
	result, err := tui.Run(existing, edit, os.Stdin, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if result == nil {
		return 0
	}
	i18n.ApplyConfig(result.Config.Language)
	fmt.Println(i18n.T("cli.written", map[string]any{"path": result.Path}))
	fmt.Println(strings.Join(setup.ClientLines(result.Config), "\n"))
	fmt.Println(i18n.T("cli.password_label", map[string]any{"token": result.Token}))
	if result.Start || startIfSaved {
		return serveConfig(result.Config, auditPath, false, false, false, resolveSandboxRO(nil), serveTunnelOpts{})
	}
	return 0
}

func runInit(args []string) int {
	return runInitWithOutput(args, os.Stderr)
}

func runInitWithOutput(args []string, out io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(out)
	connect := fs.String("connect", "", "Connection mode: local, tailscale, cloudflare, or public")
	public := fs.String("public-url", "", "Public https origin (required for public mode)")
	port := fs.Int("port", config.DefaultPort, "HTTP listen port")
	host := fs.String("listen-host", "", "HTTP listen address")
	workspace := fs.String("workspace", "~", "Workspace directory bound to this server")
	language := fs.String("language", "", "UI/CLI language: en or zh")
	cfToken := fs.String("cf-token", "", "Cloudflare Named Tunnel token (saved 0600 in cloudflare.json; omit for trycloudflare)")
	cfTokenStdin := fs.Bool("cf-token-stdin", false, "Read Cloudflare Named Tunnel token from stdin")
	cfProtocol := fs.String("cf-protocol", "", "Cloudflare transport protocol: auto, http2, or quic")
	cfProxy := fs.String("cf-proxy", "", "Outbound proxy URL for cloudflared (http/https/socks5)")
	bearerToken := fs.String("bearer-token", "", "Optional static Bearer token for remote MCP clients (or 'auto')")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *connect == "" {
		fmt.Fprintln(os.Stderr, "init requires --connect")
		return 2
	}
	rawCFToken := strings.TrimSpace(*cfToken)
	if rawCFToken == "" && *cfTokenStdin {
		data, readErr := io.ReadAll(os.Stdin)
		if readErr != nil {
			fmt.Fprintf(os.Stderr, "failed to read --cf-token-stdin: %v\n", readErr)
			return 1
		}
		rawCFToken = strings.TrimSpace(string(data))
	}
	cfg, err := setup.FromForm(*connect, fmt.Sprint(*port), *public, *workspace, *language, config.DefaultHold)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *host != "" {
		cfg.ListenHost = *host
	}
	var cfSettings *tunnel.CloudflareSettings
	var generatedBearer string
	if rawCFToken != "" || strings.TrimSpace(*cfProtocol) != "" || strings.TrimSpace(*cfProxy) != "" || strings.TrimSpace(*bearerToken) != "" {
		var existing tunnel.CloudflareSettings
		if loaded, loadErr := tunnel.LoadCloudflareSettings(); loadErr == nil {
			existing = loaded
		}
		if rawCFToken != "" {
			existing.Token = rawCFToken
		}
		if strings.TrimSpace(*cfProtocol) != "" {
			existing.Protocol = *cfProtocol
		}
		if strings.TrimSpace(*cfProxy) != "" {
			existing.Proxy = *cfProxy
		}
		if bTok := strings.TrimSpace(*bearerToken); bTok != "" {
			if strings.EqualFold(bTok, "auto") {
				gen, genErr := tunnel.GenerateBearerToken()
				if genErr != nil {
					fmt.Fprintln(os.Stderr, genErr)
					return 1
				}
				existing.BearerToken = gen
				generatedBearer = gen
			} else {
				existing.BearerToken = bTok
			}
		}
		cfSettings = &existing
	}
	if cfSettings != nil {
		if _, err := tunnel.SaveCloudflareSettings(*cfSettings); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		loaded, _ := tunnel.LoadCloudflareSettings()
		cfSettings = &loaded
	}
	path, err := config.Write(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	i18n.ApplyConfig(cfg.Language)
	token, created, err := auth.EnsureOwnerToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(i18n.T("cli.written", map[string]any{"path": path}))
	fmt.Println(strings.Join(setup.ClientLines(cfg), "\n"))
	if cfSettings != nil && !cfSettings.IsEmpty() {
		printCloudflareSettingsSummary(*cfSettings, generatedBearer)
	}
	fmt.Println(i18n.T("cli.password_label", map[string]any{"token": token}))
	if !created {
		fmt.Println(i18n.T("cli.password_reused", nil))
	}
	return 0
}

func runPassword() int {
	if cfg, err := config.Load(); err == nil {
		i18n.ApplyConfig(cfg.Language)
	}
	token, created, err := auth.EnsureOwnerToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if created {
		fmt.Println(i18n.T("cli.password_new", nil))
	}
	fmt.Println(token)
	if auth.CopyToClipboard(token) {
		fmt.Fprintln(os.Stderr, i18n.T("cli.password_copied", nil))
	} else {
		fmt.Fprintln(os.Stderr, i18n.T("cli.password_paste", nil))
	}
	return 0
}

func runURL() int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	i18n.ApplyConfig(cfg.Language)
	endpoint := config.ResolveEndpoint(cfg)
	urls := endpoint.MCPURLs
	if live := instance.Find(&cfg); live != nil && len(live.MCPURLs) > 0 {
		urls = live.MCPURLs
	}
	var public []string
	for _, url := range urls {
		if strings.HasPrefix(url, "https://") {
			public = append(public, url)
		}
	}
	if len(public) > 0 {
		fmt.Println(public[len(public)-1])
		return 0
	}
	if len(urls) > 0 {
		fmt.Println(urls[0])
	}
	if cfg.Connect != "local" {
		fmt.Fprintln(os.Stderr, i18n.T("cli.url_after_start", nil))
	}
	return 0
}

func runStop() int {
	var cfg *config.Config
	if loaded, err := config.Load(); err == nil {
		cfg = &loaded
		i18n.ApplyConfig(loaded.Language)
	}
	live := instance.Stop(cfg)
	if live == nil {
		fmt.Println(i18n.T("cli.not_running", nil))
		return 0
	}
	fmt.Println(i18n.T("cli.stopped", map[string]any{"pid": live.PID, "host": live.ListenHost, "port": live.ListenPort}))
	return 0
}

func runConfig(args []string) int {
	action := "show"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action = args[0]
		rest = args[1:]
	}
	switch action {
	case "path":
		fmt.Println(config.Path())
		return 0
	case "show", "":
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		i18n.ApplyConfig(cfg.Language)
		fmt.Println(i18n.T("cli.config_file", map[string]any{"path": config.Path()}))
		fmt.Println(strings.Join(setup.ClientLines(cfg), "\n"))
		fmt.Println(pretty(cfg))
		if cf, cfErr := tunnel.LoadCloudflareSettings(); cfErr == nil && !cf.IsEmpty() {
			fmt.Println()
			fmt.Printf("Cloudflare settings (%s):\n", tunnel.CloudflareSettingsPath())
			printCloudflareSettingsSummary(cf, "")
		}
		if live := instance.Find(&cfg); live != nil {
			fmt.Println()
			fmt.Println(instance.Format(*live))
		}
		return 0
	case "set":
		return runConfigSet(rest)
	default:
		fmt.Fprintln(os.Stderr, i18n.T("cli.config_usage", nil))
		return 1
	}
}

func runConfigSet(args []string) int {
	fs := flag.NewFlagSet("set", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	connect := fs.String("connect", "", "")
	public := fs.String("public-url", "", "")
	port := fs.Int("port", 0, "")
	host := fs.String("listen-host", "", "")
	workspace := fs.String("workspace", "", "")
	hold := fs.Int("hold-ms", 0, "")
	language := fs.String("language", "", "")
	cfToken := fs.String("cf-token", "", "")
	cfProtocol := fs.String("cf-protocol", "", "")
	cfProxy := fs.String("cf-proxy", "", "")
	bearerToken := fs.String("bearer-token", "", "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	restPairs, cfUpdates := splitCloudflareSetPairs(fs.Args())
	if flagWasSet(args, "--cf-token") {
		cfUpdates["cf-token"] = *cfToken
	}
	if flagWasSet(args, "--cf-protocol") {
		cfUpdates["cf-protocol"] = *cfProtocol
	}
	if flagWasSet(args, "--cf-proxy") {
		cfUpdates["cf-proxy"] = *cfProxy
	}
	if flagWasSet(args, "--bearer-token") {
		cfUpdates["bearer-token"] = *bearerToken
	}

	updates, err := config.ParseSetPairs(restPairs)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *connect != "" {
		updates["connect"] = *connect
	}
	if fs.Lookup("public-url") != nil && publicSet(args) {
		if *public == "" {
			updates["publicBaseUrl"] = nil
		} else {
			updates["publicBaseUrl"] = *public
		}
	}
	if *port != 0 {
		updates["listenPort"] = *port
	}
	if *workspace != "" {
		updates["workspace"] = *workspace
	}
	if publicSetHost(args) {
		if *host == "" {
			updates["listenHost"] = nil
		} else {
			updates["listenHost"] = *host
		}
	}
	if *hold != 0 {
		updates["holdMs"] = *hold
	}
	if *language != "" {
		updates["language"] = *language
	}
	if len(updates) == 0 && len(cfUpdates) == 0 {
		fmt.Fprintln(os.Stderr, i18n.T("cli.no_set_items", nil))
		return 1
	}

	if len(cfUpdates) > 0 {
		var settings tunnel.CloudflareSettings
		if loaded, loadErr := tunnel.LoadCloudflareSettings(); loadErr == nil {
			settings = loaded
		} else if !errors.Is(loadErr, tunnel.ErrSettingsNotFound) {
			fmt.Fprintln(os.Stderr, loadErr)
			return 1
		}
		var generatedBearer string
		if val, ok := cfUpdates["cf-token"]; ok {
			settings.Token = val
		}
		if val, ok := cfUpdates["cf-protocol"]; ok {
			settings.Protocol = val
		}
		if val, ok := cfUpdates["cf-proxy"]; ok {
			settings.Proxy = val
		}
		if val, ok := cfUpdates["bearer-token"]; ok {
			trimmed := strings.TrimSpace(val)
			if strings.EqualFold(trimmed, "auto") {
				gen, genErr := tunnel.GenerateBearerToken()
				if genErr != nil {
					fmt.Fprintln(os.Stderr, genErr)
					return 1
				}
				settings.BearerToken = gen
				generatedBearer = gen
			} else {
				settings.BearerToken = trimmed
			}
		}
		cfPath, saveErr := tunnel.SaveCloudflareSettings(settings)
		if saveErr != nil {
			fmt.Fprintln(os.Stderr, saveErr)
			return 1
		}
		if settings.IsEmpty() {
			fmt.Printf("Cleared Cloudflare settings (%s)\n", cfPath)
		} else {
			loaded, _ := tunnel.LoadCloudflareSettings()
			fmt.Printf("Wrote %s (mode 0600)\n", cfPath)
			printCloudflareSettingsSummary(loaded, generatedBearer)
		}
	}

	if len(updates) == 0 {
		return 0
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	next, err := config.ApplyUpdates(cfg, updates)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	path, err := config.Write(next)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	i18n.ApplyConfig(next.Language)
	fmt.Println(i18n.T("cli.written", map[string]any{"path": path}))
	fmt.Println(strings.Join(setup.ClientLines(next), "\n"))
	return 0
}

func flagWasSet(args []string, name string) bool {
	prefix := name + "="
	for _, arg := range args {
		if arg == name || strings.HasPrefix(arg, prefix) {
			return true
		}
	}
	return false
}

func splitCloudflareSetPairs(pairs []string) ([]string, map[string]string) {
	cfKeyMap := map[string]string{
		"cf-token": "cf-token", "cftoken": "cf-token", "cf_token": "cf-token",
		"cf-protocol": "cf-protocol", "cfprotocol": "cf-protocol", "cf_protocol": "cf-protocol", "protocol": "cf-protocol",
		"cf-proxy": "cf-proxy", "cfproxy": "cf-proxy", "cf_proxy": "cf-proxy", "proxy": "cf-proxy",
		"bearer-token": "bearer-token", "bearertoken": "bearer-token", "bearer_token": "bearer-token",
	}
	cfUpdates := map[string]string{}
	if len(pairs) == 2 && !strings.Contains(pairs[0], "=") && !strings.Contains(pairs[1], "=") {
		if canon, ok := cfKeyMap[strings.ToLower(strings.TrimSpace(pairs[0]))]; ok {
			cfUpdates[canon] = strings.TrimSpace(pairs[1])
			return nil, cfUpdates
		}
	}
	var rest []string
	for _, item := range pairs {
		if k, v, hasEq := strings.Cut(item, "="); hasEq {
			if canon, ok := cfKeyMap[strings.ToLower(strings.TrimSpace(k))]; ok {
				cfUpdates[canon] = strings.TrimSpace(v)
				continue
			}
		}
		rest = append(rest, item)
	}
	return rest, cfUpdates
}

func printCloudflareSettingsSummary(s tunnel.CloudflareSettings, generatedBearer string) {
	if s.Token != "" {
		fmt.Printf("  CF Tunnel ID:    %s\n", s.TunnelID)
		fmt.Printf("  CF Tunnel Token: %s\n", tunnel.MaskSecret(s.Token))
	} else {
		fmt.Println("  CF Tunnel Mode:  trycloudflare (quick tunnel; set --cf-token for a fixed domain)")
	}
	if s.Protocol != "" {
		fmt.Printf("  CF Protocol:     %s\n", s.Protocol)
	}
	if s.Proxy != "" {
		fmt.Printf("  CF Proxy:        %s\n", tunnel.MaskProxyURL(s.Proxy))
	}
	if generatedBearer != "" {
		fmt.Printf("  Bearer Token:    %s (save this; masked in future output)\n", generatedBearer)
	} else if s.BearerToken != "" {
		fmt.Printf("  Bearer Token:    %s\n", tunnel.MaskSecret(s.BearerToken))
	}
}

func publicSet(args []string) bool {
	for _, arg := range args {
		if arg == "--public-url" || strings.HasPrefix(arg, "--public-url=") {
			return true
		}
	}
	return false
}

func publicSetHost(args []string) bool {
	for _, arg := range args {
		if arg == "--listen-host" || strings.HasPrefix(arg, "--listen-host=") {
			return true
		}
	}
	return false
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(val string) error {
	if trimmed := strings.TrimSpace(val); trimmed != "" {
		*s = append(*s, trimmed)
	}
	return nil
}

type stdioFlags struct {
	workspace      *string
	workspaceExtra stringSliceFlag
	hold           *int
	auditLog       *string
	noAuditLog     *bool
	noSandbox      *bool
	yolo           *bool
	hideSecrets    *bool
	sandboxRO      stringSliceFlag
}

func newStdioFlagSet(out io.Writer) (*flag.FlagSet, *stdioFlags) {
	fs := flag.NewFlagSet("stdio", flag.ContinueOnError)
	fs.SetOutput(out)
	fl := &stdioFlags{
		workspace:   fs.String("workspace", "", "Workspace directory bound to this stdio server (default from config.json or ~)"),
		hold:        fs.Int("hold-ms", 0, "Wait milliseconds before returning a background task id (default 45000)"),
		auditLog:    fs.String("audit-log", "", "JSONL audit log path, or off/none to disable (default ~/.gemini-hands/audit.jsonl)"),
		noAuditLog:  fs.Bool("no-audit-log", false, "Disable JSONL audit logging"),
		noSandbox:   fs.Bool("no-sandbox", false, "Disable OS sandbox (macOS Seatbelt / Linux bwrap) for run_command"),
		yolo:        fs.Bool("yolo", false, "Disable MCP tool confirmation prompts and command approval guards (keeps OS sandbox and workspace limits)"),
		hideSecrets: fs.Bool("sandbox-hide-secrets", false, "Opt-in (off by default; or GEMINI_HANDS_SANDBOX_HIDE_SECRETS=1). While Seatbelt or bubblewrap is active, hide the real home from run_command (the workspace, safe SSH config/known_hosts, and --sandbox-ro stay available; a workspace that is the home is not hidden) and drop secret-like env names (SECRET, TOKEN, PASSWORD, API_KEY, ACCESS_KEY, and similar; keeps PATH, HOME, and SSH_AUTH_SOCK). No effect on Windows or when the sandbox is off"),
	}
	fs.Var(&fl.sandboxRO, "sandbox-ro", "Extra host path allowed read-only inside the sandbox (repeatable)")
	fs.Var(&fl.workspaceExtra, "workspace-extra", "Additional workspace directory with full read/write access (repeatable; also GEMINI_HANDS_WORKSPACES)")
	fs.Usage = func() {
		fmt.Fprintln(out, "Usage: gemini-hands stdio [flags]")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Start the MCP server over stdin/stdout for Gemini Desktop or local MCP clients.")
		fmt.Fprintln(out, "Each server process binds a single workspace, exposes its AGENTS.md / CLAUDE.md and")
		fmt.Fprintln(out, ".agents/skills in MCP instructions, and isolates run_command with OS sandboxing")
		fmt.Fprintln(out, "(macOS Seatbelt or Linux bwrap with virtual $HOME and /tmp; degrades safely if nested/unavailable).")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Flags:")
		fs.PrintDefaults()
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Environment variables:")
		fmt.Fprintln(out, "  GEMINI_HANDS_HOME             Override config & default audit directory (~/.gemini-hands)")
		fmt.Fprintln(out, "  GEMINI_HANDS_AUDIT_LOG        Override audit log path, or off/none to disable")
		fmt.Fprintln(out, "  GEMINI_HANDS_NO_SANDBOX=1     Disable OS sandbox; use static Confirm guard")
		fmt.Fprintln(out, "  GEMINI_HANDS_YOLO=1           Enable YOLO mode (disable confirmations; keeps OS sandbox and workspace limits)")
		fmt.Fprintln(out, "  GEMINI_HANDS_SANDBOX_RO       Extra read-only host paths for sandbox (OS path-list separated)")
		fmt.Fprintln(out, "  GEMINI_HANDS_SANDBOX_HIDE_SECRETS=1")
		fmt.Fprintln(out, "                                Opt-in. While the OS sandbox is active, hide the real home")
		fmt.Fprintln(out, "                                (workspace, safe ~/.ssh/config and known_hosts, and --sandbox-ro")
		fmt.Fprintln(out, "                                stay available; a workspace that is the home is not hidden) and")
		fmt.Fprintln(out, "                                drop secret-like environment variables. A name matches when,")
		fmt.Fprintln(out, "                                ignoring case, an underscore-separated segment is or ends with")
		fmt.Fprintln(out, "                                SECRET, TOKEN, PASSWORD, PASSWD, APIKEY, or CREDENTIAL, or is")
		fmt.Fprintln(out, "                                exactly PASS or PWD (PWD and OLDPWD are kept), or two segments")
		fmt.Fprintln(out, "                                form API_KEY, ACCESS_KEY, or PRIVATE_KEY. PATH, HOME, USER, and")
		fmt.Fprintln(out, "                                SSH_AUTH_SOCK are kept. No effect on Windows or if the sandbox is off")
		fmt.Fprintln(out, "  GEMINI_HANDS_NO_LOGIN_PATH=1  Skip probing macOS/Unix login shell PATH")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Example mcpServers entry:")
		fmt.Fprintln(out, stdioMCPConfigJSON(stdioStartupOptions{
			Command:   "gemini-hands",
			Workspace: "/abs/path/to/project",
		}))
	}
	return fs, fl
}

type serveFlags struct {
	workspace      *string
	workspaceExtra stringSliceFlag
	hold           *int
	port           *int
	host           *string
	stdio          *bool
	setupUI        *bool
	auditLog       *string
	noAuditLog     *bool
	noSandbox      *bool
	yolo           *bool
	hideSecrets    *bool
	sandboxRO      stringSliceFlag
	cfToken        *string
	protocol       *string
	proxy          *string
	bearerToken    *string
	tray           *bool
	watchdog       *bool
}

type serveTunnelOpts struct {
	CFToken        string
	Protocol       string
	ProxyURL       string
	BearerToken    string
	EnableTray     bool
	EnableWatchdog bool
}

func resolveTrayEnabled(flagVal bool) bool {
	return flagVal || strings.TrimSpace(os.Getenv("GEMINI_HANDS_TRAY")) == "1"
}

func resolveWatchdogEnabled(flagVal bool) bool {
	return flagVal || strings.TrimSpace(os.Getenv("GEMINI_HANDS_FUNNEL_WATCHDOG")) == "1"
}

func newServeFlagSet(out io.Writer) (*flag.FlagSet, *serveFlags) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(out)
	fl := &serveFlags{
		workspace:   fs.String("workspace", "", "Workspace directory bound to this server (default from config.json or ~)"),
		hold:        fs.Int("hold-ms", 0, "Wait milliseconds before returning a background task id (default 45000)"),
		port:        fs.Int("port", 0, "HTTP listen port (default 7676)"),
		host:        fs.String("listen-host", "", "HTTP listen host address (default from config.json)"),
		stdio:       fs.Bool("stdio", false, "Run MCP over stdin/stdout instead of HTTP (same as 'gemini-hands stdio')"),
		setupUI:     fs.Bool("setup", false, "Open interactive setup TUI before starting"),
		auditLog:    fs.String("audit-log", "", "JSONL audit log path, or off/none to disable (default ~/.gemini-hands/audit.jsonl)"),
		noAuditLog:  fs.Bool("no-audit-log", false, "Disable JSONL audit logging"),
		noSandbox:   fs.Bool("no-sandbox", false, "Disable OS sandbox (macOS Seatbelt / Linux bwrap) for run_command"),
		yolo:        fs.Bool("yolo", false, "Disable MCP tool confirmation prompts and command approval guards (keeps OS sandbox and workspace limits)"),
		hideSecrets: fs.Bool("sandbox-hide-secrets", false, "Opt-in (off by default; or GEMINI_HANDS_SANDBOX_HIDE_SECRETS=1). While Seatbelt or bubblewrap is active, hide the real home from run_command (the workspace, safe SSH config/known_hosts, and --sandbox-ro stay available; a workspace that is the home is not hidden) and drop secret-like env names (SECRET, TOKEN, PASSWORD, API_KEY, ACCESS_KEY, and similar; keeps PATH, HOME, and SSH_AUTH_SOCK). No effect on Windows or when the sandbox is off"),
		cfToken:     fs.String("cf-token", "", "Override Cloudflare Named Tunnel token (or env CLOUDFLARE_TUNNEL_TOKEN)"),
		protocol:    fs.String("protocol", "", "Cloudflare transport protocol: auto, http2, or quic (or env GEMINI_HANDS_TUNNEL_PROTOCOL)"),
		proxy:       fs.String("proxy", "", "Outbound proxy URL for cloudflared (or env GEMINI_HANDS_TUNNEL_PROXY / HTTPS_PROXY)"),
		bearerToken: fs.String("bearer-token", "", "Static Bearer token accepted on /mcp alongside OAuth (or env GEMINI_HANDS_BEARER_TOKEN)"),
		tray:        fs.Bool("tray", false, "Enable Windows system tray icon (default off; or env GEMINI_HANDS_TRAY=1)"),
		watchdog:    fs.Bool("watchdog", false, "Enable Tailscale Funnel health watchdog (default off; or env GEMINI_HANDS_FUNNEL_WATCHDOG=1)"),
	}
	fs.Var(&fl.sandboxRO, "sandbox-ro", "Extra host path allowed read-only inside the sandbox (repeatable)")
	fs.Var(&fl.workspaceExtra, "workspace-extra", "Additional workspace directory with full read/write access (repeatable; also GEMINI_HANDS_WORKSPACES)")
	fs.Usage = func() {
		fmt.Fprintln(out, "Usage: gemini-hands serve [flags]")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Start the MCP HTTP server from ~/.gemini-hands/config.json (or pass --stdio).")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Flags:")
		fs.PrintDefaults()
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Examples:")
		fmt.Fprintln(out, "  gemini-hands serve --workspace /abs/path/to/project --port 7676")
		fmt.Fprintln(out, "  gemini-hands serve --stdio --workspace /abs/path/to/project")
	}
	return fs, fl
}

func runStdio(args []string) int {
	fs, fl := newStdioFlagSet(os.Stderr)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	cfg, code := resolve(*fl.workspace, *fl.hold, 0)
	if code != 0 {
		return code
	}
	if len(fl.workspaceExtra) > 0 {
		cfg.Workspaces = expandWorkspaceList(fl.workspaceExtra)
	}
	auditPath := resolveAuditLog(*fl.auditLog, *fl.noAuditLog)
	return serveStdio(cfg, auditPath, *fl.noSandbox, *fl.yolo, *fl.hideSecrets, resolveSandboxRO(fl.sandboxRO))
}

func runServe(args []string) int {
	fs, fl := newServeFlagSet(os.Stderr)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	auditPath := resolveAuditLog(*fl.auditLog, *fl.noAuditLog)
	sandboxRO := resolveSandboxRO(fl.sandboxRO)
	if *fl.stdio {
		cfg, code := resolve(*fl.workspace, *fl.hold, 0)
		if code != 0 {
			return code
		}
		if len(fl.workspaceExtra) > 0 {
			cfg.Workspaces = expandWorkspaceList(fl.workspaceExtra)
		}
		return serveStdio(cfg, auditPath, *fl.noSandbox, *fl.yolo, *fl.hideSecrets, sandboxRO)
	}
	if *fl.setupUI {
		return runTUI(true, true, auditPath)
	}
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNotFound) {
		if !isTTY() {
			fmt.Fprintln(os.Stderr, i18n.T("err.no_config", map[string]any{"path": config.Path()}))
			return 1
		}
		return runTUI(false, true, auditPath)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *fl.workspace != "" {
		expanded, err := config.ExpandWorkspace(*fl.workspace)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		cfg.Workspace = expanded
	}
	if len(fl.workspaceExtra) > 0 {
		cfg.Workspaces = expandWorkspaceList(fl.workspaceExtra)
	}
	if *fl.hold != 0 {
		cfg.HoldMs = *fl.hold
	}
	if *fl.port != 0 {
		cfg.ListenPort = *fl.port
	}
	if *fl.host != "" {
		cfg.ListenHost = *fl.host
	}
	return serveConfig(cfg, auditPath, *fl.noSandbox, *fl.yolo, *fl.hideSecrets, sandboxRO, serveTunnelOpts{
		CFToken:        *fl.cfToken,
		Protocol:       *fl.protocol,
		ProxyURL:       *fl.proxy,
		BearerToken:    *fl.bearerToken,
		EnableTray:     *fl.tray,
		EnableWatchdog: *fl.watchdog,
	})
}

func serveConfig(cfg config.Config, auditPath string, disableSandbox, yolo, hideSecrets bool, sandboxRO []string, tunnelOpts serveTunnelOpts) int {
	i18n.ApplyConfig(cfg.Language)
	if live, recoveredPID := instance.FindOrRecover(&cfg); live != nil {
		fmt.Println(instance.Format(*live))
		printPassword()
		return 0
	} else if recoveredPID != 0 {
		fmt.Fprintf(os.Stderr, "检测到无响应的残留进程 pid %d（/healthz 不通），已自动清理并重新启动。\n", recoveredPID)
	}
	var effectiveCF tunnel.CloudflareSettings
	if cfg.Connect == "cloudflare" {
		var cfErr error
		effectiveCF, cfErr = tunnel.ResolveCloudflareEffective(tunnel.PrepareOptions{
			CFToken:  tunnelOpts.CFToken,
			Protocol: tunnelOpts.Protocol,
			ProxyURL: tunnelOpts.ProxyURL,
		})
		if cfErr != nil {
			fmt.Fprintln(os.Stderr, cfErr)
			fmt.Fprintln(os.Stderr, "下一步：运行 `gemini-hands doctor --net` 诊断网络路径")
			return 1
		}
		if effectiveCF.Token != "" {
			fmt.Println(i18n.T("cli.opening_named_tunnel", nil))
		} else if tunnel.NeedsAutoTunnel(cfg) {
			fmt.Println(i18n.T("cli.opening_tunnel", nil))
		}
	} else if tunnel.NeedsFunnel(cfg) {
		fmt.Println(i18n.T("cli.opening_funnel", nil))
	}
	next, handle, err := tunnel.PrepareWithOptions(cfg, tunnel.PrepareOptions{
		CFToken:  tunnelOpts.CFToken,
		Protocol: tunnelOpts.Protocol,
		ProxyURL: tunnelOpts.ProxyURL,
	})
	if err != nil {
		if already, ok := err.(*instance.AlreadyRunning); ok {
			fmt.Println(already.Error())
			printPassword()
			return 0
		}
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, "下一步：运行 `gemini-hands doctor --net` 诊断网络路径")
		return 1
	}
	cfg = next
	if handle != nil && handle.Warning != "" {
		fmt.Fprintf(os.Stderr, "Warning: %s\n", handle.Warning)
	}
	if err := instance.Record(cfg); err != nil {
		if handle != nil {
			handle.Close()
		}
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer instance.Clear(false)
	endpoint := config.ResolveEndpoint(cfg)
	rt := runtime.New(cfg.HoldMs, cfg.Workspace, cfg.Workspaces...)
	if disableSandbox {
		rt.SetSandbox(false)
	}
	if yolo {
		rt.SetYolo(true)
	}
	if hideSecrets {
		rt.SetSandboxHideSecrets(true)
	}
	if len(sandboxRO) > 0 {
		rt.SetSandboxReadOnly(sandboxRO)
	}
	if auditPath != "" {
		rt.SetAuditLog(auditPath)
	}
	mcpURL := fmt.Sprintf("http://127.0.0.1:%d/mcp", endpoint.ListenPort)
	if len(endpoint.MCPURLs) > 0 {
		mcpURL = endpoint.MCPURLs[len(endpoint.MCPURLs)-1]
	}
	bearerToken := strings.TrimSpace(tunnelOpts.BearerToken)
	if bearerToken == "" {
		bearerToken = strings.TrimSpace(os.Getenv("GEMINI_HANDS_BEARER_TOKEN"))
	}
	if bearerToken == "" && cfg.Connect != "local" {
		bearerToken = effectiveCF.BearerToken
		if bearerToken == "" {
			if loadedCF, cfErr := tunnel.LoadCloudflareSettings(); cfErr == nil {
				bearerToken = loadedCF.BearerToken
			}
		}
	}
	if cfg.PublicBaseURL != "" {
		printPublicEndpointBanner(os.Stdout, cfg.Connect, cfg.PublicBaseURL, endpoint.ListenHost, endpoint.ListenPort, effectiveCF)
	}
	fmt.Println(i18n.T("cli.listening", map[string]any{"host": endpoint.ListenHost, "port": endpoint.ListenPort}))
	fmt.Println(strings.Join(setup.ClientLines(cfg), "\n"))
	printPassword()
	if bearerToken != "" {
		fmt.Printf("Static Bearer:   %s (enabled alongside OAuth)\n", tunnel.MaskSecret(bearerToken))
		fmt.Println(formatHTTPStartupFull(rt.Root(), rt.SandboxMode(), auditPath, mcpURL, bearerToken, rt.Yolo(), rt.SandboxHideSecrets(), rt.SandboxReadOnly()...))
	} else {
		fmt.Println(formatHTTPStartup(rt.Root(), rt.SandboxMode(), auditPath, mcpURL, rt.Yolo(), rt.SandboxHideSecrets(), rt.SandboxReadOnly()...))
	}
	enableTray := resolveTrayEnabled(tunnelOpts.EnableTray)
	enableWatchdog := resolveWatchdogEnabled(tunnelOpts.EnableWatchdog)

	statusBase := fmt.Sprintf("http://127.0.0.1:%d", endpoint.ListenPort)
	if cfg.PublicBaseURL != "" {
		statusBase = strings.TrimRight(cfg.PublicBaseURL, "/")
	}
	fmt.Println("----------------------------------------------------------------")
	fmt.Printf("版本 / 编译时间: gemini-hands %s\n", version.Display())
	fmt.Printf("MCP 地址:       %s\n", mcpURL)
	fmt.Printf("状态与诊断页:   %s/web/status\n", statusBase)
	fmt.Printf("可视化配置页:   %s/web/config\n", statusBase)
	fmt.Println("主人密码查看:   gemini-hands password")
	fmt.Printf("工作目录列表:   %s\n", strings.Join(rt.Roots(), " , "))
	if enableTray {
		fmt.Println("系统托盘:       已开启 (--tray / GEMINI_HANDS_TRAY=1)")
	}
	if enableWatchdog {
		if cfg.Connect == "tailscale" {
			fmt.Println("隧道看门狗:     已开启 (Tailscale Funnel, 2m 巡检)")
		} else {
			fmt.Println("隧道看门狗:     已开启（仅在 tailscale 模式下生效）")
		}
	}
	fmt.Println("常用命令:")
	fmt.Println("  gemini-hands logs [--tail 30] [--errors] [--follow]")
	fmt.Println("  gemini-hands doctor --net")
	fmt.Println("  gemini-hands config show")
	fmt.Println("  gemini-hands stop")
	fmt.Println("----------------------------------------------------------------")

	owner, _ := auth.LoadOwnerToken()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if handle != nil {
		defer handle.Close()
	}
	serverCtx, cancelServer := context.WithCancel(ctx)
	defer cancelServer()

	var restartRequested atomic.Bool
	requestStop := func() {
		serverlog.Write("INFO", "graceful stop requested")
		cancelServer()
	}
	requestRestart := func() {
		restartRequested.Store(true)
		serverlog.Write("INFO", "graceful restart requested")
		cancelServer()
	}

	var (
		funnelWD      *tunnel.FunnelWatchdog
		tunnelHealthy func() bool
		tunnelEvents  func(limit int) []web.TunnelEvent
	)

	exportDiagForTray := func() (string, error) {
		dir := cfg.Workspace
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			desktop := filepath.Join(home, "Desktop")
			if st, statErr := os.Stat(desktop); statErr == nil && st.IsDir() {
				dir = desktop
			}
		}
		if dir == "" {
			dir = "."
		}
		target := filepath.Join(dir, fmt.Sprintf("gemini-hands-diag-%s.txt", time.Now().Format("20060102-150405")))
		content := buildDiagBundle(true)
		if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
			return "", err
		}
		return target, nil
	}

	var trayCtrl *tray.Controller
	if enableTray {
		trayCtrl = tray.Start(serverCtx, tray.Options{
			Version:     version.Version,
			StatusURL:   statusBase + "/web/status",
			ConfigURL:   statusBase + "/web/config",
			ApprovalURL: statusBase + "/web",
			MCPURL:      mcpURL,
			OwnerToken:  owner,
			OnRestart:   requestRestart,
			OnStop:      requestStop,
			OnWake: func() {
				serverlog.Write("INFO", "system wake detected; triggering immediate Tailscale Funnel check")
				if funnelWD != nil {
					funnelWD.CheckOnce()
				}
			},
			OnExportDiag: exportDiagForTray,
		})
		defer trayCtrl.Close()
	}

	if enableWatchdog && cfg.Connect == "tailscale" {
		funnelWD = tunnel.NewFunnelWatchdog(endpoint.ListenPort, 2*time.Minute, func(healthy bool, ev tunnel.FunnelEvent) {
			level := "INFO"
			if !healthy {
				level = "WARN"
			}
			serverlog.Write(level, "tailscale funnel watchdog [%s]: %s", ev.Kind, ev.Detail)
			if trayCtrl != nil {
				if healthy {
					trayCtrl.SetState(tray.StateHealthy, "Gemini Hands - 运行中")
					if ev.Kind == "recovered" {
						trayCtrl.Notify("Gemini Hands 隧道已恢复", ev.Detail)
					}
				} else {
					trayCtrl.SetState(tray.StateError, "Gemini Hands - Tailscale 隧道异常")
					if ev.Kind == "failed" {
						trayCtrl.Notify("Gemini Hands 隧道断开", ev.Detail)
					}
				}
			}
		})
		funnelWD.Start(serverCtx)
		tunnelHealthy = funnelWD.Healthy
		tunnelEvents = func(limit int) []web.TunnelEvent {
			src := funnelWD.Events(limit)
			out := make([]web.TunnelEvent, len(src))
			for i, ev := range src {
				out[i] = web.TunnelEvent{Time: ev.Time, Kind: ev.Kind, Detail: ev.Detail}
			}
			return out
		}
	}

	rt.SetApprovalObserver(func(a runtime.Approval) {
		serverlog.Write("WARN", "approval pending id=%s reason=%s", a.ID, a.Reason)
		if trayCtrl != nil {
			cmdPreview := a.Command
			if len(cmdPreview) > 80 {
				cmdPreview = cmdPreview[:80] + "…"
			}
			trayCtrl.SetState(tray.StateApproval, "Gemini Hands - 有待审批的高危命令")
			trayCtrl.Notify("Gemini Hands: 待审批高危命令", cmdPreview+"（点击打开审批页）")
		}
	})

	if trayCtrl != nil {
		go func() {
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-serverCtx.Done():
					return
				case <-ticker.C:
					pending := len(rt.PendingApprovals())
					switch {
					case tunnelHealthy != nil && !tunnelHealthy():
						trayCtrl.SetState(tray.StateError, "Gemini Hands - Tailscale 隧道异常")
					case pending > 0:
						trayCtrl.SetState(tray.StateApproval, fmt.Sprintf("Gemini Hands - 待审批命令 (%d)", pending))
					default:
						trayCtrl.SetState(tray.StateHealthy, "Gemini Hands - 运行中")
					}
				}
			}
		}()
	}

	serverlog.Write("INFO", "started gemini-hands %s connect=%s listen=%s:%d workspaces=%s",
		version.Display(), cfg.Connect, endpoint.ListenHost, endpoint.ListenPort, strings.Join(rt.Roots(), ","))

	handler := server.HandlerWith(rt, server.Options{
		Connect: cfg.Connect, PublicBase: cfg.PublicBaseURL, ListenHost: endpoint.ListenHost,
		ListenPort: endpoint.ListenPort, OwnerToken: owner, BearerToken: bearerToken,
		Workspace: cfg.Workspace, Workspaces: cfg.Workspaces,
		Language: cfg.Language, HoldMs: cfg.HoldMs,
		AuditPath: auditPath, TunnelHealthy: tunnelHealthy, TunnelEvents: tunnelEvents,
		OnStop: requestStop, OnRestart: requestRestart,
	})
	tunnelFailed := make(chan error, 1)
	if handle != nil && handle.Done() != nil {
		go func() {
			select {
			case waitErr, ok := <-handle.Done():
				if ok && ctx.Err() == nil {
					tunnelFailed <- waitErr
					cancelServer()
				}
			case <-serverCtx.Done():
			}
		}()
	}
	if err := server.Listen(serverCtx, rt, handler, endpoint.ListenHost, endpoint.ListenPort); err != nil {
		serverlog.Write("ERROR", "http server exited with error: %v", err)
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	select {
	case waitErr := <-tunnelFailed:
		serverlog.Write("ERROR", "tunnel exited unexpectedly: %v", waitErr)
		if waitErr != nil {
			fmt.Fprintf(os.Stderr, "cloudflared exited unexpectedly: %v\n", waitErr)
		} else {
			fmt.Fprintln(os.Stderr, "cloudflared exited unexpectedly")
		}
		fmt.Fprintln(os.Stderr, "下一步：运行 `gemini-hands doctor --net` 诊断网络路径")
		return 1
	default:
		instance.Clear(false)
		if trayCtrl != nil {
			trayCtrl.Close()
		}
		if restartRequested.Load() {
			if err := spawnDetachedSelf(os.Args[1:]); err != nil {
				serverlog.Write("ERROR", "self-restart spawn failed: %v", err)
				fmt.Fprintf(os.Stderr, "重启拉起失败：%v\n", err)
				return 1
			}
			serverlog.Write("INFO", "spawned replacement process for restart")
		} else {
			serverlog.Write("INFO", "stopped cleanly")
		}
		return 0
	}
}

func formatHTTPStartupWithBearer(workspace, sandboxMode, auditPath, mcpURL, bearerToken string, sandboxRO ...string) string {
	return formatHTTPStartupFull(workspace, sandboxMode, auditPath, mcpURL, bearerToken, false, false, sandboxRO...)
}

func printPublicEndpointBanner(w io.Writer, connect, publicURL, listenHost string, listenPort int, cf tunnel.CloudflareSettings) {
	origin := strings.TrimRight(strings.TrimSpace(publicURL), "/")
	if origin == "" {
		return
	}
	host := ""
	if parsed, err := url.Parse(origin); err == nil {
		host = parsed.Hostname()
	}
	fmt.Fprintln(w, "================================================================")
	switch {
	case connect == "cloudflare" && cf.Token != "":
		fmt.Fprintf(w, "Cloudflare Named Tunnel Ready (%s)\n", cf.TunnelID)
	case connect == "cloudflare" && strings.Contains(strings.ToLower(host), "trycloudflare.com"):
		fmt.Fprintln(w, "Cloudflare Quick Tunnel Ready (trycloudflare — temporary)")
	default:
		fmt.Fprintf(w, "Public Endpoint Ready (%s)\n", connect)
	}
	if host != "" {
		fmt.Fprintf(w, "Public Domain:   %s\n", host)
	}
	fmt.Fprintf(w, "Public Origin:   %s\n", origin)
	fmt.Fprintf(w, "Public MCP URL:  %s/mcp\n", origin)
	fmt.Fprintf(w, "Web Console:     %s/web\n", origin)
	fmt.Fprintf(w, "Local HTTP:      http://%s:%d/mcp\n", listenHost, listenPort)
	if connect == "cloudflare" {
		proto := cf.Protocol
		if proto == "" {
			proto = "auto"
		}
		fmt.Fprintf(w, "CF Protocol:     %s\n", proto)
		if cf.Proxy != "" {
			fmt.Fprintf(w, "CF Proxy:        %s\n", tunnel.MaskProxyURL(cf.Proxy))
		} else if envProxy, envName := tunnel.ResolveEnvProxy(); envProxy != "" {
			fmt.Fprintf(w, "CF Proxy:        %s (from %s)\n", tunnel.MaskProxyURL(envProxy), envName)
		}
	}
	fmt.Fprintln(w, "================================================================")
}

func serveStdio(cfg config.Config, auditPath string, disableSandbox, yolo, hideSecrets bool, sandboxRO []string) int {
	i18n.ApplyConfig(cfg.Language)
	rt := runtime.New(cfg.HoldMs, cfg.Workspace, cfg.Workspaces...)
	if disableSandbox {
		rt.SetSandbox(false)
	}
	if yolo {
		rt.SetYolo(true)
	}
	if hideSecrets {
		rt.SetSandboxHideSecrets(true)
	}
	if len(sandboxRO) > 0 {
		rt.SetSandboxReadOnly(sandboxRO)
	}
	if auditPath != "" {
		rt.SetAuditLog(auditPath)
	}
	fmt.Fprintln(os.Stderr, formatStdioStartup(stdioStartupOptions{
		Command:        resolvedBinaryPath(),
		Workspace:      rt.Root(),
		HoldMs:         cfg.HoldMs,
		AuditPath:      auditPath,
		DisableAudit:   auditPath == "",
		DisableSandbox: disableSandbox,
		SandboxMode:    rt.SandboxMode(),
		Yolo:           rt.Yolo(),
		HideSecrets:    rt.SandboxHideSecrets(),
		SandboxRO:      rt.SandboxReadOnly(),
	}))
	mcpServer := server.New(rt, true, "", 0)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	err := mcpServer.Run(ctx, &mcp.StdioTransport{})
	rt.KillAll()
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func resolveSandboxRO(flagValues []string) []string {
	var merged []string
	if env := strings.TrimSpace(os.Getenv("GEMINI_HANDS_SANDBOX_RO")); env != "" {
		for _, item := range filepath.SplitList(env) {
			if t := strings.TrimSpace(item); t != "" {
				merged = append(merged, t)
			}
		}
	}
	for _, item := range flagValues {
		if t := strings.TrimSpace(item); t != "" {
			merged = append(merged, t)
		}
	}
	return merged
}

func resolveAuditLog(flagPath string, disable bool) string {
	if disable {
		return ""
	}
	val := strings.TrimSpace(flagPath)
	if val == "" {
		val = strings.TrimSpace(os.Getenv("GEMINI_HANDS_AUDIT_LOG"))
	}
	if val != "" {
		switch strings.ToLower(val) {
		case "off", "none", "false", "0":
			return ""
		default:
			return val
		}
	}
	return filepath.Join(config.Dir(), "audit.jsonl")
}

func expandWorkspaceList(values []string) []string {
	var out []string
	for _, v := range values {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			continue
		}
		expanded, err := config.ExpandWorkspace(trimmed)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			continue
		}
		out = append(out, expanded)
	}
	return out
}

func resolve(workspace string, hold, port int) (config.Config, int) {
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNotFound) {
		cfg, err = config.Defaults()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return config.Config{}, 1
	}
	if workspace != "" {
		expanded, err := config.ExpandWorkspace(workspace)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return config.Config{}, 1
		}
		cfg.Workspace = expanded
	}
	if env := strings.TrimSpace(os.Getenv("GEMINI_HANDS_WORKSPACES")); env != "" {
		cfg.Workspaces = expandWorkspaceList(filepath.SplitList(env))
	}
	if hold != 0 {
		cfg.HoldMs = hold
	}
	if port != 0 {
		cfg.ListenPort = port
	}
	if cfg.ListenPort == 0 {
		cfg.ListenPort = config.DefaultPort
	}
	return cfg, 0
}

func printPassword() {
	token, err := auth.LoadOwnerToken()
	if err != nil {
		return
	}
	fmt.Println(i18n.T("cli.password_label", map[string]any{"token": token}))
	fmt.Println(i18n.T("cli.password_hint", nil))
}

func pretty(cfg config.Config) string {
	fields := map[string]any{
		"connect":    cfg.Connect,
		"listenPort": cfg.ListenPort,
		"workspace":  cfg.Workspace,
		"language":   cfg.Language,
	}
	if len(cfg.Workspaces) > 0 {
		fields["workspaces"] = cfg.Workspaces
	}
	return marshalPrettyJSON(fields)
}
