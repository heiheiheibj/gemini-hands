package config

import (
	"encoding/json"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/luckfu/gemini-hands/internal/i18n"
)

// Endpoint is how this process is reached.
type Endpoint struct {
	Connect        string
	ListenHost     string
	ListenPort     int
	LocalBaseURL   string
	PublicBaseURL  string
	MCPURLs        []string
	AllowedHosts   []string
	AllowedOrigins []string
}

// ToJSON serializes the config document to JSON.
func (c Config) ToJSON() map[string]any {
	var host any
	if c.ListenHost != "" {
		host = c.ListenHost
	}
	var public any
	if c.PublicBaseURL != "" {
		public = c.PublicBaseURL
	}
	m := map[string]any{
		"connect":       c.Connect,
		"listenHost":    host,
		"listenPort":    c.ListenPort,
		"publicBaseUrl": public,
		"holdMs":        c.HoldMs,
		"workspace":     c.Workspace,
		"language":      c.Language,
	}
	if len(c.Workspaces) > 0 {
		m["workspaces"] = append([]string(nil), c.Workspaces...)
	}
	return m
}

// Write stores config.json as mode 0600.
func Write(cfg Config) (string, error) {
	path := Path()
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return "", err
	}
	raw, err := json.MarshalIndent(cfg.ToJSON(), "", "  ")
	if err != nil {
		return "", err
	}
	raw = append(raw, '\n')
	if err := writeSecret(path, raw); err != nil {
		return "", err
	}
	return path, nil
}

func writeSecret(path string, data []byte) error {
	temp := path + ".tmp"
	if err := os.WriteFile(temp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(temp, path); err != nil {
		_ = os.Remove(temp)
		return err
	}
	return nil
}

// ResolveEndpoint builds listen addresses and the MCP URL list.
func ResolveEndpoint(cfg Config) Endpoint {
	host := cfg.ListenHost
	if host == "" {
		if cfg.Connect == "public" {
			host = "0.0.0.0"
		} else {
			host = "127.0.0.1"
		}
	}
	local := "http://127.0.0.1:" + itoa(cfg.ListenPort)
	urls := []string{local + "/mcp"}
	if cfg.PublicBaseURL != "" {
		urls = append(urls, strings.TrimRight(cfg.PublicBaseURL, "/")+"/mcp")
	}
	hosts := map[string]struct{}{
		"localhost": {}, "127.0.0.1": {}, "::1": {},
		"localhost:*": {}, "127.0.0.1:*": {}, "[::1]:*": {},
	}
	if host != "0.0.0.0" && host != "::" {
		hosts[host] = struct{}{}
		hosts[host+":*"] = struct{}{}
	}
	origins := map[string]struct{}{
		"http://127.0.0.1:*": {}, "http://localhost:*": {}, "http://[::1]:*": {},
		"https://gemini.google.com": {},
	}
	if cfg.PublicBaseURL != "" {
		parsed, err := url.Parse(cfg.PublicBaseURL)
		if err == nil && parsed.Hostname() != "" {
			hosts[parsed.Hostname()] = struct{}{}
			hosts[parsed.Hostname()+":*"] = struct{}{}
			origins[cfg.PublicBaseURL] = struct{}{}
			origins[parsed.Scheme+"://"+parsed.Hostname()+":*"] = struct{}{}
		}
	}
	return Endpoint{
		Connect:        cfg.Connect,
		ListenHost:     host,
		ListenPort:     cfg.ListenPort,
		LocalBaseURL:   local,
		PublicBaseURL:  cfg.PublicBaseURL,
		MCPURLs:        urls,
		AllowedHosts:   keys(hosts),
		AllowedOrigins: keys(origins),
	}
}

// ApplyUpdates merges a partial document the way `config set` does.
func ApplyUpdates(cfg Config, updates map[string]any) (Config, error) {
	raw := cfg.ToJSON()
	connectChanged := false
	if next, ok := updates["connect"]; ok && stringify(next) != cfg.Connect {
		connectChanged = true
	}
	for key, value := range updates {
		raw[key] = value
	}
	if connectChanged {
		if _, ok := updates["publicBaseUrl"]; !ok {
			raw["publicBaseUrl"] = nil
		}
	}
	if stringify(raw["connect"]) == "local" {
		raw["publicBaseUrl"] = nil
	}
	if stringify(raw["publicBaseUrl"]) == "" {
		raw["publicBaseUrl"] = nil
	}
	if stringify(raw["listenHost"]) == "" {
		raw["listenHost"] = nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return Config{}, err
	}
	return Parse(encoded)
}

var setKeys = map[string]string{
	"connect": "connect", "port": "listenPort", "listenport": "listenPort", "listen-port": "listenPort",
	"host": "listenHost", "listenhost": "listenHost", "listen-host": "listenHost",
	"url": "publicBaseUrl", "publicurl": "publicBaseUrl", "public-url": "publicBaseUrl",
	"workspace": "workspace", "workspaces": "workspaces", "workspace-extra": "workspaces",
	"hold": "holdMs", "holdms": "holdMs", "hold-ms": "holdMs",
	"language": "language", "lang": "language", "locale": "language",
}

// ParseSetPairs reads key=value items, including a single space-separated pair.
func ParseSetPairs(pairs []string) (map[string]any, error) {
	if len(pairs) == 2 && !strings.Contains(pairs[0], "=") && !strings.Contains(pairs[1], "=") {
		if _, ok := setKeys[strings.ToLower(strings.TrimSpace(pairs[0]))]; ok {
			pairs = []string{pairs[0] + "=" + pairs[1]}
		}
	}
	updates := map[string]any{}
	for _, item := range pairs {
		if !strings.Contains(item, "=") {
			return nil, configErr("%s", i18n.T("err.set_pair", map[string]any{"value": item}))
		}
		key, value, _ := strings.Cut(item, "=")
		field, ok := setKeys[strings.ToLower(strings.TrimSpace(key))]
		if !ok {
			return nil, configErr("%s", i18n.T("err.unknown_key", map[string]any{
				"key": key, "known": "connect, hold-ms, language, listen-host, port, public-url, workspace, workspaces",
			}))
		}
		coerced, err := coerce(field, value)
		if err != nil {
			return nil, err
		}
		updates[field] = coerced
	}
	return updates, nil
}

func coerce(field, value string) (any, error) {
	text := strings.TrimSpace(value)
	if field == "listenPort" || field == "holdMs" {
		n, err := atoi(text)
		if err != nil {
			return nil, configErr("%s", i18n.T("err.field_int", map[string]any{"field": field, "value": value}))
		}
		return n, nil
	}
	if field == "workspaces" {
		var out []string
		for _, part := range strings.Split(text, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out, nil
	}
	if (field == "publicBaseUrl" || field == "listenHost") && text == "" {
		return nil, nil
	}
	return text, nil
}

func keys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func stringify(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [16]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func atoi(text string) (int, error) {
	n := 0
	if text == "" {
		return 0, configErr("empty")
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return 0, configErr("nan")
		}
		n = n*10 + int(r-'0')
	}
	return n, nil
}
