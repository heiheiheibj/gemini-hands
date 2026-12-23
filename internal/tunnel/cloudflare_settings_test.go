package tunnel

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
)

func makeTestCFToken(t *testing.T, account, tunnelID, secret string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]string{
		"a": account,
		"t": tunnelID,
		"s": secret,
	})
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func TestParseCloudflareToken(t *testing.T) {
	tok := makeTestCFToken(t, "acc-1234", "tun-5678", "super-secret-value")

	for name, input := range map[string]string{
		"raw":             tok,
		"quoted":          `"` + tok + `"`,
		"service_install": "sudo cloudflared service install " + tok,
		"run_flag":        "cloudflared tunnel run --token " + tok,
		"run_flag_eq":     "cloudflared tunnel run --token=" + tok,
		"env_var":         "TUNNEL_TOKEN=" + tok,
		"raw_url_b64":     strings.TrimRight(base64.URLEncoding.EncodeToString([]byte(`{"a":"acc-1234","t":"tun-5678","s":"super-secret-value"}`)), "="),
	} {
		t.Run(name, func(t *testing.T) {
			info, err := ParseCloudflareToken(input)
			if err != nil {
				t.Fatalf("ParseCloudflareToken(%q) failed: %v", input, err)
			}
			if info.AccountTag != "acc-1234" || info.TunnelID != "tun-5678" {
				t.Fatalf("unexpected info: %+v", info)
			}
			if info.Token == "" || strings.Contains(info.Token, " ") {
				t.Fatalf("unexpected extracted token: %q", info.Token)
			}
		})
	}

	for _, bad := range []string{"", "not-base64!!!", base64.StdEncoding.EncodeToString([]byte(`{"a":"only"}`))} {
		if _, err := ParseCloudflareToken(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestCloudflareSettingsSaveLoadAndClear(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")

	// 1. Saving protocol/proxy alone (for trycloudflare) succeeds without a Token.
	path, err := SaveCloudflareSettings(CloudflareSettings{
		Protocol: "HTTP2",
		Proxy:    "http://127.0.0.1:7890",
	})
	if err != nil {
		t.Fatalf("SaveCloudflareSettings partial failed: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("expected 0600 permissions, got mode=%v err=%v", info, err)
	}
	loaded, err := LoadCloudflareSettings()
	if err != nil || loaded.Protocol != "http2" || loaded.Proxy != "http://127.0.0.1:7890" || loaded.Token != "" {
		t.Fatalf("unexpected partial loaded settings: %+v err=%v", loaded, err)
	}

	// 2. Adding token and bearer token stores decoded TunnelID and 0600 file.
	tok := makeTestCFToken(t, "acc-1", "tun-2", "sec-3")
	bearer, err := GenerateBearerToken()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(bearer, "gh_") || len(bearer) < 30 {
		t.Fatalf("unexpected bearer token: %q", bearer)
	}
	if masked := MaskSecret(bearer); !strings.Contains(masked, "...") || strings.Contains(masked, bearer) {
		t.Fatalf("unexpected mask: %q", masked)
	}
	if short := MaskSecret("short"); short != "****" {
		t.Fatalf("expected **** for short secret, got %q", short)
	}

	loaded.Token = tok
	loaded.BearerToken = bearer
	if _, err := SaveCloudflareSettings(loaded); err != nil {
		t.Fatalf("SaveCloudflareSettings full failed: %v", err)
	}
	full, err := LoadCloudflareSettings()
	if err != nil || full.TunnelID != "tun-2" || full.BearerToken != bearer || full.Protocol != "http2" {
		t.Fatalf("unexpected full loaded settings: %+v err=%v", full, err)
	}

	// 3. Saving empty settings removes cloudflare.json cleanly.
	if _, err := SaveCloudflareSettings(CloudflareSettings{}); err != nil {
		t.Fatalf("SaveCloudflareSettings empty failed: %v", err)
	}
	if _, err := LoadCloudflareSettings(); !errors.Is(err, ErrSettingsNotFound) {
		t.Fatalf("expected ErrSettingsNotFound after clearing, got %v", err)
	}
}

func TestProtocolAndProxyHelpers(t *testing.T) {
	for _, valid := range []struct{ in, want string }{
		{"", ""},
		{"auto", "auto"},
		{" HTTP2 ", "http2"},
		{"Quic", "quic"},
	} {
		got, err := NormalizeProtocol(valid.in)
		if err != nil || got != valid.want {
			t.Fatalf("NormalizeProtocol(%q) = (%q, %v), want (%q, nil)", valid.in, got, err, valid.want)
		}
	}
	if _, err := NormalizeProtocol("websocket"); err == nil {
		t.Fatal("expected error for unsupported protocol")
	}

	for _, okProxy := range []string{
		"",
		"http://127.0.0.1:7890",
		"HTTPS://proxy.corp.local:8443",
		"socks5://user:pass@127.0.0.1:1080",
		"socks5h://127.0.0.1:1080",
	} {
		if _, err := NormalizeProxyURL(okProxy); err != nil {
			t.Fatalf("NormalizeProxyURL(%q) unexpected err: %v", okProxy, err)
		}
	}
	for _, badProxy := range []string{"not-a-url", "ftp://127.0.0.1:21", "http://"} {
		if _, err := NormalizeProxyURL(badProxy); err == nil {
			t.Fatalf("expected error for invalid proxy %q", badProxy)
		}
	}

	masked := MaskProxyURL("http://alice:s3cr3t@127.0.0.1:7890")
	if strings.Contains(masked, "s3cr3t") || !strings.Contains(masked, "alice:***@127.0.0.1:7890") {
		t.Fatalf("unexpected masked proxy URL: %q", masked)
	}
}
