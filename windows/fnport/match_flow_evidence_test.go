package main

import (
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestEvidenceTravelRequiresCurrentExactPeer(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	dst := netip.MustParseAddrPort("192.0.2.1:9055")
	other := netip.MustParseAddrPort("192.0.2.2:9055")
	control := netip.MustParseAddrPort("192.0.2.1:15055")
	for _, tc := range []struct {
		name         string
		dst          netip.AddrPort
		peers        []netip.AddrPort
		tagged       bool
		entry, reply time.Duration
		want         bool
	}{
		{"tagged exact", dst, []netip.AddrPort{dst}, true, -2 * time.Second, -time.Second, true},
		{"untagged exact game port", dst, []netip.AddrPort{dst}, false, -2 * time.Second, -time.Second, true},
		{"no peer information", dst, nil, true, -2 * time.Second, -time.Second, false},
		{"other tagged flow", other, []netip.AddrPort{dst}, true, -2 * time.Second, -time.Second, false},
		{"control even if tagged", control, []netip.AddrPort{control}, true, -2 * time.Second, -time.Second, false},
		{"reply before travel", dst, []netip.AddrPort{dst}, true, -time.Second, -2 * time.Second, false},
		{"future event", dst, []netip.AddrPort{dst}, true, time.Second, time.Second, false},
		{"future reply", dst, []netip.AddrPort{dst}, true, -time.Second, time.Second, false},
		{"stale reply", dst, []netip.AddrPort{dst}, true, -8 * time.Second, -6 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &uflow{match: tc.tagged, started: now.Add(tc.entry), lastGameReply: now.Add(tc.reply)}
			f.totalOut.Store(100)
			f.totalIn.Store(100)
			e := engine{flows: map[flowKey]*uflow{{dst: tc.dst}: f}}
			m := matchEvent{at: now.Add(tc.entry), phase: traveledSession, peers: tc.peers}
			if got := e.confirmsTravel(m, now); got != tc.want {
				t.Errorf("confirmed=%t; want %t", got, tc.want)
			}
		})
	}
}

func TestEvidenceHistoryCountsOnlyCurrentPeerAndSession(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	dst := netip.MustParseAddrPort("192.0.2.1:9055")
	key := flowKey{dst: dst}
	otherKey := flowKey{dst: netip.MustParseAddrPort("192.0.2.2:9055")}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	f := &uflow{match: true, tunnel: a}
	other := &uflow{match: true, tunnel: a}
	e := engine{sessionNode: "warp", flows: map[flowKey]*uflow{key: f, otherKey: other}}
	e.matchReplies.Store(999999)
	f.totalIn.Store(2000)
	f.totalOut.Store(5000)
	other.totalIn.Store(20000)
	other.totalOut.Store(50000)
	m := matchEvent{phase: confirmedMatch, at: start, peers: []netip.AddrPort{dst}}
	var s matchSilence
	tick := func(sec int, in, out int64) int64 {
		now := start.Add(time.Duration(sec) * time.Second)
		other.last, other.lastGameReply = now, now
		f.last, f.lastGameReply = now, now
		f.totalIn.Add(in)
		f.totalOut.Add(out)
		s.observe(&e, m, now)
		return s.sessionReplies(m, now)
	}
	if tick(0, 0, 0) != 0 || s.key != key {
		t.Fatal("lifetime totals or unrelated busy flow used")
	}
	if got := tick(2, 30, 0); got != 0 {
		t.Fatal("no current outbound", got)
	}
	if got := tick(4, 4, 1); got != 34 {
		t.Fatal("wrong session-local replies", got)
	}
	if n := s.sessionReplies(m, start.Add(10*time.Second)); n != 0 {
		t.Fatal("stale", n)
	}
	if got := tick(60, 40, 1); got != 0 || s.stable(start.Add(time.Minute)) {
		t.Fatal("missed polls counted as continuous health", got)
	}
	m.at = start.Add(62 * time.Second)
	if tick(62, 1000, 1) != 0 {
		t.Fatal("reused socket carried counts into next session")
	}
	f = &uflow{match: true, tunnel: a}
	f.totalIn.Store(9000)
	f.totalOut.Store(9000)
	e.flows[key] = f
	if tick(64, 1000, 2) != 0 {
		t.Fatal("replacement socket inherited evidence")
	}
	f.tunnel = nil
	if tick(66, 30, 1) != 0 {
		t.Fatal("selected profile without matching socket")
	}
	f.tunnel = a
	m.peers = nil
	if tick(68, 30, 1) != 0 {
		t.Fatal("tagged packets without match endpoint")
	}
}

func TestEvidenceQualityStopsAtLobby(t *testing.T) {
	entry := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	exit := entry.Add(time.Minute)
	now := exit.Add(time.Second)
	good := phaseQuality{at: entry.Add(3 * time.Second), hasPing: true, ping: 40}
	for _, stamp := range []time.Time{entry.Add(-time.Millisecond), exit, now, now.Add(time.Hour)} {
		q := phaseQuality{at: stamp, hasPing: true, ping: 999, repeat: stamp, lastWarning: stamp}
		if got := qualityInsideMatch(q, good, entry, exit, now); got != good {
			t.Fatalf("invalid sample replaced the match: %+v", got)
		}
		if got := qualityInsideMatch(q, phaseQuality{}, entry, exit, now); got.hasPing || !got.repeat.IsZero() {
			t.Fatal(got)
		}
	}
	if got := qualityInsideMatch(good, phaseQuality{}, entry, exit, now); got != good {
		t.Fatal("in-match summary rejected")
	}
	e := &engine{sessionNode: "warp", trial: &gameTrial{}}
	c := controller{eng: e, st: stateOn}
	e.trial.pick.Store(&gamePick{route: warpPath})
	e.trial.failed.Store(1)
	if c.canRecordQualityLocked(e) {
		t.Fatal("ambiguous fallback accepted for route history")
	}
}

// A game log can confirm entry without identifying the UDP peer. A tagged
// background flow in that case must not become "the game server is replying".
func TestEvidenceDesktopMatchReplyFromExactPeerOnly(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 10, 0, time.UTC)
	dst := netip.MustParseAddrPort("192.0.2.1:9055")
	other := netip.MustParseAddrPort("192.0.2.2:9055")
	for _, tc := range []struct {
		name  string
		peers []netip.AddrPort
		want  bool
	}{
		{"entry from log only", nil, false},
		{"tagged but different peer", []netip.AddrPort{other}, false},
		{"exact peer", []netip.AddrPort{dst}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := matchEvent{at: now.Add(-time.Second), phase: confirmedMatch, peers: tc.peers}
			f := &uflow{match: true, last: now, lastGameReply: now}
			f.totalOut.Store(35)
			f.totalIn.Store(31)
			e := engine{flows: map[flowKey]*uflow{{dst: dst}: f}}
			h := matchHealth{matchAt: m.at}
			var s matchSilence
			display := s.observe(&e, m, now)
			h.sample(s, now)
			got := desktopMatchOverview(now, display, h, gameGuide{}, true)
			if strings.Contains(got.body, "Игровой сервер отвечает.") != tc.want ||
				!strings.Contains(got.body, "маршрут не подтверждён") || got.title != "Матч подключён" {
				t.Fatal(got)
			}
		})
	}
}
