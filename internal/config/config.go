// Package config manages ~/.gemini-hands/config.json.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strings"
)

const (
	DefaultPort = 7676
	DefaultHold = 45_000
)

// ErrNotFound means config.json does not exist yet.
var ErrNotFound = errors.New("config not found")

// Error is a configuration problem the CLI should print and exit on.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func configErr(format string, args ...any) error {
	return &Error{Msg: fmt.Sprintf(format, args...)}
}

// Config is the on-disk server configuration.
type Config struct {
	Connect       string
	ListenHost    string
	ListenPort    int
	PublicBaseURL string
	HoldMs        int
	Workspace     string
	Workspaces    []string
	Language      string
}

// Dir is the config directory. GEMINI_HANDS_HOME and the old GEMINI_SPACE_HOME
// name override ~/.gemini-hands. A leftover ~/.gemini-space directory is renamed
// when the new directory does not exist yet, matching the Python app.
func Dir() string {
	if override := strings.TrimSpace(os.Getenv("GEMINI_HANDS_HOME")); override != "" {
		return override
	}
	if override := strings.TrimSpace(os.Getenv("GEMINI_SPACE_HOME")); override != "" {
		return override
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".gemini-hands"
	}
	hands := filepath.Join(home, ".gemini-hands")
	space := filepath.Join(home, ".gemini-space")
	if _, statErr := os.Stat(hands); os.IsNotExist(statErr) {
		if info, spaceErr := os.Stat(space); spaceErr == nil && info.IsDir() {
			if renameErr := os.Rename(space, hands); renameErr != nil {
				return space
			}
		}
	}
	return hands
}

// Path is config.json inside Dir.
func Path() string { return filepath.Join(Dir(), "config.json") }

// Defaults is the config used when no file exists.
func Defaults() (Config, error) {
	workspace, err := ExpandWorkspace("~")
	if err != nil {
		return Config{}, err
	}
	return Config{
		Connect:    "local",
		ListenPort: DefaultPort,
		HoldMs:     DefaultHold,
		Workspace:  workspace,
		Language:   "en",
	}, nil
}

