//go:build !windows

package runtime

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/luckfu/gemini-hands/internal/guard"
)

func TestBuildBwrapArgsOrderAndMasking(t *testing.T) {
	pinWSL(t, false)
	base := Canonical(t.TempDir())
	ws := filepath.Join(base, "ws")
	vhome := filepath.Join(base, "vhome")
	secretDir := filepath.Join(base, "secret-dir")
	secretFile := filepath.Join(base, "secret-file")
	auditFile := filepath.Join(ws, "audit.jsonl")
	missingFile := filepath.Join(base, "does-not-exist")

	for _, dir := range []string{ws, secretDir, filepath.Join(vhome, ".ssh")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{secretFile, auditFile} {
		if err := os.WriteFile(f, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	masks := collectBwrapMasks(ws, []string{
		secretDir,
		secretFile,
		auditFile,
		missingFile,
		ws,   // workspace itself must never be masked
		base, // ancestor of workspace must never be masked
	}, os.Stat)

	args := buildBwrapArgs(ws, vhome, "", masks, "/bin/sh", []string{"-c", "echo hi"})
	joined := strings.Join(args, "\x00")

	requiredPrefix := []string{
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
		"--setenv", "TMPDIR", "/tmp",
		"--bind", ws, ws,
		"--bind", vhome, vhome,
		"--setenv", "HOME", vhome,
		"--ro-bind", filepath.Join(vhome, ".ssh"), filepath.Join(vhome, ".ssh"),
		"--chdir", ws,
		"--die-with-parent",
	}
	if len(args) < len(requiredPrefix) || !reflect.DeepEqual(args[:len(requiredPrefix)], requiredPrefix) {
		t.Fatalf("unexpected prefix:\n got: %q\nwant: %q", args, requiredPrefix)
	}

	if !strings.Contains(joined, "--tmpfs\x00"+secretDir) {
		t.Fatalf("missing dir mask for %s: %q", secretDir, args)
	}
	if !strings.Contains(joined, "--ro-bind\x00/dev/null\x00"+secretFile) {
		t.Fatalf("missing file mask for %s: %q", secretFile, args)
	}
	if !strings.Contains(joined, "--ro-bind\x00/dev/null\x00"+auditFile) {
		t.Fatalf("missing audit file mask for %s: %q", auditFile, args)
	}
	if strings.Contains(joined, missingFile) {
		t.Fatalf("nonexistent path should not be mounted: %q", args)
	}
	if strings.Contains(joined+"\x00", "--tmpfs\x00"+ws+"\x00") || strings.Contains(joined+"\x00", "--tmpfs\x00"+base+"\x00") {
		t.Fatalf("workspace or ancestor should never be masked: %q", args)
	}

	wantSuffix := []string{"--", "/bin/sh", "-c", "echo hi"}
	if len(args) < len(wantSuffix) || !reflect.DeepEqual(args[len(args)-len(wantSuffix):], wantSuffix) {
		t.Fatalf("unexpected suffix:\n got: %q\nwant: %q", args, wantSuffix)
	}
	for _, flag := range args {
		if flag == "--new-session" || flag == "--unshare-pid" {
			t.Fatalf("unexpected isolating session/pid flag %q in %q", flag, args)
		}
	}
}

func TestBwrapSSHConfigOnlyOtherCredentialsMasked(t *testing.T) {
	pinWSL(t, false)
	base := Canonical(t.TempDir())
	home := filepath.Join(base, "home")
	keys := filepath.Join(base, "real-keys")
	ssh := filepath.Join(home, ".ssh")
	gnupg := filepath.Join(home, ".gnupg")
	customRO := filepath.Join(home, ".myapp")
	for _, dir := range []string{home, keys, gnupg, customRO} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(keys, ssh); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(keys, "config")
	known := filepath.Join(keys, "known_hosts")
	privKey := filepath.Join(keys, "id_rsa")
	audit := filepath.Join(customRO, "audit.jsonl")
	for _, f := range []struct{ p, c string }{
		{cfg, "Host 6000D\n"},
		{known, "known\n"},
		{privKey, "PRIVATE-KEY\n"},
		{audit, "AUDIT_SECRET\n"},
		{filepath.Join(gnupg, "secret"), "SECRET_GPG\n"},
	} {
		if err := os.WriteFile(f.p, []byte(f.c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("GEMINI_HANDS_HOME", "")
	t.Setenv("GEMINI_SPACE_HOME", "")

	if !guard.IsSensitive(filepath.Join(home, ".ssh", "id_rsa")) {
		t.Fatal("command guard must still treat ~/.ssh as sensitive")
	}

	var masks []bwrapMask
	masks = append(masks, collectBwrapMasks(home, guard.SensitiveRoots(), os.Stat)...)
	masks = append(masks, collectBwrapReadOnly(home, safeSSHFiles(home), os.Stat)...)
	masks = append(masks, collectBwrapReadOnly(home, []string{customRO}, os.Stat)...)
	masks = append(masks, collectBwrapMasks(home, []string{audit}, os.Stat)...)

	args := buildBwrapArgs(home, "", "", masks, "/bin/sh", []string{"-c", "true"})
	joined := strings.Join(args, "\x00")
	keyDir := Canonical(keys)
	if !strings.Contains(joined, "--tmpfs\x00"+keyDir) {
		t.Fatalf("ssh directory should be tmpfs-masked to hide private keys: %q", args)
	}
	if !strings.Contains(joined, "--ro-bind\x00"+Canonical(cfg)+"\x00"+Canonical(cfg)) {
		t.Fatalf("ssh config should be mounted read-only: %q", args)
	}
	if strings.Contains(joined, Canonical(privKey)) {
		t.Fatalf("private key must never be bind-mounted readable: %q", args)
	}
	if !strings.Contains(joined, "--ro-bind\x00"+Canonical(customRO)+"\x00"+Canonical(customRO)) {
		t.Fatalf("--sandbox-ro dir should be bind-mounted read-only: %q", args)
	}
	if !strings.Contains(joined, "--ro-bind\x00/dev/null\x00"+Canonical(audit)) {
		t.Fatalf("audit file inside --sandbox-ro should stay masked: %q", args)
	}
	roAt := strings.Index(joined, "--ro-bind\x00"+Canonical(customRO))
	auditAt := strings.Index(joined, "--ro-bind\x00/dev/null\x00"+Canonical(audit))
	if roAt < 0 || auditAt < roAt {
		t.Fatalf("audit mask must come after --sandbox-ro; args=%q", args)
	}
}

func TestBuildBwrapArgsWorkspaceUnderTmp(t *testing.T) {
	pinWSL(t, false)
	ws := Canonical("/tmp/gemini-hands-ws")
	args := buildBwrapArgs(ws, "", "", nil, "/bin/sh", []string{"-c", "pwd"})

	tmpIdx := -1
	bindIdx := -1
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--tmpfs" && args[i+1] == "/tmp" && tmpIdx == -1 {
			tmpIdx = i
		}
		if args[i] == "--bind" && args[i+1] == ws && bindIdx == -1 {
			bindIdx = i
		}
	}
	if tmpIdx < 0 || bindIdx < 0 || tmpIdx >= bindIdx {
		t.Fatalf("expected --tmpfs /tmp before --bind %s, got tmpIdx=%d bindIdx=%d args=%q", ws, tmpIdx, bindIdx, args)
	}
}

func TestBuildBwrapArgsHideHome(t *testing.T) {
	pinWSL(t, false)
	base, err := os.MkdirTemp("/var/tmp", "gh-hide-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	base = Canonical(base)
	home := filepath.Join(base, "home")
	ws := filepath.Join(home, "proj")
	token := filepath.Join(home, ".config", "app")
	sshConfig := filepath.Join(home, ".ssh", "config")
	audit := filepath.Join(ws, "audit.jsonl")
	for _, dir := range []string{ws, token, filepath.Dir(sshConfig)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(sshConfig, []byte("Host demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(audit, []byte("audit\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	masks := []bwrapMask{
		{path: token, kind: maskDir},
		{path: sshConfig, kind: maskReadOnly},
		{path: audit, kind: maskFile},
	}
	args := buildBwrapArgs(ws, "", home, masks, "/bin/sh", []string{"-c", "true"})
	joined := strings.Join(args, "\x00")
	homeAt := bwrapArgPair(args, "--tmpfs", home)
	bindAt := bwrapArgPair(args, "--bind", ws)
	if homeAt < 0 || bindAt < homeAt {
		t.Fatalf("expected --tmpfs %s before workspace bind, args=%q", home, args)
	}
	if strings.Contains(joined, "--tmpfs\x00"+token) {
		t.Fatalf("directory inside the hidden home should not be recreated: %q", args)
	}
	if !strings.Contains(joined, "--ro-bind\x00"+sshConfig+"\x00"+sshConfig) {
		t.Fatalf("ssh config inside the hidden home should stay read-only: %q", args)
	}
	if !strings.Contains(joined, "--ro-bind\x00/dev/null\x00"+audit) {
		t.Fatalf("audit file inside the workspace should stay masked: %q", args)
	}

	off := buildBwrapArgs(ws, "", "", masks, "/bin/sh", []string{"-c", "true"})
	if bwrapArgPair(off, "--tmpfs", home) >= 0 {
		t.Fatalf("hide home off should not tmpfs the home: %q", off)
	}
	if !strings.Contains(strings.Join(off, "\x00"), "--tmpfs\x00"+token) {
		t.Fatalf("hide home off should still mask the explicit directory: %q", off)
	}

	asHome := buildBwrapArgs(home, "", home, nil, "/bin/sh", []string{"-c", "true"})
	if bwrapArgPair(asHome, "--tmpfs", home) >= 0 {
		t.Fatalf("workspace that is the home must not be tmpfs-hidden: %q", asHome)
	}
	parent := buildBwrapArgs(base, "", home, nil, "/bin/sh", []string{"-c", "true"})
	if bwrapArgPair(parent, "--tmpfs", home) >= 0 {
		t.Fatalf("workspace that contains the home must not be tmpfs-hidden: %q", parent)
	}
}

func bwrapArgPair(args []string, flag, value string) int {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return i
		}
	}
	return -1
}

func TestBuildBwrapArgsHideHomeUnderWSLMnt(t *testing.T) {
	pinWSL(t, true)
	home := "/mnt/c/Users/me"
	ws := home + "/proj"
	args := buildBwrapArgs(ws, "", home, []bwrapMask{{path: home + "/.config", kind: maskDir}}, "/bin/sh", []string{"-c", "true"})
	joined := strings.Join(args, "\x00")
	if strings.Contains(joined, "--tmpfs\x00"+home) {
		t.Fatalf("home under /mnt should rely on the WSL /mnt tmpfs, args=%q", args)
	}
	mnt, bind := -1, -1
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--tmpfs" && args[i+1] == "/mnt" && mnt == -1 {
			mnt = i
		}
		if args[i] == "--bind" && args[i+1] == ws && bind == -1 {
			bind = i
		}
	}
	if mnt < 0 || bind < mnt {
		t.Fatalf("expected --tmpfs /mnt before workspace bind, args=%q", args)
	}
	if strings.Contains(joined, home+"/.config") {
		t.Fatalf("config dir under the WSL-hidden home should not be recreated: %q", args)
	}
}

func TestBuildBwrapArgsBindsExtraWorkspace(t *testing.T) {
	pinWSL(t, false)
	extra := Canonical("/work/extra")
	args := buildBwrapArgs("/work/main", "", "", nil, "/bin/sh", []string{"-c", "true"}, "/work/extra")
	joined := strings.Join(args, "\x00")
	if !strings.Contains(joined, "--bind\x00"+extra+"\x00"+extra) {
		t.Fatalf("extra workspace must be bound writable (want %s): %q", extra, args)
	}
}
