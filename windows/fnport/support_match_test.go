package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/support"
)

func TestSupportAttempts(t *testing.T) {
	start := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	var reg matchRegistration
	register := func(sec, code, region string) {
		line := "[2026.12.18-06.00." + sec + ":000][123]LogMatchmaking: [MatchmakingClient:abc][register] AccountId=private, /Fortnite.com/Matchmaking:LinkCode:" + code + ", /Fortnite.com/Matchmaking:Region:" + region + ", other\n"
		reg.read([]byte(line), start, start.Add(time.Minute))
	}
	register("01", "playlist_defaultsolo", "EU")
	if reg.mode != "КБ" || reg.region != "EU" {
		t.Fatal(reg)
	}
	var h supportHistory
	m := matchEvent{at: start.Add(3 * time.Second), phase: joinedSession}
	q := matchHealth{route: relayPath}
	h.observe(m.at, m, q, contentHealth{}, reg)
	m.repair = true
	h.observe(m.at.Add(41*time.Second), m, q, contentHealth{}, reg)
	if len(h.events) != 2 || !h.events[1].Repair || h.events[1].ElapsedSec != 43 || h.events[1].Evidence != "UDP не замечен" {
		t.Fatal(h.events)
	}
	q.sent = 22
	q.observed = start.Add(45 * time.Second)
	h.observe(q.observed, m, q, contentHealth{}, reg)
	m = matchEvent{at: start.Add(46 * time.Second), phase: failedMatch, code: "5", failedAt: "переход в игру"}
	h.observe(m.at, m, matchHealth{route: relayPath}, contentHealth{}, reg)
	last := h.events[len(h.events)-1]
	if last.Route != "MASQUE" || last.Out != 22 || last.ErrorCode != 5 || last.FailedAt != "переход в игру" || last.Evidence != "отправка без ответа" {
		t.Fatal(last)
	}
	register("47", "1234-5678-9876", "ME")
	register("01", "playlist_defaultsolo", "EU")
	h.observe(start.Add(49*time.Second), m, q, contentHealth{}, reg)
	last = h.events[len(h.events)-1]
	if last.Attempt != 2 || last.Mode != "творческая карта" || last.Region != "ME" || last.Out != 0 || last.FailedAt != "" {
		t.Fatal(last)
	}
	register("50", "private", "private")
	h.observe(start.Add(51*time.Second), m, q, contentHealth{}, reg)
	s := support.Report{Version: "v0.10.1", Events: h.events, Selection: &support.Selection{Relay: "проверен", Fallback: true, Masque: support.Probe{Sent: 30, Received: 29, MedianMS: 73}}}
	b, _ := json.Marshal(s)
	if !s.Valid() || strings.Contains(string(b), "1234") || strings.Contains(string(b), "private") || !strings.Contains(previewText(s), "29/30") {
		t.Fatal(string(b))
	}
	for len(s.Events) < 16 {
		s.Events = append(s.Events, s.Events[3])
	}
	b, _ = json.Marshal(s)
	if len(b) > support.MaxBytes {
		t.Fatal(len(b))
	}
}