// Load reads config.json. A missing file returns ErrNotFound.
func Load() (Config, error) {
	path := Path()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Config{}, ErrNotFound
		}
		return Config{}, configErr("cannot read %s: %v", path, err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Parse validates a config.json document.
func Parse(data []byte) (Config, error) {
	var probe any
	if err := json.Unmarshal(data, &probe); err != nil {
		return Config{}, configErr("config is not valid JSON")
	}
	if _, ok := probe.(map[string]any); !ok {
		return Config{}, configErr("config must be a JSON object")
	}
	var raw struct {
		Connect       *string `json:"connect"`
		ListenHost    *string `json:"listenHost"`
		ListenPort    *int    `json:"listenPort"`
		PublicBaseURL *string `json:"publicBaseUrl"`
		HoldMs        *int      `json:"holdMs"`
		Workspace     *string   `json:"workspace"`
		Workspaces    *[]string `json:"workspaces"`
		Language      *string   `json:"language"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return Config{}, configErr("config has a field with the wrong type")
	}

	connect := "local"
	if raw.Connect != nil {
		connect = strings.TrimSpace(*raw.Connect)
	}
	switch connect {
	case "local", "tailscale", "cloudflare", "public":
	default:
		return Config{}, configErr("connect must be local, tailscale, cloudflare, or public")
	}

	port := DefaultPort
	if raw.ListenPort != nil {
		port = *raw.ListenPort
	}
	if port < 1 || port > 65535 {
		return Config{}, configErr("listenPort must be from 1 to 65535")
	}

	listenHost := ""
	if raw.ListenHost != nil {
		listenHost = strings.TrimSpace(*raw.ListenHost)
		if listenHost == "" {
			return Config{}, configErr("listenHost must not be empty")
		}
	}

	public := ""
	if raw.PublicBaseURL != nil && strings.TrimSpace(*raw.PublicBaseURL) != "" {
		normalized, err := normalizePublic(*raw.PublicBaseURL)
		if err != nil {
			return Config{}, err
		}
		public = normalized
	}
	if connect == "public" && public == "" {
		return Config{}, configErr("public mode needs an https publicBaseUrl")
	}
	if connect != "local" && public != "" && !strings.HasPrefix(public, "https://") {
		return Config{}, configErr("a remote publicBaseUrl must use https")
	}

	hold := DefaultHold
	if raw.HoldMs != nil {
		hold = *raw.HoldMs
	}
	if hold < 500 || hold > 55_000 {
		return Config{}, configErr("holdMs must be from 500 to 55000")
	}

	workspaceRaw := "~"
	if raw.Workspace != nil && strings.TrimSpace(*raw.Workspace) != "" {
		workspaceRaw = *raw.Workspace
	}
	workspace, err := ExpandWorkspace(workspaceRaw)
	if err != nil {
		return Config{}, err
	}

	var workspaces []string
	if raw.Workspaces != nil {
		seen := map[string]bool{strings.ToLower(filepath.Clean(workspace)): true}
		for _, item := range *raw.Workspaces {
			expanded, err := ExpandWorkspace(item)
			if err != nil {
				return Config{}, err
			}
			key := strings.ToLower(filepath.Clean(expanded))
			if seen[key] {
				continue
			}
			seen[key] = true
			workspaces = append(workspaces, expanded)
		}
	}

	language := "en"
	if raw.Language != nil && strings.TrimSpace(*raw.Language) != "" {
		language = strings.ToLower(strings.TrimSpace(*raw.Language))
	}
	if language != "en" && language != "zh" {
		return Config{}, configErr("language must be en or zh")
	}

	return Config{
		Connect:       connect,
		ListenHost:    listenHost,
		ListenPort:    port,
		PublicBaseURL: public,
		HoldMs:        hold,
		Workspace:     workspace,
		Workspaces:    workspaces,
		Language:      language,
	}, nil
}

// ExpandWorkspace resolves ~, environment variables ($VAR, ${VAR}, and %VAR%),
// surrounding quotes from Windows "Copy as path", and rejects relative paths.
// Unset environment variables are left intact, matching Python os.path.expandvars
// so Windows paths containing '$' (such as administrative shares or $ folders) stay intact.
func ExpandWorkspace(value string) (string, error) {
	text := strings.TrimSpace(value)
	if len(text) >= 2 && text[0] == '"' && text[len(text)-1] == '"' {
		text = strings.TrimSpace(text[1 : len(text)-1])
	}
	if text == "" {
		text = "~"
	}
	text = expandWorkspaceEnv(text)
	expanded, err := expandUser(text)
	if err != nil {
		return "", configErr("cannot expand workspace %q", value)
	}
	if !filepath.IsAbs(expanded) {
		return "", configErr("workspace must be an absolute path, or ~ for the home directory")
	}
	return filepath.Clean(expanded), nil
}

func expandWorkspaceEnv(text string) string {
	// Expand Windows %VAR% tokens first when the named variable exists.
	var b strings.Builder
	for i := 0; i < len(text); {
		if text[i] == '%' {
			if end := strings.IndexByte(text[i+1:], '%'); end > 0 {
				name := text[i+1 : i+1+end]
				if isEnvVarName(name) {
					if val, ok := os.LookupEnv(name); ok && val != "" {
						b.WriteString(val)
						i += end + 2
						continue
					}
				}
			}
		}
		b.WriteByte(text[i])
		i++
	}
	// Expand $VAR / ${VAR} only when defined so '$' in folder/share names is preserved.
	s := b.String()
	var out strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '$' || i+1 >= len(s) {
			out.WriteByte(s[i])
			i++
			continue
		}
		if s[i+1] == '{' {
			if end := strings.IndexByte(s[i+2:], '}'); end > 0 {
				name := s[i+2 : i+2+end]
				if val, ok := os.LookupEnv(name); ok {
					out.WriteString(val)
				} else {
					out.WriteString(s[i : i+end+3])
				}
				i += end + 3
				continue
			}
			out.WriteByte(s[i])
			i++
			continue
		}
		if isEnvStart(s[i+1]) {
			j := i + 2
			for j < len(s) && isEnvCont(s[j]) {
				j++
			}
			name := s[i+1 : j]
			if val, ok := os.LookupEnv(name); ok {
				out.WriteString(val)
			} else {
				out.WriteString(s[i:j])
			}
			i = j
			continue
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

func isEnvStart(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
}

func isEnvCont(c byte) bool {
	return isEnvStart(c) || (c >= '0' && c <= '9')
}

func isEnvVarName(s string) bool {
	if s == "" || !isEnvStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isEnvCont(s[i]) {
			return false
		}
	}
	return true
}

func expandUser(path string) (string, error) {
	if path == "~" {
		return os.UserHomeDir()
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, path[2:]), nil
	}
	if strings.HasPrefix(path, "~") {
		rest := path[1:]
		name := rest
		sub := ""
		if i := strings.IndexAny(rest, `/\`); i >= 0 {
			name = rest[:i]
			sub = rest[i+1:]
		}
		account, err := user.Lookup(name)
		if err != nil {
			return "", err
		}
		if sub == "" {
			return account.HomeDir, nil
		}
		return filepath.Join(account.HomeDir, sub), nil
	}
	return path, nil
}

func normalizePublic(value string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" {
		return "", configErr("publicBaseUrl must be an http(s) URL")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", configErr("publicBaseUrl must not include a user, query, or fragment")
	}
	cleanPath := strings.TrimRight(parsed.Path, "/")
	if cleanPath != "" && cleanPath != "/mcp" {
		return "", configErr("publicBaseUrl path must be empty or /mcp")
	}
	host := parsed.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := ""
	if p := parsed.Port(); p != "" {
		port = ":" + p
	}
	return parsed.Scheme + "://" + host + port, nil
}
