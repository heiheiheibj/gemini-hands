package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadMissingFile(t *testing.T) {
	t.Setenv("GEMINI_HANDS_HOME", t.TempDir())
	_, err := Load()
	if err != ErrNotFound {
		t.Fatalf("got %v", err)
	}
}

func TestParseWorkspaceAndRejectBadPort(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg, err := Parse([]byte(`{"connect":"local","workspace":"~","listenPort":7676,"holdMs":45000}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workspace != home {
		t.Fatalf("workspace %s, want %s", cfg.Workspace, home)
	}
	if _, err := Parse([]byte(`{"listenPort":0}`)); err == nil {
		t.Fatal("port 0 should fail")
	}
	if _, err := Parse([]byte(`{"connect":"public"}`)); err == nil {
		t.Fatal("public mode without a URL should fail")
	}
}

func TestDefaultsUseHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg, err := Defaults()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workspace != home || cfg.ListenPort != DefaultPort || cfg.HoldMs != DefaultHold {
		t.Fatalf("%+v", cfg)
	}
	if _, err := os.Stat(filepath.Join(home, "missing")); !os.IsNotExist(err) && err != nil {
		t.Fatal(err)
	}
}

func TestExpandWorkspaceWindowsEnvQuotesAndDollarDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	gotPercent, err := ExpandWorkspace(`%USERPROFILE%/Desktop`)
	if err != nil {
		t.Fatalf("ExpandWorkspace percent var failed: %v", err)
	}
	if gotPercent != filepath.Join(home, "Desktop") {
		t.Fatalf("got %q, want %q", gotPercent, filepath.Join(home, "Desktop"))
	}

	gotQuoted, err := ExpandWorkspace(`"` + filepath.Join(home, "work") + `"`)
	if err != nil {
		t.Fatalf("ExpandWorkspace quoted path failed: %v", err)
	}
	if gotQuoted != filepath.Join(home, "work") {
		t.Fatalf("got %q, want %q", gotQuoted, filepath.Join(home, "work"))
	}

	// Unset $variables must stay intact so folders like $shared or C$ are not corrupted.
	dollarDir := filepath.Join(home, "$shared_unset_dir")
	gotDollar, err := ExpandWorkspace(dollarDir)
	if err != nil {
		t.Fatalf("ExpandWorkspace dollar dir failed: %v", err)
	}
	if gotDollar != dollarDir {
		t.Fatalf("dollar dir corrupted: got %q, want %q", gotDollar, dollarDir)
	}
}

func TestParseWorkspacesAndCompat(t *testing.T) {
	home := t.TempDir()
	extra := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	raw, err := json.Marshal(map[string]any{
		"connect":    "local",
		"workspace":  "~",
		"workspaces": []string{extra, "~", extra},
		"listenPort": 7676,
		"holdMs":     45000,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workspace != home {
		t.Fatalf("workspace %s, want %s", cfg.Workspace, home)
	}
	if len(cfg.Workspaces) != 1 || cfg.Workspaces[0] != extra {
		t.Fatalf("workspaces %#v, want [%s] after dedup of ~ (same as main) and duplicate", cfg.Workspaces, extra)
	}
	old, err := Parse([]byte(`{"connect":"local","listenPort":7676}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(old.Workspaces) != 0 {
		t.Fatalf("old config must have empty Workspaces, got %#v", old.Workspaces)
	}
	if _, err := Parse([]byte(`{"connect":"local","workspaces":["relative/path"]}`)); err == nil {
		t.Fatal("relative workspace must fail")
	}
}

func TestToJSONIncludesWorkspaces(t *testing.T) {
	cfg := Config{Connect: "local", ListenPort: 7676, HoldMs: 45000, Workspace: "D:\\", Workspaces: []string{"G:\\"}}
	m := cfg.ToJSON()
	v, ok := m["workspaces"].([]string)
	if !ok || len(v) != 1 || v[0] != "G:\\" {
		t.Fatalf("workspaces %#v", m["workspaces"])
	}
	cfg.Workspaces = nil
	if _, ok := cfg.ToJSON()["workspaces"]; ok {
		t.Fatal("empty workspaces should be omitted")
	}
}
