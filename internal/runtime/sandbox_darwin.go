//go:build darwin

package runtime

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/luckfu/gemini-hands/internal/guard"
)

const sandboxExecPath = "/usr/bin/sandbox-exec"

var (
	seatbeltProbeMu sync.Mutex
	seatbeltProbed  bool
	seatbeltUsable  bool
)

func resetSeatbeltProbe() {
	seatbeltProbeMu.Lock()
	seatbeltProbed = false
	seatbeltUsable = false
	seatbeltProbeMu.Unlock()
}

func sandboxAvailable() bool {
	if os.Getenv("GEMINI_HANDS_NO_SANDBOX") == "1" {
		return false
	}
	seatbeltProbeMu.Lock()
	defer seatbeltProbeMu.Unlock()
	if seatbeltProbed {
		return seatbeltUsable
	}
	seatbeltProbed = true
	info, err := os.Stat(sandboxExecPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		seatbeltUsable = false
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sandboxExecPath, "-p", "(version 1)\n(allow default)\n", "/bin/sh", "-c", "true")
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	seatbeltUsable = cmd.Run() == nil
	return seatbeltUsable
}

func sandboxName() string {
	return "seatbelt"
}

func wrapSandboxCommand(cmd *exec.Cmd, workspace, sandboxHome string, extraRO, auditDenied []string, hideSecrets bool, workspaces ...string) (*exec.Cmd, error) {
	home, _ := os.UserHomeDir()
	deny := append([]string{}, seatbeltSensitivePaths()...)
	deny = append(deny, personalDenyPaths(home, workspace)...)
	for _, w := range workspaces {
		deny = append(deny, personalDenyPaths(home, w)...)
	}
	hideHome := ""
	if hideSecrets {
		hideHome = home
	}

	profile := seatbeltProfile(seatbeltOptions{
		Workspace:         workspace,
		Workspaces:        workspaces,
		SandboxHome:       sandboxHome,
		TempDirs:          defaultTempDirs(),
		DenyPaths:         deny,
		SSHMetaDirs:       sshDirPaths(home),
		AllowReadLiterals: safeSSHFiles(home),
		AllowReadSubpaths: extraRO,
		AuditDenied:       auditDenied,
		HideHome:          hideHome,
	})
	args := make([]string, 0, len(cmd.Args)+2)
	args = append(args, "-p", profile, cmd.Path)
	if len(cmd.Args) > 1 {
		args = append(args, cmd.Args[1:]...)
	}
	return exec.Command(sandboxExecPath, args...), nil
}

func defaultTempDirs() []string {
	raws := []string{"/private/tmp", os.TempDir()}
	var out []string
	seen := map[string]struct{}{}
	for _, raw := range raws {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		clean := Canonical(raw)
		if clean == "" || clean == "/" {
			continue
		}
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}

func seatbeltSensitivePaths() []string {
	paths := guard.SensitiveRoots()
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		keychains := filepath.Join(home, "Library", "Keychains")
		paths = append(paths, keychains, Canonical(keychains))
	}
	return paths
}
