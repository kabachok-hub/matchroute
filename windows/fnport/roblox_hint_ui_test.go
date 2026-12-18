package main

import (
	"strings"
	"testing"

	"gioui.org/widget"
)

func TestRobloxAssetsHintOnlyForSelectedRoblox(t *testing.T) {
	var cv connectionView
	cv.gameChecks = make([]widget.Bool, len(gamePresets))
	set := func(id string, value bool) {
		t.Helper()
		for i, game := range gamePresets {
			if game.ID == id {
				cv.gameChecks[i].Value = value
				return
			}
		}
		t.Fatalf("no game preset: %s", id)
	}
	set("valorant", true)
	if hint := cv.robloxAssetsHint(); hint != "" {
		t.Fatalf("Roblox hint for another game: %q", hint)
	}
	set("roblox", true)
	hint := cv.robloxAssetsHint()
	for _, want := range []string{"не подтверждает", "аватаров и текстур", "другом плейсе", "status.roblox.com"} {
		if !strings.Contains(hint, want) {
			t.Fatalf("missing %q in %q", want, hint)
		}
	}
	cv.allIPv4.Value = true
	if hint := cv.robloxAssetsHint(); hint != "" {
		t.Fatalf("Roblox hint outside selective mode: %q", hint)
	}
	cv.allIPv4.Value = false
	cv.gameChecks = nil
	if hint := cv.robloxAssetsHint(); hint != "" {
		t.Fatalf("Roblox hint without loaded selection: %q", hint)
	}
}
