package main

import (
	"path/filepath"
	"strings"
)

type cleanupOptions struct {
	adapter         string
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
	target    string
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

func specificConflict(target string) string {
	switch strings.ToLower(target) {
	case "впн «happ-default-tun»":
		return "Happ"
	case "zapret (winws.exe)", "zapret (winws2.exe)":
		return "Zapret"
	}
	return ""
}

func cleanupLabel(target string, resume, force bool) string {
	name := specificConflict(target)
	if name == "" {
		return conflictActionLabel(target, resume)
	}
	text := "Остановить " + name
	if name == "Zapret" && force {
		text = "Завершить Zapret"
	}
	if resume {
		text += " и продолжить"
	}
	return text
}

func (k *checker) refreshConflict(old, current string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.auto.Running || old == "" || k.auto.Result == nil || k.auto.Result.Conflict != old || old == current {
		return
	}
	if current == "" {
		k.auto.Result = nil
		return
	}
	k.auto.Result = &autoSetupResult{Conflict: current, Headline: "Обнаружен ещё один конфликт — " + current}
}
