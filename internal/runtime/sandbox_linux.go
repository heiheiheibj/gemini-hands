//go:build linux

package runtime

import (
	"context"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/luckfu/gemini-hands/internal/guard"
)

var (
	bwrapProbeOnce sync.Once
	cachedBwrapBin string
)

func sandboxAvailable() bool {
	if os.Getenv("GEMINI_HANDS_NO_SANDBOX") == "1" {
		return false
	}
	return usableBwrapPath() != ""
}

func usableBwrapPath() string {
	bwrapProbeOnce.Do(func() {
		bin, err := exec.LookPath("bwrap")
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin,
			"--ro-bind", "/", "/",
			"--dev", "/dev",
			"--proc", "/proc",
			"--tmpfs", "/tmp",
			"--die-with-parent",
			"--", "/bin/sh", "-c", "true",
		)
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		if cmd.Run() == nil {
			cachedBwrapBin = bin
		}
	})
	return cachedBwrapBin
}

func sandboxName() string {
	return "bwrap"
}

func wrapSandboxCommand(cmd *exec.Cmd, workspace, sandboxHome string, extraRO, auditDenied []string, hideSecrets bool, workspaces ...string) (*exec.Cmd, error) {
	bin := usableBwrapPath()
	if bin == "" {
		return cmd, nil
	}
	home, _ := os.UserHomeDir()
	deny := append([]string{}, guard.SensitiveRoots()...)
	deny = append(deny, personalDenyPaths(home, workspace)...)
	for _, w := range workspaces {
		deny = append(deny, personalDenyPaths(home, w)...)
	}

	var masks []bwrapMask
	// 1. Mask sensitive roots (incl. ~/.ssh) and personal directories.
	masks = append(masks, collectBwrapMasks(workspace, deny, os.Stat)...)
	// 2. Re-expose only safe ~/.ssh config/known_hosts files read-only.
	masks = append(masks, collectBwrapReadOnly(workspace, safeSSHFiles(home), os.Stat)...)
	// 3. Apply explicit user --sandbox-ro paths as read-only binds.
	masks = append(masks, collectBwrapReadOnly(workspace, extraRO, os.Stat)...)
	// 4. Mask audit log last so it stays hidden even under --sandbox-ro.
	masks = append(masks, collectBwrapMasks(workspace, auditDenied, os.Stat)...)

	var tail []string
	if len(cmd.Args) > 1 {
		tail = cmd.Args[1:]
	}
	hideHome := ""
	if hideSecrets {
		hideHome, _ = os.UserHomeDir()
	}
	args := buildBwrapArgs(workspace, sandboxHome, hideHome, masks, cmd.Path, tail, workspaces...)
	return exec.Command(bin, args...), nil
}
