//go:build !windows

package main

import (
	"os"
	"os/exec"
	"syscall"
)

func spawnDetachedSelf(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}
