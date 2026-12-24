//go:build unix

package runtime

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const pathMarker = "__GEMINI_HANDS_PATH__"

var (
	loginPathOnce   sync.Once
	cachedLoginPath []string
)

func shellCommand(line string) *exec.Cmd {
	shell := "/bin/sh"
	if _, err := os.Stat("/bin/zsh"); err == nil {
		shell = "/bin/zsh"
	}
	return exec.Command(shell, "-c", line)
}

func setSysProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
}

func mergeEnvPath(base string) string {
	return mergePaths(base, loginPathEntries(), fallbackPathEntries())
}

func decodeConsoleOutput(raw []byte) string {
	return string(raw)
}

func loginPathEntries() []string {
	if os.Getenv("GEMINI_HANDS_NO_LOGIN_PATH") == "1" {
		return nil
	}
	loginPathOnce.Do(func() {
		shell := detectProbeShell()
		base := filepath.Base(shell)
		probeCmd := "printf '%s%s%s' '" + pathMarker + "' \"$PATH\" '" + pathMarker + "'"
		var raw string
		if base == "zsh" || base == "bash" {
			raw = probeShellPath(shell, []string{"-ilc", probeCmd}, 3*time.Second)
			if raw == "" {
				raw = probeShellPath(shell, []string{"-lc", probeCmd}, 1*time.Second)
			}
		} else {
			raw = probeShellPath(shell, []string{"-lc", probeCmd}, 1*time.Second)
		}
		if raw != "" {
			cachedLoginPath = filepath.SplitList(raw)
		}
	})
	return cachedLoginPath
}

func detectProbeShell() string {
	if sh := strings.TrimSpace(os.Getenv("SHELL")); filepath.IsAbs(sh) {
		base := filepath.Base(sh)
		if (base == "zsh" || base == "bash") && isExecutableFile(sh) {
			return sh
		}
	}
	for _, candidate := range []string{"/bin/zsh", "/bin/bash", "/bin/sh"} {
		if isExecutableFile(candidate) {
			return candidate
		}
	}
	return "/bin/sh"
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

func probeShellPath(shell string, args []string, timeout time.Duration) string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, args...)
	var stdoutBuf bytes.Buffer
	cmd.Stdin = nil
	cmd.Stderr = io.Discard
	cmd.Stdout = &stdoutBuf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 200 * time.Millisecond
	_ = cmd.Run()
	return extractMarkedPath(stdoutBuf.String())
}

func extractMarkedPath(output string) string {
	start := strings.Index(output, pathMarker)
	if start < 0 {
		return ""
	}
	rest := output[start+len(pathMarker):]
	end := strings.Index(rest, pathMarker)
	if end < 0 {
		return ""
	}
	return strings.Trim(rest[:end], "\r\n")
}

func fallbackPathEntries() []string {
	candidates := []string{
		"/opt/homebrew/bin",
		"/opt/homebrew/sbin",
		"/usr/local/bin",
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, "go", "bin"),
			filepath.Join(home, ".cargo", "bin"),
		)
	}
	var dirs []string
	for _, dir := range candidates {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

func isMinimalSystemPath(p string) bool {
	if strings.TrimSpace(p) == "" {
		return true
	}
	for _, seg := range filepath.SplitList(p) {
		if seg == "" {
			continue
		}
		switch seg {
		case "/usr/bin", "/bin", "/usr/sbin", "/sbin":
		default:
			return false
		}
	}
	return true
}

func mergePaths(base string, loginEntries, fallback []string) string {
	baseEntries := filepath.SplitList(base)
	var ordered [][]string
	if isMinimalSystemPath(base) {
		ordered = [][]string{loginEntries, baseEntries, fallback}
	} else {
		ordered = [][]string{baseEntries, loginEntries, fallback}
	}
	seen := make(map[string]struct{})
	var merged []string
	for _, group := range ordered {
		for _, entry := range group {
			if entry == "" {
				continue
			}
			if _, ok := seen[entry]; ok {
				continue
			}
			seen[entry] = struct{}{}
			merged = append(merged, entry)
		}
	}
	return strings.Join(merged, string(os.PathListSeparator))
}
