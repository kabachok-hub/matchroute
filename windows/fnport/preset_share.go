package main

import (
	"encoding/json"
	"errors"
	"strings"
)

const presetShareVersion = 1

// portablePreset captures routing and game-bypass settings without private keys,
// subscription URLs, or local adapter choices so presets can be shared safely.
type portablePreset struct {
	Version         int      `json:"version"`
	Fake            string   `json:"fake,omitempty"`
	FakeTTL         int      `json:"fake_ttl,omitempty"`
	Routes          []string `json:"routes,omitempty"`
	GamePorts       []string `json:"game_ports,omitempty"`
	PairFrom        string   `json:"pair_from,omitempty"`
	PairOffset      int      `json:"pair_offset,omitempty"`
	YouTube         bool     `json:"youtube,omitempty"`
	Telegram        bool     `json:"telegram,omitempty"`
	Twitch          bool     `json:"twitch,omitempty"`
	AI              bool     `json:"ai,omitempty"`
	Steam           bool     `json:"steam,omitempty"`
	Spotify         bool     `json:"spotify,omitempty"`
	BlockQUIC       bool     `json:"block_quic,omitempty"`
	DirectSplitTLS  bool     `json:"direct_split_tls,omitempty"`
	Epic            bool     `json:"epic"`
	EpicAlways      bool     `json:"epic_always,omitempty"`
	EpicIslands     bool     `json:"epic_islands,omitempty"`
	Discord         bool     `json:"discord"`
	AllIPv4         bool     `json:"all_ipv4,omitempty"`
	BypassRU        bool     `json:"bypass_ru,omitempty"`
	BypassGames     bool     `json:"bypass_games,omitempty"`
	BypassGameIDs   []string `json:"bypass_game_ids,omitempty"`
	Games           []string `json:"games,omitempty"`
	Domains         []string `json:"domains,omitempty"`
	RetryWindowsDNS bool     `json:"retry_windows_dns,omitempty"`
	Processes       []string `json:"processes,omitempty"`
}

func buildPortablePreset(s settings) portablePreset {
	return portablePreset{
		Version:         presetShareVersion,
		Fake:            s.Fake,
		FakeTTL:         s.FakeTTL,
		Routes:          append([]string(nil), s.Routes...),
		GamePorts:       append([]string(nil), s.GamePorts...),
		PairFrom:        s.PairFrom,
		PairOffset:      s.PairOffset,
		YouTube:         s.Connection.YouTube,
		Telegram:        s.Connection.Telegram,
		Twitch:          s.Connection.Twitch,
		AI:              s.Connection.AI,
		Steam:           s.Connection.Steam,
		Spotify:         s.Connection.Spotify,
		BlockQUIC:       s.Connection.BlockQUIC,
		DirectSplitTLS:  s.Connection.DirectSplitTLS,
		Epic:            s.Connection.Epic,
		EpicAlways:      s.Connection.EpicAlways,
		EpicIslands:     s.Connection.EpicIslands,
		Discord:         s.Connection.Discord,
		AllIPv4:         s.Connection.AllIPv4,
		BypassRU:        s.Connection.BypassRU,
		BypassGames:     s.Connection.BypassGames,
		BypassGameIDs:   normalizeGameIDs(s.Connection.BypassGameIDs, true),
		Games:           normalizeGameIDs(s.Connection.Games, false),
		Domains:         append([]string(nil), s.Connection.Domains...),
		RetryWindowsDNS: s.Connection.RetryWindowsDNS,
		Processes:       append([]string(nil), s.Connection.Processes...),
	}
}

func marshalPortablePreset(s settings) ([]byte, error) {
	b, err := json.MarshalIndent(buildPortablePreset(s), "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func applyPortablePreset(cur settings, raw []byte) (settings, error) {
	if len(raw) > 256<<10 {
		return settings{}, errors.New("файл пресета слишком большой")
	}
	var p portablePreset
	if err := json.Unmarshal(raw, &p); err != nil {
		return settings{}, errors.New("не удалось прочитать JSON пресета")
	}
	if p.Version != 0 && p.Version != presetShareVersion {
		return settings{}, errors.New("неподдерживаемая версия пресета")
	}
	next := cur
	if strings.TrimSpace(p.Fake) != "" {
		next.Fake = strings.TrimSpace(p.Fake)
	}
	if p.FakeTTL > 0 {
		next.FakeTTL = p.FakeTTL
	}
	if len(p.Routes) > 0 {
		next.Routes = append([]string(nil), p.Routes...)
	}
	if len(p.GamePorts) > 0 {
		next.GamePorts = append([]string(nil), p.GamePorts...)
	}
	if strings.TrimSpace(p.PairFrom) != "" {
		next.PairFrom = strings.TrimSpace(p.PairFrom)
		next.PairOffset = p.PairOffset
	}
	next.Connection.YouTube = p.YouTube
	next.Connection.Telegram = p.Telegram
	next.Connection.Twitch = p.Twitch
	next.Connection.AI = p.AI
	next.Connection.Steam = p.Steam
	next.Connection.Spotify = p.Spotify
	next.Connection.BlockQUIC = p.BlockQUIC
	next.Connection.DirectSplitTLS = p.DirectSplitTLS
	next.Connection.Epic = p.Epic
	next.Connection.EpicAlways = p.EpicAlways
	next.Connection.EpicIslands = p.EpicIslands
	next.Connection.Discord = p.Discord
	next.Connection.AllIPv4 = p.AllIPv4
	next.Connection.BypassRU = p.BypassRU
	next.Connection.BypassGames = p.BypassGames
	next.Connection.BypassGameIDs = normalizeGameIDs(p.BypassGameIDs, true)
	if next.Connection.BypassGames && len(next.Connection.BypassGameIDs) == 0 {
		next.Connection.BypassGameIDs = []string{"fortnite"}
	}
	next.Connection.Games = normalizeGameIDs(p.Games, false)
	next.Connection.Domains = append([]string(nil), p.Domains...)
	next.Connection.RetryWindowsDNS = p.RetryWindowsDNS
	next.Connection.Processes = append([]string(nil), p.Processes...)

	if _, err := next.config(); err != nil {
		return settings{}, err
	}
	return next, nil
}
