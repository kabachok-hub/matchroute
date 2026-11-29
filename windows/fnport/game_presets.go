package main

import (
	"path/filepath"
	"strings"

	"github.com/YUNGSLXRD/fnport/windows/internal/qos"
	"github.com/YUNGSLXRD/fnport/windows/internal/vpn"
)

type gamePreset struct {
	ID         string
	Label      string
	Hint       string
	BypassOnly bool
	Processes  []string
	Domains    []string
}

var gamePresets = []gamePreset{
	{
		ID:         "fortnite",
		Label:      "Fortnite",
		Hint:       "Матчи Epic на AWS (UDP 9000–9999, 15000–15999)",
		BypassOnly: true,
		Processes: []string{
			"FortniteClient-Win64-Shipping.exe",
			"FortniteClient-Win64-Shipping_EAC_EOS.exe",
			"FortniteLauncher.exe",
		},
	},
	{
		ID:        "roblox",
		Label:     "Roblox",
		Hint:      "Игровые серверы (UDP) и загрузка rbxcdn.com",
		Processes: []string{"RobloxPlayerBeta.exe", "RobloxStudioBeta.exe", "RobloxPlayerLauncher.exe"},
		Domains:   []string{"roblox.com", "rbxcdn.com", "robloxlabs.com", "rbxinfra.net"},
	},
	{
		ID:        "dbd",
		Label:     "Dead by Daylight",
		Hint:      "Матчи на AWS и проверка EasyAntiCheat",
		Processes: []string{"DeadByDaylight-Win64-Shipping.exe", "DeadByDaylight-EGS-Shipping.exe", "DeadByDaylight.exe"},
		Domains:   []string{"deadbydaylight.com", "bhvrdbd.com", "easyanticheat.net", "ac.epicgames.com"},
	},
	{
		ID:        "apex",
		Label:     "Apex Legends",
		Hint:      "Лобби и матчи EA / AWS / Multiplay",
		Processes: []string{"r5apex.exe", "r5apex_dx12.exe"},
		Domains:   []string{"respawn.com", "ea.com", "multiplay.com", "easyanticheat.net"},
	},
	{
		ID:        "pubg",
		Label:     "PUBG: Battlegrounds",
		Hint:      "Игровые серверы и бэкенд Krafton",
		Processes: []string{"TslGame.exe", "TslGame_BE.exe", "ExecPubg.exe"},
		Domains:   []string{"playbattlegrounds.com", "pubg.com", "krafton.com", "battleye.com"},
	},
	{
		ID:        "valorant",
		Label:     "Valorant",
		Hint:      "Авторизация Riot, выбор серверов и голос",
		Processes: []string{"VALORANT-Win64-Shipping.exe", "RiotClientServices.exe", "RiotClientUx.exe", "vgc.exe"},
		Domains:   []string{"riotgames.com", "playvalorant.com", "pvp.net", "riotcdn.net", "rgpub.io"},
	},
	{
		ID:        "overwatch",
		Label:     "Overwatch 2",
		Hint:      "Серверы Battle.net и голосовой чат",
		Processes: []string{"Overwatch.exe"},
		Domains:   []string{"battle.net", "blizzard.com", "blz-contentstack.com"},
	},
	{
		ID:        "cs2",
		Label:     "Counter-Strike 2",
		Hint:      "Матчи Valve, Steam и инвентарь",
		Processes: []string{"cs2.exe"},
		Domains:   []string{"steampowered.com", "steamcommunity.com", "steamstatic.com", "valve.net", "steamserver.net", "steamcontent.com"},
	},
	{
		ID:        "tarkov",
		Label:     "Escape from Tarkov",
		Hint:      "Лобби BSG, рейды и BattlEye",
		Processes: []string{"EscapeFromTarkov.exe", "EscapeFromTarkov_BE.exe", "BsgLauncher.exe"},
		Domains:   []string{"escapefromtarkov.com", "battlestate.games", "battleye.com", "eft-store.com"},
	},
	{
		ID:        "rust",
		Label:     "Rust",
		Hint:      "Серверы и проверка EasyAntiCheat",
		Processes: []string{"RustClient.exe", "Rust.exe"},
		Domains:   []string{"facepunch.com", "easyanticheat.net"},
	},
	{
		ID:        "minecraft",
		Label:     "Minecraft",
		Hint:      "Авторизация Microsoft и серверы",
		Processes: []string{"javaw.exe", "Minecraft.exe", "Minecraft.Windows.exe", "MinecraftLauncher.exe"},
		Domains:   []string{"minecraft.net", "mojang.com", "xboxlive.com", "minecraftservices.com"},
	},
	{
		ID:        "warframe",
		Label:     "Warframe",
		Hint:      "Миссии, хабы и P2P-сессии",
		Processes: []string{"Warframe.x64.exe", "Warframe.exe"},
		Domains:   []string{"warframe.com", "digitalextremes.com"},
	},
	{
		ID:        "gta",
		Label:     "GTA Online",
		Hint:      "Social Club и сессии Rockstar",
		Processes: []string{"GTA5.exe", "GTA5_Enhanced.exe", "PlayGTAV.exe", "Launcher.exe"},
		Domains:   []string{"rockstargames.com", "rsg.sc"},
	},
}

