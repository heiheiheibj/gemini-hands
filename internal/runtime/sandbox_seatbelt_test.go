//go:build !windows

package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeatbeltProfileAllowsExtraWorkspace(t *testing.T) {
	extra := Canonical("/work/extra")
	profile := seatbeltProfile(seatbeltOptions{
		Workspace:  "/work/main",
		Workspaces: []string{"/work/extra"},
	})
	if !strings.Contains(profile, `(subpath "`+sbplString(extra)+`")`) {
		t.Fatalf("extra workspace must be writable (want subpath %s):\n%s", extra, profile)
	}
}

func TestSeatbeltProfileA1VirtualHomeAndSSH(t *testing.T) {
	vhome := "/tmp/sb-home-123"
	canonVhome := Canonical(vhome)
	profile := seatbeltProfile(seatbeltOptions{
		Workspace:         "/work/demo",
		SandboxHome:       vhome,
		TempDirs:          []string{"/tmp"},
		DenyPaths:         []string{"/home/me/.ssh", "/home/me/.gnupg", "/home/me/Documents", "/home/me/Library/Keychains"},
		SSHMetaDirs:       []string{"/home/me/.ssh"},
		AllowReadLiterals: []string{"/home/me/.ssh/config", "/home/me/.ssh/known_hosts"},
		AllowReadSubpaths: []string{"/home/me/.custom_tool"},
		AuditDenied:       []string{"/home/me/.custom_tool/audit.jsonl"},
	})
	for _, want := range []string{
		"(deny file-write*)",
		`(subpath "/work/demo")`,
		`(subpath "` + canonVhome + `")`,
		`(deny file-write* (subpath "` + canonVhome + `/.ssh"))`,
		`(literal "/home/me/.ssh")`,
		`(literal "/home/me/.ssh/config")`,
		`(literal "/home/me/.ssh/known_hosts")`,
		`(subpath "/home/me/.custom_tool")`,
	} {
		if !strings.Contains(profile, want) {
			t.Fatalf("missing %q in profile:\n%s", want, profile)
		}
	}

	denySSHAt := strings.Index(profile, "(deny file-read* file-write*\n")
	metaAt := strings.Index(profile, "(allow file-read-metadata\n")
	allowLitAt := strings.Index(profile, "(allow file-read*\n")
	roSubAt := strings.LastIndex(profile, "(allow file-read*\n")
	auditDenyAt := strings.LastIndex(profile, "(deny file-read* file-write*\n")
	if denySSHAt < 0 || metaAt < denySSHAt || allowLitAt < metaAt || roSubAt < allowLitAt || auditDenyAt < roSubAt {
		t.Fatalf("unexpected SBPL rule ordering:\n%s", profile)
	}
	if !strings.Contains(profile[auditDenyAt:], "/home/me/.custom_tool/audit.jsonl") {
		t.Fatalf("audit denial must be in the final deny block:\n%s", profile)
	}
}

