package main

import (
	"path/filepath"
	"strings"
)

type cleanupOptions struct {
	target          string
	services, force bool
}
type conflictCleanupReport struct {
	ProxyChanged bool
	Closed       []string
	Remaining    string
	Err          error
}

type conflictCleanupResult struct {
	autoStart bool
	report    conflictCleanupReport
}

func sameOrInsideDir(dir, filePath string) bool {
	if dir == "" || filePath == "" {
		return false
	}
	cleanDir := filepath.Clean(strings.ReplaceAll(strings.TrimSpace(dir), `\`, "/"))
	cleanFile := filepath.Clean(strings.ReplaceAll(strings.TrimSpace(filePath), `\`, "/"))
	return strings.EqualFold(filepath.Dir(cleanFile), cleanDir)
}

func shouldSkipConflictProcess(pid, selfPID uint32, exePath, selfDir string) bool {
	if pid == 0 || pid == selfPID {
		return true
	}
	return sameOrInsideDir(selfDir, exePath)
}

func conflictActionLabel(conflict string, withContinue bool) string {
	base := "Закрыть ВПН / Zapret"
	switch {
	case strings.Contains(conflict, "Zapret"):
		base = "Закрыть Zapret"
	case strings.Contains(conflict, "GoodbyeDPI"):
		base = "Закрыть GoodbyeDPI"
	case strings.Contains(conflict, "ByeDPI"):
		base = "Закрыть ByeDPI"
	case strings.Contains(conflict, "прокси"):
		base = "Отключить системный прокси"
	case strings.Contains(conflict, "ВПН"):
		base = "Закрыть сторонний ВПН"
	}
	if withContinue {
		return base + " и продолжить"
	}
	return base
}
