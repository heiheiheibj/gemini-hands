package setup

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/luckfu/gemini-hands/internal/config"
	"github.com/luckfu/gemini-hands/internal/i18n"
	"github.com/luckfu/gemini-hands/internal/tunnel"
)

// Modes is the connection order used by the setup screen.
var Modes = []string{"local", "tailscale", "cloudflare", "public"}

// ModeLabels returns (mode, label) pairs in screen order.
func ModeLabels(language string) [][2]string {
	out := make([][2]string, len(Modes))
	for i, mode := range Modes {
		out[i] = [2]string{mode, i18n.TLang(language, "mode."+mode, nil)}
	}
	return out
}

// URLLabel is the HTTPS field caption for a remote mode.
func URLLabel(mode, language string) string {
	return i18n.TLang(language, "url."+mode, nil)
}

// URLPlaceholder is the HTTPS field hint for a remote mode.
func URLPlaceholder(mode, language string) string {
	return i18n.TLang(language, "placeholder."+mode, nil)
}

// ModeGuide is the paragraph under the form for the selected connection.
func ModeGuide(connect string, port int, language string) string {
	listen := fmt.Sprintf("127.0.0.1:%d", port)
	switch connect {
	case "local":
		return i18n.TLang(language, "guide.local", map[string]any{"port": port})
	case "tailscale":
		missing := ""
		if tunnel.FindTailscale() == "" {
			missing = i18n.TLang(language, "guide.missing_tailscale", nil)
		}
		return i18n.TLang(language, "guide.tailscale", map[string]any{"missing": missing, "port": port, "listen": listen})
	case "cloudflare":
		missing := ""
		if cf := tunnel.FindCloudflared(); cf.Path == "" {
			missing = i18n.TLang(language, "guide.missing_cloudflared", nil)
		}
		return i18n.TLang(language, "guide.cloudflare", map[string]any{"missing": missing, "listen": listen})
	default:
		return i18n.TLang(language, "guide.public", map[string]any{"port": port})
	}
}

// DefaultPortText is the listen-port field's initial value.
func DefaultPortText(cfg *config.Config) string {
	if cfg == nil || cfg.ListenPort == 0 {
		return strconv.Itoa(config.DefaultPort)
	}
	return strconv.Itoa(cfg.ListenPort)
}

// DefaultWorkspaceText is the workspace field's initial value.
func DefaultWorkspaceText(cfg *config.Config) string {
	if cfg != nil && strings.TrimSpace(cfg.Workspace) != "" {
		return cfg.Workspace
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "~"
	}
	return home
}

// DefaultWorkspacesText formats extra workspaces as comma-separated text for form prefill.
func DefaultWorkspacesText(cfg *config.Config) string {
	if cfg == nil || len(cfg.Workspaces) == 0 {
		return ""
	}
	return strings.Join(cfg.Workspaces, ", ")
}

// Result is what the setup UI returns.
type Result struct {
	Config  config.Config
	Start   bool
	Created bool
	Token   string
	Path    string
}

var httpsURL = regexp.MustCompile(`https://[A-Za-z0-9._:-]+`)

// FromForm validates the setup form fields and builds a Config.
func FromForm(connect, portText, publicURL, workspace, language string, hold int) (config.Config, error) {
	port, err := strconv.Atoi(strings.TrimSpace(portText))
	if err != nil {
		return config.Config{}, &config.Error{Msg: i18n.TLang(language, "err.port_int", nil)}
	}
	url := strings.TrimSpace(publicURL)
	if connect == "public" && url == "" {
		return config.Config{}, &config.Error{Msg: i18n.TLang(language, "missing_url.public", nil)}
	}
	var public any
	if connect != "local" && url != "" {
		public = url
	}
	if hold == 0 {
		hold = config.DefaultHold
	}
	if language == "" {
		language = i18n.Current()
	}
	raw := map[string]any{
		"connect": connect, "listenPort": port, "publicBaseUrl": public,
		"holdMs": hold, "workspace": workspace, "language": language,
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return config.Config{}, err
	}
	return config.Parse(encoded)
}

// FromFormMulti validates the setup form including optional comma/newline-separated extra workspaces.
func FromFormMulti(connect, portText, publicURL, workspace, workspacesText, language string, hold int) (config.Config, error) {
	cfg, err := FromForm(connect, portText, publicURL, workspace, language, hold)
	if err != nil {
		return config.Config{}, err
	}
	raw := cfg.ToJSON()
	parts := strings.FieldsFunc(workspacesText, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	})
	var extras []string
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			extras = append(extras, trimmed)
		}
	}
	if len(extras) > 0 {
		raw["workspaces"] = extras
	} else {
		delete(raw, "workspaces")
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return config.Config{}, err
	}
	return config.Parse(encoded)
}

