package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrivatePreviewStateIsSeparated(t *testing.T) {
	previewRoot := filepath.Join(t.TempDir(), "portable", "preview-data")
	stableRoot := t.TempDir()
	t.Setenv("LOCALAPPDATA", stableRoot)
	t.Setenv("APPDATA", stableRoot)
	t.Setenv("XDG_CONFIG_HOME", stableRoot)
	t.Setenv("XDG_CACHE_HOME", stableRoot)
	prevMode, prevDir := privatePreview, privatePreviewDir
	t.Cleanup(func() { privatePreview, privatePreviewDir = prevMode, prevDir })
	privatePreviewDir = func() string { return previewRoot }

	privatePreview = ""
	stablePath := settingsBackupPath()
	stable := defaultSettings()
	stable.FakeTTL = 19
	if err := writeSettingsAtomic(stablePath, stable); err != nil {
		t.Fatal(err)
	}
	stableBefore, err := os.ReadFile(stablePath)
	if err != nil {
		t.Fatal(err)
	}
	if isPrivatePreview() || filepath.Dir(domainListsPath()) == previewRoot {
		t.Fatal("normal build routed to preview")
	}

	privatePreview = "on"
	if !isPrivatePreview() {
		t.Fatal("explicit preview flag not active")
	}
	for got, name := range map[string]string{
		settingsPath(): "matchroute.json", settingsBackupPath(): "settings-backup.json",
		warpStatePath(): "warp-freezes.json", warpEndpointPath(): "warp-endpoint.json",
		warpAdaptivePath(): "warp-adaptive.json", matchFile(): "matchroute-games.json",
		incidentPath(): "matchroute-check.json", domainListsPath(): "domain-lists.json",
	} {
		if got != filepath.Join(previewRoot, name) {
			t.Errorf("%s did not resolve inside private preview", name)
		}
	}
	if got := loadSettings(); got.FakeTTL != defaultSettings().FakeTTL {
		t.Fatal("empty preview restored settings from stable")
	}
	preview := defaultSettings()
	preview.FakeTTL = 8
	if err := preview.save(); err != nil {
		t.Fatal(err)
	}
	if got := loadSettings(); got.FakeTTL != preview.FakeTTL {
		t.Fatal("preview settings did not round-trip")
	}
	if _, err := subscriptionDeviceID(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(previewRoot, "subscription-device-id")); err != nil {
		t.Fatal("missing private device ID")
	}
	stableAfter, err := os.ReadFile(stablePath)
	if err != nil || string(stableAfter) != string(stableBefore) {
		t.Fatal("stable backup changed")
	}
	if _, err := os.Stat(filepath.Join(stableRoot, "fnport", "subscription-device-id")); !os.IsNotExist(err) {
		t.Fatal("shared device identity touched")
	}
}
