//go:build windows

package main

import (
	"context"
	"os/exec"
	"syscall"
	"time"
)

func connectionHideWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= 0x08000000 // CREATE_NO_WINDOW
}

func flushDNSCache() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ipconfig", "/flushdns")
	connectionHideWindow(cmd)
	return cmd.Run()
}
