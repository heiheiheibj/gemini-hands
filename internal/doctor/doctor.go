package doctor

import (
	stderrors "errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/luckfu/gemini-hands/internal/config"
	"github.com/luckfu/gemini-hands/internal/diag"
	"github.com/luckfu/gemini-hands/internal/i18n"
	"github.com/luckfu/gemini-hands/internal/instance"
	"github.com/luckfu/gemini-hands/internal/setup"
	"github.com/luckfu/gemini-hands/internal/tunnel"
)

// Report matches `gemini-hands doctor`.
func Report() (int, string) {
	return ReportWithOptions(false)
}

// ReportWithOptions matches `gemini-hands doctor [--net]`.
func ReportWithOptions(netCheck bool) (int, string) {
	cfg, err := config.Load()
	if err != nil {
		return 1, err.Error()
	}
	i18n.ApplyConfig(cfg.Language)
	endpoint := config.ResolveEndpoint(cfg)
	lines := []string{
		i18n.T("doctor.connect", map[string]any{"connect": endpoint.Connect}),
	}
	lines = append(lines, setup.ClientLines(cfg)...)
	lines = append(lines,
		i18n.T("doctor.stdio", nil),
		"  gemini-hands stdio",
		i18n.T("doctor.change", nil),
		i18n.T("doctor.password", nil),
	)
	live := instance.Find(&cfg)
	if live != nil {
		lines = append(lines, "", instance.Format(*live))
	}
	notes, errors := checks(endpoint)
	if len(notes)+len(errors) > 0 {
		lines = append(lines, "")
		lines = append(lines, notes...)
		lines = append(lines, errors...)
	}
	code := 0
	if len(errors) > 0 {
		code = 1
		lines = append(lines, "下一步：运行 `gemini-hands doctor --net` 诊断网络路径")
	}
	if netCheck {
		pub := resolvePublicURLForDiag(endpoint, live)
		funnelOK := len(errors) == 0 && pub != ""
		rep := diag.Run(pub, funnelOK)
		toolErrs := diag.ReadRecentToolErrors("", 5, 30*time.Minute)
		lastToolErr := ""
		if len(toolErrs) > 0 {
			lastToolErr = toolErrs[0].Tool + ": " + toolErrs[0].Output
		}
		rc := diag.ClassifyRootCause(diag.RootCauseInput{
			ServerRunning:  live != nil,
			Connect:        cfg.Connect,
			FunnelOK:       funnelOK,
			Report:         &rep,
			RecentToolErrs: len(toolErrs),
			LastToolErr:    lastToolErr,
		})
		lines = append(lines, "", diag.FormatReport(rep),
			"综合判定: ["+strings.ToUpper(rc.Level)+"] "+rc.Title+" — "+rc.Summary,
			"建议操作: "+rc.Action)
		if !rep.Healthy() {
			code = 1
		}
	}
	return code, strings.Join(lines, "\n")
}

func resolvePublicURLForDiag(endpoint config.Endpoint, live *instance.Live) string {
	if endpoint.PublicBaseURL != "" {
		return endpoint.PublicBaseURL
	}
	if live != nil {
		for _, u := range live.MCPURLs {
			if strings.HasPrefix(u, "https://") {
				return strings.TrimSuffix(strings.TrimRight(u, "/"), "/mcp")
			}
		}
	}
	if endpoint.Connect == "tailscale" {
		if found := setup.DetectPublicURL("tailscale"); found != "" {
			return found
		}
	}
	return ""
}

func checks(endpoint config.Endpoint) (notes, errors []string) {
	switch endpoint.Connect {
	case "tailscale":
		if tunnel.FindTailscale() == "" {
			return nil, []string{i18n.T("doctor.missing_tailscale", map[string]any{"install": i18n.T("install.tailscale", nil)})}
		}
		notes = []string{i18n.T("doctor.funnel_auto", nil)}
		if found := setup.DetectPublicURL("tailscale"); found != "" {
			notes = append(notes, i18n.T("doctor.funnel_current", map[string]any{"url": found}))
		} else {
			notes = append(notes, i18n.T("doctor.funnel_none", nil))
		}
	case "cloudflare":
		settings, cfErr := tunnel.LoadCloudflareSettings()
		if cfErr != nil && !stderrors.Is(cfErr, tunnel.ErrSettingsNotFound) {
			return nil, []string{cfErr.Error()}
		}
		cf := tunnel.FindCloudflared()
		if settings.Token != "" {
			domain := endpoint.PublicBaseURL
			if domain == "" {
				domain = "(auto-detect from Cloudflare ingress on start)"
			}
			notes = append(notes, fmt.Sprintf("Cloudflare Named Tunnel: %s (%s)", settings.TunnelID, domain))
		} else if endpoint.PublicBaseURL != "" && !strings.Contains(endpoint.PublicBaseURL, "trycloudflare.com") {
			notes = append(notes, i18n.T("doctor.named_host", nil))
		} else {
			notes = append(notes, i18n.T("doctor.trycloudflare", nil))
		}
		proto := settings.Protocol
		if envProto := strings.TrimSpace(os.Getenv("GEMINI_HANDS_TUNNEL_PROTOCOL")); envProto != "" {
			proto = envProto + " (from GEMINI_HANDS_TUNNEL_PROTOCOL)"
		} else if proto == "" {
			proto = "auto"
		}
		notes = append(notes, "Cloudflare protocol: "+proto)
		if settings.Proxy != "" {
			notes = append(notes, "Cloudflare proxy: "+tunnel.MaskProxyURL(settings.Proxy))
		} else if envProxy, envName := tunnel.ResolveEnvProxy(); envProxy != "" {
			notes = append(notes, fmt.Sprintf("Cloudflare proxy: %s (from %s)", tunnel.MaskProxyURL(envProxy), envName))
		}
		if settings.BearerToken != "" {
			notes = append(notes, "Static Bearer token: "+tunnel.MaskSecret(settings.BearerToken)+" (enabled alongside OAuth)")
		}
		if cf.Path != "" {
			ver := tunnel.CloudflaredVersion(cf.Path)
			if ver != "" {
				notes = append(notes, fmt.Sprintf("cloudflared: %s (source=%s, %s)", cf.Path, cf.Source, ver))
			} else {
				notes = append(notes, fmt.Sprintf("cloudflared: %s (source=%s)", cf.Path, cf.Source))
			}
		} else {
			notes = append(notes, fmt.Sprintf("cloudflared: auto-downloads to %s on serve", tunnel.ManagedCloudflaredPath()))
		}
	case "public":
		notes = []string{i18n.T("doctor.public", map[string]any{"host": endpoint.ListenHost, "port": endpoint.ListenPort})}
	}
	return notes, errors
}