func TestPersonalDenyPathsAndSafeSSHFiles(t *testing.T) {
	home := Canonical(t.TempDir())
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config", "known_hosts", "id_ed25519", "id_rsa"} {
		if err := os.WriteFile(filepath.Join(sshDir, name), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	safe := safeSSHFiles(home)
	joined := strings.Join(safe, "\n")
	if !strings.Contains(joined, filepath.Join(sshDir, "config")) || !strings.Contains(joined, filepath.Join(sshDir, "known_hosts")) {
		t.Fatalf("expected config and known_hosts in safeSSHFiles, got %v", safe)
	}
	if strings.Contains(joined, "id_ed25519") || strings.Contains(joined, "id_rsa") {
		t.Fatalf("private keys must never appear in safeSSHFiles, got %v", safe)
	}

	docsProject := filepath.Join(home, "Documents", "proj")
	denyForDocs := personalDenyPaths(home, docsProject)
	for _, p := range denyForDocs {
		if filepath.Base(p) == "Documents" {
			t.Fatalf("Documents should not be denied when workspace is inside it: %v", denyForDocs)
		}
	}
	denyForOther := personalDenyPaths(home, filepath.Join(home, "code"))
	hasDocs, hasZshHist := false, false
	for _, p := range denyForOther {
		switch filepath.Base(p) {
		case "Documents":
			hasDocs = true
		case ".zsh_history":
			hasZshHist = true
		}
	}
	if !hasDocs || !hasZshHist {
		t.Fatalf("expected Documents and .zsh_history in personalDenyPaths, got %v", denyForOther)
	}
}

func TestPrepareSandboxHomeAndEnvOverrides(t *testing.T) {
	realHome := Canonical(t.TempDir())
	if err := os.MkdirAll(filepath.Join(realHome, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(realHome, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realHome, ".gitconfig"), []byte("[user]\n\tname = Ada\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realHome, ".ssh", "config"), []byte("Host demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realHome, ".ssh", "id_rsa"), []byte("PRIVATE\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	vhome, err := prepareSandboxHome(realHome)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(vhome) })

	if data, err := os.ReadFile(filepath.Join(vhome, ".gitconfig")); err != nil || !strings.Contains(string(data), "Ada") {
		t.Fatalf("projected .gitconfig missing: %q %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(vhome, ".ssh", "config")); err != nil || !strings.Contains(string(data), "Host demo") {
		t.Fatalf("projected .ssh/config missing: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(vhome, ".ssh", "id_rsa")); !os.IsNotExist(err) {
		t.Fatalf("private key must NOT be copied to virtual home: %v", err)
	}

	env := sandboxEnvOverrides(realHome, vhome, filepath.Join(realHome, "proj"), map[string]string{"PATH": "/usr/bin"}, false, nil)
	if env["HOME"] != vhome || env["XDG_CACHE_HOME"] != filepath.Join(vhome, ".cache") || env["GOPATH"] != filepath.Join(realHome, "go") {
		t.Fatalf("unexpected sandboxEnvOverrides: %#v", env)
	}

	hidden := sandboxEnvOverrides(realHome, vhome, filepath.Join(realHome, "proj"), map[string]string{"PATH": "/usr/bin"}, true, nil)
	if _, ok := hidden["GOPATH"]; ok {
		t.Fatalf("GOPATH should not point into a hidden home: %#v", hidden)
	}
	allowed := sandboxEnvOverrides(realHome, vhome, filepath.Join(realHome, "proj"), map[string]string{"PATH": "/usr/bin"}, true, []string{filepath.Join(realHome, "go")})
	if allowed["GOPATH"] != filepath.Join(realHome, "go") {
		t.Fatalf("GOPATH under --sandbox-ro should stay visible: %#v", allowed)
	}
	wsIsHome := sandboxEnvOverrides(realHome, vhome, realHome, map[string]string{}, true, nil)
	if wsIsHome["GOPATH"] != filepath.Join(realHome, "go") {
		t.Fatalf("GOPATH should stay when the workspace is the home: %#v", wsIsHome)
	}
}

func TestSeatbeltProfileHidesHomeExceptWorkspaceAndAllowances(t *testing.T) {
	vhome := "/tmp/sb-home-123"
	profile := seatbeltProfile(seatbeltOptions{
		Workspace:         "/home/me/proj",
		SandboxHome:       vhome,
		TempDirs:          []string{"/tmp"},
		DenyPaths:         []string{"/home/me/.ssh", "/home/me/.gnupg"},
		SSHMetaDirs:       []string{"/home/me/.ssh"},
		AllowReadLiterals: []string{"/home/me/.ssh/config", "/home/me/.ssh/known_hosts"},
		AllowReadSubpaths: []string{"/home/me/.myapp"},
		AuditDenied:       []string{"/home/me/proj/audit.jsonl"},
		HideHome:          "/home/me",
	})
	homeDeny := strings.Index(profile, "(subpath \"/home/me\")")
	if homeDeny < 0 {
		t.Fatalf("missing home deny:\n%s", profile)
	}
	rest := profile[homeDeny:]
	wsAllow := strings.Index(rest, "(subpath \"/home/me/proj\")")
	sshAllow := strings.Index(rest, "(literal \"/home/me/.ssh/config\")")
	roAllow := strings.Index(rest, "(subpath \"/home/me/.myapp\")")
	auditDeny := strings.LastIndex(rest, "/home/me/proj/audit.jsonl")
	if wsAllow < 0 || sshAllow < wsAllow || roAllow < sshAllow || auditDeny < roAllow {
		t.Fatalf("home deny must precede workspace, ssh, and sandbox-ro allows, with audit last:\n%s", profile)
	}
	unlinkAt := strings.LastIndex(profile, `(deny file-write-unlink (literal "/home/me/proj"))`)
	if unlinkAt < homeDeny+wsAllow {
		t.Fatalf("workspace unlink deny must follow the workspace reopen:\n%s", profile)
	}
	if !strings.Contains(profile, "(subpath \"/home/me/.ssh\")") {
		t.Fatalf("ssh private-key directory must stay denied:\n%s", profile)
	}

	same := seatbeltProfile(seatbeltOptions{
		Workspace: "/home/me",
		HideHome:  "/home/me",
		DenyPaths: []string{"/home/me/.ssh"},
	})
	if strings.Contains(same, "(deny file-read* file-write*\n    (subpath \"/home/me\"))") {
		t.Fatalf("workspace that is the home must not be denied wholesale:\n%s", same)
	}
	parent := seatbeltProfile(seatbeltOptions{
		Workspace: "/home",
		HideHome:  "/home/me",
	})
	if strings.Contains(parent, "(subpath \"/home/me\")") {
		t.Fatalf("workspace that contains the home must not hide it:\n%s", parent)
	}

	insideVHome := "/home/me/.cache/sb"
	withVHome := seatbeltProfile(seatbeltOptions{
		Workspace:   "/home/me/proj",
		SandboxHome: insideVHome,
		HideHome:    "/home/me",
	})
	vDeny := strings.Index(withVHome, "(subpath \"/home/me\")")
	vAllow := strings.LastIndex(withVHome, "(subpath \""+Canonical(insideVHome)+"\")")
	if vDeny < 0 || vAllow < vDeny || !strings.Contains(withVHome[vAllow:], `(deny file-write* (subpath "`+Canonical(insideVHome)+`/.ssh"))`) {
		t.Fatalf("virtual home inside the real home must be reopened and its .ssh kept read-only:\n%s", withVHome)
	}
}
