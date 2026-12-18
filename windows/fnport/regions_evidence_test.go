package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// All records are invented. The parser sees only whitelisted region codes and
// fixed timestamps; no local Fortnite installation or player data is used.
func regionEvidenceCursor(t *testing.T, setting string) (*matchLogCursor, func(int, string), time.Time, time.Time) {
	t.Helper()
	start := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	now := start.Add(time.Minute)
	var c matchLogCursor
	var err error
	c.previous, err = os.Stat(".")
	if err != nil {
		t.Fatal(err)
	}
	c.modified = now
	row := func(sec int, msg string) {
		data := fmt.Appendf(nil, "[2026.12.18-06.00.%02d:000][  4]%s\n", sec, msg)
		c.registration.read(data, start, now)
		c.regions.read(data, &c.registration, start, now)
	}
	if setting != "" {
		row(1, "LogFortSettings: Display: Region User: "+setting)
	}
	row(2, "LogQos: OnQosEvaluationComplete Best region is 'ME'")
	row(3, "LogParty: Verbose: previous party matchmaking regionID '' is now 'ASIA'")
	row(4, "LogMatchmaking: [MatchmakingClient:fixture][register] /Fortnite.com/Matchmaking:Region:ASIA,")
	row(5, "LogMatchmaking: [MatchmakingClient:fixture][client_match_assigned] /Fortnite.com/Matchmaking:SubRegion:TOK,")
	return &c, row, start, now
}

func TestRegionEvidenceRecommendation(t *testing.T) {
	cases := []struct {
		name            string
		phase           matchPhase
		entered, sample int
		retry           bool
		change          string
		want            bool
	}{
		{name: "confirmed current RTT measured after entry", phase: confirmedMatch, entered: 10, sample: 12, want: true},
		{name: "returned attempt preserves its entry timestamp", phase: returnedMatch, entered: 10, sample: 12, want: true},
		{name: "repair without any RTT", phase: failedMatch, entered: 10, retry: true},
		{name: "repair with high reading but not entered", phase: failedMatch, entered: 10, sample: 12, retry: true},
		{name: "RTT after registration but before entry", phase: confirmedMatch, entered: 10, sample: 8},
		{name: "match predates the registration", phase: confirmedMatch, entered: 2, sample: 12},
		{name: "QoS disagrees after registration", phase: confirmedMatch, entered: 10, sample: 12, change: "LogQos: OnQosEvaluationComplete Best region is 'EU'"},
		{name: "party region changed", phase: confirmedMatch, entered: 10, sample: 12, change: "LogParty: Verbose: previous party matchmaking regionID 'ASIA' is now 'EU'"},
		{name: "profile changed from explicit region to Auto", phase: confirmedMatch, entered: 10, sample: 12, change: "LogFortSettings: Display: Region User: Auto"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, row, start, now := regionEvidenceCursor(t, "ASIA")
			if tc.change != "" {
				row(11, tc.change)
			}
			m := matchEvent{phase: tc.phase, at: start.Add(time.Duration(tc.entered) * time.Second), repair: tc.retry}
			h := matchHealth{}
			if tc.sample != 0 {
				h.quality = phaseQuality{at: start.Add(time.Duration(tc.sample) * time.Second), ping: 121, hasPing: true}
			}
			hint := regionHint(*c, m, h, now)
			if got := strings.Contains(hint, "попробуйте") || strings.Contains(hint, "сравнить"); got != tc.want {
				t.Fatalf("unexpected advice: %q, want advice %t", hint, tc.want)
			}
			for _, want := range []string{"Азия", "TOK"} {
				if !strings.Contains(hint, want) {
					t.Fatalf("lost source %q: %q", want, hint)
				}
			}
		})
	}
}

func TestRegionNoProfileGuess(t *testing.T) {
	c, _, _, now := regionEvidenceCursor(t, "")
	hint := regionHint(*c, matchEvent{phase: searchingMatch}, matchHealth{}, now)
	if strings.Contains(hint, "Авто") || strings.Contains(hint, "Регион Fortnite —") {
		t.Fatalf("guessed profile from party/request/assigned site: %q", hint)
	}
	for _, want := range []string{"группа", "запрос подбора", "назначенная площадка"} {
		if !strings.Contains(strings.ToLower(hint), want) {
			t.Fatalf("missing source %q: %q", want, hint)
		}
	}
}
