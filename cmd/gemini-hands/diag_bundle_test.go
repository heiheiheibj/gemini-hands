package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiagBundleRedactsSecretsAndWritesFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")

	cfgJSON := `{"connect":"local","listenPort":7676,"workspace":"` + strings.ReplaceAll(home, `\`, `\\`) + `","ownerToken":"super-secret-123"}`
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	outFile := filepath.Join(t.TempDir(), "bundle.txt")
	var out, errOut bytes.Buffer
	code := runDiagBundle([]string{"--no-net", "--out", outFile}, &out, &errOut)
	if code != 0 {
		t.Fatalf("runDiagBundle failed code=%d stderr=%s", code, errOut.String())
	}
	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if strings.Contains(text, "super-secret-123") {
		t.Fatal("secret leaked into diag bundle")
	}
	if !strings.Contains(text, "***REDACTED***") || !strings.Contains(text, "Gemini Hands 脱敏诊断包") {
		t.Fatalf("unexpected bundle content:\n%s", text)
	}
}
