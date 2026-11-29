//go:build !windows

package main

import (
	"errors"
	"os/exec"
)

func connectionHideWindow(cmd *exec.Cmd) {}

func flushDNSCache() error {
	return errors.New("очистка кэша DNS поддерживается только на Windows")
}
