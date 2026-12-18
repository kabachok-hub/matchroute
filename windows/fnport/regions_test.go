package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/support"
)

func TestRegionSelection(t *testing.T) {
	start := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	now := start.Add(time.Minute)
	user := "LogFortSettings: Display: Region User: "
	party := "LogParty: Verbose: previous party matchmaking regionID '' is now 'ASIA'"
	best := "LogQos: [UQosRegionManager::OnQosEvaluationComplete] ping eval has completed.  Best region is 'ME', recommended subregion is 'IL'"
	register := "LogMatchmaking: [MatchmakingClient:x][register] AccountId=private, /Fortnite.com/Matchmaking:Region:"
	assigned := "LogMatchmaking: [MatchmakingClient:x][client_match_assigned] ServerAttributes=[/Fortnite.com/Matchmaking:SubRegion:TOK, sessionId:private]"
	row := func(sec int, msg string) string { return fmt.Sprintf("[2026.12.18-06.00.%02d:000][  4]%s\n", sec, msg) }
	var c matchLogCursor
	c.previous, _ = os.Stat(".")
	c.modified = now
	read := func(s string) {
		c.registration.read([]byte(s), start, now)
		c.regions.read([]byte(s), &c.registration, start, now)
	}
	first := row(1, user+"Auto") + row(2, best) + row(3, party) + row(4, register+"ASIA,") + row(5, assigned)
	read(first)
	read(first)
	reg := c.registration
	if reg.info.UserRegion != "AUTO" || reg.info.PartyRegion != "ASIA" || reg.info.Site != "TOK" || reg.info.BestRegion != "ME" || reg.region != "ASIA" {
		t.Fatal(reg)
	}
	h := matchHealth{quality: phaseQuality{at: now, hasPing: true, ping: 654}}
	m := matchEvent{at: reg.at, phase: returnedMatch}
	hint := regionHint(c, m, h, now)
	for _, want := range []string{"Авто", "Азия", "Ближний Восток", "TOK"} {
		if !strings.Contains(hint, want) {
			t.Fatal(hint)
		}
	}
	if strings.Contains(regionHint(c, m, matchHealth{}, now), "попробуйте") {
		t.Fatal("healthy match triggered advice")
	}
	read(row(6, user+"EU"))
	if c.registration.info.UserRegion != "AUTO" || strings.Contains(regionHint(c, m, h, now), "попробуйте") {
		t.Fatal("old registration changed or stale advice")
	}
	read(row(7, register+"NA,"))
	if c.registration.info.Site != "" || c.registration.region != "NA" || c.registration.info.UserRegion != "EU" {
		t.Fatal(c.registration)
	}
	if regionHint(c, m, h, now.Add(time.Hour)) != "" {
		t.Fatal("stale region")
	}
	read(row(8, user+"private") + row(9, register+"private,") + row(10, strings.Replace(assigned, "TOK", "private", 1)))
	if c.registration.info.UserRegion != "" || c.registration.info.Site != "" || c.registration.region != "" {
		t.Fatal("unrecognized attributes retained")
	}
}
func TestRegionReport(t *testing.T) {
	for _, code := range []string{"NA", "NAE", "NAW", "NAC", "EU", "BR", "ME", "OCE", "ASIA", "AUTO"} {
		info := support.RegionInfo{UserRegion: code, PartyRegion: "ASIA", BestRegion: "EU", Site: "DE"}
		s := support.Report{Version: "v0.10.2", CurrentRegion: &info, RelayOut: 15, RelayIn: 21}
		for range 16 {
			s.Events = append(s.Events, support.Event{RegionInfo: info, Stage: "Ошибка входа", FailedAt: "подключение к сессии", Mode: "КБ без строительства", Attempt: 12, ElapsedSec: 123, Region: code, Route: "MASQUE", Evidence: "обмен в обе стороны"})
		}
		b, _ := json.Marshal(s)
		if !s.Valid() || len(b) > support.MaxBytes || !strings.Contains(previewText(s), "15/21") {
			t.Fatal(code, len(b))
		}
		s.Events[0].Site = "private"
		if s.Valid() {
			t.Fatal("unknown site accepted")
		}
	}
}
