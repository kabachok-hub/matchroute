package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/YUNGSLXRD/fnport/windows/internal/fakes"
)

func TestPortablePresetRoundTripExcludesSecrets(t *testing.T) {
	if err := fakes.Ensure(fakesDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(fakesDir()) })
	src := defaultSettings()
	src.Adapter = "Ethernet"
	src.Theme = "light"
	src.Warp.PrivateKey = "super-secret-warp-key"
	src.Connection.Protocol = "vless"
	src.Connection.Config = json.RawMessage(`{"type":"vless","uuid":"secret-uuid"}`)
	src.Connection.SourceText = "vless://secret-uuid@host:443"
	src.Connection.YouTube = true
	src.Connection.BlockQUIC = true
	src.Connection.DirectSplitTLS = true
	src.Connection.AllIPv4 = true
	src.Connection.BypassGames = true
	src.Connection.BypassGameIDs = []string{"fortnite", "cs2"}
	src.Connection.Games = []string{"roblox", "valorant"}
	src.Connection.Domains = []string{"example.org"}
	src.Connection.Processes = []string{"browser.exe"}
	src.FakeTTL = 7

	data, err := marshalPortablePreset(src)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, secret := range []string{"super-secret-warp-key", "secret-uuid", "Ethernet", "light"} {
		if strings.Contains(text, secret) {
			t.Fatalf("exported preset leaked %q", secret)
		}
	}

	dst := defaultSettings()
	dst.Adapter = "KeepMe"
	dst.Theme = "dark"
	dst.Warp.PrivateKey = "keep-my-warp-key"
	dst.Connection.Config = json.RawMessage(`{"type":"trojan","password":"keep"}`)

	updated, err := applyPortablePreset(dst, data)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Adapter != "KeepMe" || updated.Theme != "dark" || updated.Warp.PrivateKey != "keep-my-warp-key" ||
		string(updated.Connection.Config) != `{"type":"trojan","password":"keep"}` {
		t.Fatal("preset import overwrote private connection or adapter fields")
	}
	if !updated.Connection.YouTube || !updated.Connection.BlockQUIC || !updated.Connection.DirectSplitTLS ||
		!updated.Connection.AllIPv4 || !updated.Connection.BypassGames ||
		!hasGameID(updated.Connection.BypassGameIDs, "cs2") || !hasGameID(updated.Connection.Games, "roblox") ||
		updated.FakeTTL != 7 {
		t.Fatalf("preset routing fields not imported: %+v", updated)
	}
}

func TestPortablePresetRejectsInvalidJSONOrVersion(t *testing.T) {
	if _, err := applyPortablePreset(defaultSettings(), []byte("{bad")); err == nil {
		t.Fatal("accepted invalid JSON")
	}
	if _, err := applyPortablePreset(defaultSettings(), []byte(`{"version":99}`)); err == nil {
		t.Fatal("accepted unsupported version")
	}
}
