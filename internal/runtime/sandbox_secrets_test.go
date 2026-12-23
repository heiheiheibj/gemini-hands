package runtime

import (
	"os"
	"path/filepath"
	stdruntime "runtime"
	"strings"
	"testing"
)

func TestRealHomeHidePath(t *testing.T) {
	home := "/home/me"
	cases := []struct {
		ws   string
		want bool
	}{
		{ws: "/work/demo", want: true},
		{ws: "/home/me/proj", want: true},
		{ws: "/home/me", want: false},
		{ws: "/home", want: false},
		{ws: "/", want: false},
	}
	wantHome := Canonical(home)
	for _, tc := range cases {
		got, ok := realHomeHidePath(tc.ws, home)
		if ok != tc.want || (ok && got != wantHome) {
			t.Fatalf("realHomeHidePath(%q, %q) = %q, %v; want hide=%v", tc.ws, home, got, ok, tc.want)
		}
	}
	if _, ok := realHomeHidePath("/work", ""); ok {
		t.Fatal("empty home should not hide")
	}
	if _, ok := realHomeHidePath("/work", "/"); ok {
		t.Fatal("root should not hide")
	}
}

func TestSecretLikeEnvName(t *testing.T) {
	drop := []string{
		"OPENAI_API_KEY",
		"Openai_Api_Key",
		"AWS_SECRET_ACCESS_KEY",
		"AWS_ACCESS_KEY_ID",
		"AWS_SESSION_TOKEN",
		"GITHUB_TOKEN",
		"GH_TOKEN",
		"NPM_TOKEN",
		"DATABASE_PASSWORD",
		"MYSQL_PWD",
		"DB_PASS",
		"MYSECRET",
		"NONSECRET",
		"CLIENT_SECRET",
		"HF_TOKEN",
		"GOOGLE_APPLICATION_CREDENTIALS",
	}
	keep := []string{
		"PWD",
		"OLDPWD",
		"PATH",
		"HOME",
		"USER",
		"SHELL",
		"TERM",
		"LANG",
		"SSH_AUTH_SOCK",
		"TOKENIZERS_PARALLELISM",
		"GOPATH",
		"GOCACHE",
		"AWS_PROFILE",
		"AWS_DEFAULT_REGION",
		"http_proxy",
		"SECRETARY",
		"BYPASS",
		"KUBECONFIG",
		"GIT_ASKPASS",
		"",
	}
	for _, name := range drop {
		if !secretLikeEnvName(name) {
			t.Fatalf("expected %q to be secret-like", name)
		}
	}
	for _, name := range keep {
		if secretLikeEnvName(name) {
			t.Fatalf("expected %q to be kept", name)
		}
	}
}

func TestCommandEnvDropsSecretLikeNamesOnlyWhenAsked(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-test-secret-value")
	t.Setenv("GITHUB_TOKEN", "ghp_test")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent.sock")
	t.Setenv("TOKENIZERS_PARALLELISM", "false")
	t.Setenv("USER", "tester")

	ws := t.TempDir()
	off := commandEnv(ws, "", false, nil)
	if !envHas(off, "OPENAI_API_KEY", "sk-test-secret-value") || !envHas(off, "GITHUB_TOKEN", "ghp_test") {
		t.Fatalf("default command env should keep secret-like variables: %v", off)
	}
	if !envHas(off, "SSH_AUTH_SOCK", "/tmp/agent.sock") || !envHas(off, "TOKENIZERS_PARALLELISM", "false") {
		t.Fatalf("default command env should keep ordinary variables: %v", off)
	}

	on := commandEnv(ws, "", true, nil)
	if envHasKey(on, "OPENAI_API_KEY") || envHasKey(on, "GITHUB_TOKEN") {
		t.Fatalf("secret-like variables should be dropped: %v", on)
	}
	for _, key := range []string{"SSH_AUTH_SOCK", "TOKENIZERS_PARALLELISM", "USER", "PATH", "PWD"} {
		if !envHasKey(on, key) {
			t.Fatalf("expected %s to remain when secrets are dropped: %v", key, on)
		}
	}
	if !envHas(on, "PWD", ws) {
		t.Fatalf("PWD should still be the workspace: %v", on)
	}
}

func TestCommandEnvKeepsVirtualHomeWhenSecretsDropped(t *testing.T) {
	realHome := Canonical(t.TempDir())
	if err := os.MkdirAll(filepath.Join(realHome, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	vhome := Canonical(t.TempDir())
	ws := filepath.Join(realHome, "proj")
	t.Setenv("HOME", realHome)
	t.Setenv("USERPROFILE", realHome)
	t.Setenv("OPENAI_API_KEY", "sk-test-secret-value")

	env := commandEnv(ws, vhome, true, nil)
	if !envHas(env, "HOME", vhome) {
		t.Fatalf("virtual HOME should stay set: %v", env)
	}
	if envHasKey(env, "OPENAI_API_KEY") {
		t.Fatalf("API key should be dropped: %v", env)
	}
	if envHasKey(env, "GOPATH") {
		t.Fatalf("GOPATH should not point at the hidden home: %v", env)
	}
	visible := commandEnv(realHome, vhome, true, nil)
	if !envHas(visible, "GOPATH", filepath.Join(realHome, "go")) {
		t.Fatalf("GOPATH should remain when the workspace is the home: %v", visible)
	}
}

func TestSandboxHideSecretsDefaultOff(t *testing.T) {
	t.Setenv("GEMINI_HANDS_SANDBOX_HIDE_SECRETS", "")
	rt := New(1000, t.TempDir())
	if rt.SandboxHideSecrets() {
		t.Fatal("secret hiding should be off by default")
	}
	t.Setenv("GEMINI_HANDS_SANDBOX_HIDE_SECRETS", "1")
	rt = New(1000, t.TempDir())
	if !rt.SandboxHideSecrets() {
		t.Fatal("GEMINI_HANDS_SANDBOX_HIDE_SECRETS=1 should enable the option")
	}
	rt.SetSandboxHideSecrets(false)
	if rt.SandboxHideSecrets() {
		t.Fatal("SetSandboxHideSecrets(false) should clear the option")
	}
}

func TestHideSecretsDoesNotFilterEnvWhenSandboxInactive(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-test-secret-value")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent.sock")
	rt := New(2000, t.TempDir())
	t.Cleanup(func() { rt.KillAll() })
	rt.SetSandbox(false)
	rt.SetSandboxHideSecrets(true)
	if rt.SandboxActive() {
		t.Fatal("sandbox should be inactive")
	}
	envCmd := "printenv OPENAI_API_KEY; printenv SSH_AUTH_SOCK"
	if stdruntime.GOOS == "windows" {
		envCmd = "echo %OPENAI_API_KEY% && echo %SSH_AUTH_SOCK%"
	}
	text, err := RunCommand(rt, rt.Session("nosb"), envCmd, false, 5000, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "sk-test-secret-value") || !strings.Contains(text, "/tmp/agent.sock") {
		t.Fatalf("inactive sandbox should not filter env: %s", text)
	}
}

func envHas(env []string, key, val string) bool {
	for _, kv := range env {
		if kv == key+"="+val {
			return true
		}
	}
	return false
}

func envHasKey(env []string, key string) bool {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return true
		}
	}
	return false
}
