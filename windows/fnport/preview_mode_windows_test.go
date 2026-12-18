//go:build windows

package main

import (
	"strings"
	"testing"
)

func TestPrivatePreviewNoStartupTask(t *testing.T) {
	prev := privatePreview
	privatePreview = "on"
	defer func() { privatePreview = prev }()
	if task, err := installedStartupTask(); task != nil || err == nil || !strings.Contains(err.Error(), "предварительной") {
		t.Fatal("private preview may change installed app startup task")
	}
}
