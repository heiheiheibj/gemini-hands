//go:build windows

package main

import (
	"os"
	"os/exec"
	"syscall"
)

const restartCreateNoWindow = 0x08000000

func spawnDetachedSelf(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: restartCreateNoWindow,
	}
	return cmd.Start()
}