func gamePresetByID(id string) (gamePreset, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, g := range gamePresets {
		if g.ID == id {
			return g, true
		}
	}
	return gamePreset{}, false
}

func normalizeGameIDs(ids []string, allowBypassOnly bool) []string {
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[strings.ToLower(strings.TrimSpace(id))] = true
	}
	var out []string
	for _, g := range gamePresets {
		if g.BypassOnly && !allowBypassOnly {
			continue
		}
		if want[g.ID] {
			out = append(out, g.ID)
		}
	}
	return out
}

func hasGameID(ids []string, id string) bool {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, item := range ids {
		if strings.ToLower(strings.TrimSpace(item)) == id {
			return true
		}
	}
	return false
}

func effectiveBypassGameIDs(s connectionSettings) []string {
	if !s.BypassGames {
		return nil
	}
	ids := normalizeGameIDs(s.BypassGameIDs, true)
	if len(ids) == 0 {
		return []string{"fortnite"}
	}
	return ids
}

func gameMatchesProcess(ids []string, proc string) bool {
	return gameMatchesProcessFiltered(ids, proc, true)
}

func gameMatchesNonFortniteProcess(ids []string, proc string) bool {
	return gameMatchesProcessFiltered(ids, proc, false)
}

func gameMatchesProcessFiltered(ids []string, proc string, allowFortnite bool) bool {
	if len(ids) == 0 {
		return false
	}
	proc = strings.ToLower(filepath.Base(strings.ReplaceAll(strings.TrimSpace(proc), `\`, "/")))
	if proc == "" {
		return false
	}
	for _, id := range ids {
		g, ok := gamePresetByID(id)
		if !ok || (!allowFortnite && g.ID == "fortnite") {
			continue
		}
		if selectedProcess(proc, g.Processes) {
			return true
		}
	}
	return false
}

func gameMatchesDomain(ids []string, domain string) bool {
	if len(ids) == 0 || strings.TrimSpace(domain) == "" {
		return false
	}
	for _, id := range ids {
		g, ok := gamePresetByID(id)
		if !ok || len(g.Domains) == 0 {
			continue
		}
		if vpn.MatchDomain(domain, g.Domains) {
			return true
		}
	}
	return false
}

func gameDomains(ids []string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, id := range ids {
		g, ok := gamePresetByID(id)
		if !ok {
			continue
		}
		for _, d := range g.Domains {
			if !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	return out
}

func isFortniteGameUDP(proc string, game, matchPort bool, dstPort uint16) bool {
	if !(game || matchPort || dstPort == qos.EchoPort) {
		return false
	}
	trimmed := strings.TrimSpace(proc)
	if trimmed == "" {
		return true
	}
	lower := strings.ToLower(filepath.Base(strings.ReplaceAll(trimmed, `\`, "/")))
	return lower == "" || lower == "." || strings.HasPrefix(lower, "fortnite")
}