// Preview is the live summary under the form.
func Preview(connect, portText, publicURL, workspace, language string) string {
	return PreviewMulti(connect, portText, publicURL, workspace, "", language)
}

// PreviewMulti renders the live summary including optional extra workspaces.
func PreviewMulti(connect, portText, publicURL, workspace, workspacesText, language string) string {
	port, err := strconv.Atoi(strings.TrimSpace(portText))
	if err != nil {
		return i18n.TLang(language, "preview.port_int", nil)
	}
	host := "127.0.0.1"
	if connect == "public" {
		host = "0.0.0.0"
	}
	work, err := config.ExpandWorkspace(workspace)
	if err != nil {
		return err.Error()
	}
	lines := []string{
		i18n.TLang(language, "preview.listen", map[string]any{"host": host, "port": port}),
		i18n.TLang(language, "preview.local_client", map[string]any{"port": port}),
		i18n.TLang(language, "preview.workspace", map[string]any{"work": work}),
	}
	if strings.TrimSpace(workspacesText) != "" {
		parts := strings.FieldsFunc(workspacesText, func(r rune) bool {
			return r == ',' || r == '\n' || r == '\r'
		})
		var expanded []string
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			w, wErr := config.ExpandWorkspace(p)
			if wErr != nil {
				return wErr.Error()
			}
			expanded = append(expanded, w)
		}
		if len(expanded) > 0 {
			lines = append(lines, i18n.TLang(language, "preview.workspaces", map[string]any{"works": strings.Join(expanded, ", ")}))
		}
	}
	if connect == "local" {
		lines = append(lines, i18n.TLang(language, "preview.gemini_no", nil))
		return strings.Join(lines, "\n")
	}
	shown := publicHost(publicURL)
	if shown != "" {
		lines = append(lines, i18n.TLang(language, "preview.gemini_url", map[string]any{"url": shown}))
		if connect == "cloudflare" && strings.Contains(shown, "trycloudflare.com") {
			lines = append(lines, i18n.TLang(language, "preview.cloudflare_temp", nil))
		}
	} else if connect == "cloudflare" {
		lines = append(lines, i18n.TLang(language, "preview.cloudflare_auto", nil))
	} else if connect == "tailscale" {
		lines = append(lines, i18n.TLang(language, "preview.tailscale_auto", nil))
	} else {
		lines = append(lines, i18n.TLang(language, "preview.need_https", nil))
	}
	return strings.Join(lines, "\n")
}

// ClientLines is the summary printed after saving.
func ClientLines(cfg config.Config) []string {
	return strings.Split(PreviewMulti(cfg.Connect, strconv.Itoa(cfg.ListenPort), cfg.PublicBaseURL, cfg.Workspace, DefaultWorkspacesText(&cfg), cfg.Language), "\n")
}

func publicHost(value string) string {
	text := strings.TrimRight(strings.TrimSpace(value), "/")
	if strings.HasSuffix(text, "/mcp") {
		text = text[:len(text)-4]
	}
	if !strings.HasPrefix(strings.ToLower(text), "https://") {
		return ""
	}
	return text
}

// FirstHTTPS finds the first https URL, optionally preferring a substring.
func FirstHTTPS(text, prefer string) string {
	found := httpsURL.FindAllString(text, -1)
	if prefer != "" {
		for _, url := range found {
			if strings.Contains(url, prefer) {
				return strings.TrimRight(url, ".,)")
			}
		}
		return ""
	}
	if len(found) == 0 {
		return ""
	}
	return strings.TrimRight(found[0], ".,)")
}

// DetectPublicURL asks tailscale for a current Funnel URL.
func DetectPublicURL(connect string) string {
	if connect != "tailscale" {
		return ""
	}
	var b strings.Builder
	for _, args := range [][]string{{"tailscale", "funnel", "status"}, {"tailscale", "serve", "status"}} {
		cmd := exec.Command(args[0], args[1:]...)
		out, _ := cmd.CombinedOutput()
		b.Write(out)
		b.WriteByte('\n')
	}
	return FirstHTTPS(b.String(), "")
}
