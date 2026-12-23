//go:build windows

package runtime

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

const createNoWindow = 0x08000000

var (
	kernel32DLL             = windows.NewLazySystemDLL("kernel32.dll")
	procMultiByteToWideChar = kernel32DLL.NewProc("MultiByteToWideChar")
)

func shellCommand(line string) *exec.Cmd {
	shell := os.Getenv("ComSpec")
	if shell == "" {
		shell = "cmd.exe"
	}
	// Pass the raw command line via SysProcAttr.CmdLine with `/S /C "..."` so Go's
	// CommandLineToArgvW escaping never corrupts embedded double quotes (e.g.
	// `findstr "FAIL"`, `git commit -m "msg"`, or quoted paths with spaces).
	cmd := exec.Command(shell)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
		CmdLine:       `"` + shell + `" /S /C "` + line + `"`,
	}
	return cmd
}

func setSysProcAttr(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= createNoWindow
}

func killProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	k := exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(cmd.Process.Pid))
	k.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	_ = k.Run()
	_ = cmd.Process.Kill()
}

func mergeEnvPath(base string) string { return base }

// decodeConsoleOutput converts non-UTF-8 Windows ANSI/OEM codepage output (e.g.
// GBK/CP936 on Chinese Windows) into valid UTF-8 using Win32 MultiByteToWideChar.
func decodeConsoleOutput(raw []byte) string {
	if len(raw) == 0 || utf8.Valid(raw) {
		return string(raw)
	}
	// CP_ACP = 0 uses the system default ANSI code page (CP936/GBK on zh-CN Windows).
	const cpACP = 0
	n, _, _ := procMultiByteToWideChar.Call(
		cpACP,
		0,
		uintptr(unsafe.Pointer(&raw[0])),
		uintptr(len(raw)),
		0,
		0,
	)
	if n == 0 {
		return string(raw)
	}
	buf := make([]uint16, n)
	written, _, _ := procMultiByteToWideChar.Call(
		cpACP,
		0,
		uintptr(unsafe.Pointer(&raw[0])),
		uintptr(len(raw)),
		uintptr(unsafe.Pointer(&buf[0])),
		n,
	)
	if written == 0 {
		return string(raw)
	}
	return syscall.UTF16ToString(buf[:written])
}
