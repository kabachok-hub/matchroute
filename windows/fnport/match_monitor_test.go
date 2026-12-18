package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestMatchMonitorLog(t *testing.T) {
	now := time.Date(2026, 12, 6, 21, 0, 10, 0, time.UTC)
	since := now.Add(-6 * time.Second)
	prefix := "[2026.12.06-21.00.07:961][522]LogFortUI: "
	for label, code := range map[string]string{"ОШИБКА ПОДКЛЮЧЕНИЯ К СЕРВЕРУ (#5)": "5", "Server Connection Error (#5)": "5", "Matchmaking Error (#1)": "1", "Ошибка подбора игроков (№5)": "5", "HTTP 405": "", "Matchmaking Error (#405)": "", "token #1": ""} {
		m := latestMatchEvent([]byte(prefix+label+"\n"), since, now)
		if m.code != code || m.repair != (code != "") {
			t.Errorf("%s %+v", label, m)
		}
	}
	path := filepath.Join(t.TempDir(), "game.log")
	var cursor matchLogCursor
	write := func(data string) {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	line := prefix + "Matchmaking Error (#5)"
	write(line)
	if _, ok := cursor.read(path, since, now); ok {
		t.Fatal("partial line")
	}
	write(line + "\n")
	if m, ok := cursor.read(path, since, now); !ok || m.code != "5" {
		t.Fatal(m)
	}
	if _, ok := cursor.read(path, since, now); ok {
		t.Fatal("unchanged log")
	}
	write("new\n")
	if m, ok := cursor.read(path, since, now); !ok || m.phase != waitingMatch {
		t.Fatal("rotation")
	}
	if m := latestMatchEvent([]byte(line), now, now); m.repair {
		t.Fatal("stale")
	}
	failed := gameSummary("2026.12.06-21.00.08:000", "Join Session - 6s - Failed:")
	if m := latestMatchEvent([]byte(failed), since, now); !m.repair || m.code != "" {
		t.Fatal(m)
	}
	success := gameSummary("2026.12.06-21.00.09:000", "Join Session - 6s - Success:\r\nTravel To Session - 1ms - Success:")
	m := latestMatchEvent([]byte(line+"\n"+success), since, now)
	if m.phase != traveledSession || m.code != "" {
		t.Fatal(m)
	}
	f := &uflow{match: true, lastGameReply: now}
	dst := netip.MustParseAddrPort("192.0.2.2:9055")
	m.peers = []netip.AddrPort{dst}
	e := engine{flows: map[flowKey]*uflow{{dst: dst}: f}}
	f.totalOut.Store(100)
	if e.confirmsTravel(m, now) {
		t.Fatal("no reply")
	}
	f.totalIn.Store(100)
	if !e.confirmsTravel(m, now) {
		t.Fatal("live flow")
	}
	m.peers = []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:9001")}
	if e.confirmsTravel(m, now) {
		t.Fatal("unrelated flow")
	}
}
func TestMatchProfileProtected(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip()
	}
	s := defaultSettings()
	s.Warp = testFakeKeys()
	s.Connection = connectionSettings{Enabled: true, Protocol: "warp", AllIPv4: true, SourceText: "private-example"}
	p, err := completeProfile(s)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p)
	if err != nil || bytes.Contains(raw, []byte("private-example")) || bytes.Contains(raw, []byte(s.Warp.PrivateKey)) {
		t.Fatal("plaintext")
	}
	var copy routeProfile
	if json.Unmarshal(raw, &copy) != nil {
		t.Fatal()
	}
	next := defaultSettings()
	if err := copy.apply(&next); err != nil || next.Warp.PrivateKey != s.Warp.PrivateKey || next.Connection.SourceText != s.Connection.SourceText {
		t.Fatal(err)
	}
	next.LastMatch = &p
	if !sameRunningConfig(s, next) {
		t.Fatal("unwanted restart")
	}
	copy.Protected[0] ^= 1
	if copy.apply(&next) == nil {
		t.Fatal("damaged profile")
	}
}
func TestMatchRepair(t *testing.T) {
	s := defaultSettings()
	s.Warp = testFakeKeys()
	plan := repairPlan{failed: map[string]bool{"direct": true}, prior: &checkResult{Freeze: "no", PortKept: "yes", Control: []cityReplies{{City: "test"}}}}
	deps := autoSetupDeps{
		conflict: func() string { return "" }, adapterInfo: testAdapterInfoOK,
		beacons: func() []netip.Addr { return nil },
		directServices: func(context.Context, []epicResult) directServicesReport {
			return directServicesReport{EpicOK: true, YouTubeOK: true, DiscordOK: true}
		},
		listCandidates: func(context.Context, settings) []profileCheckCandidate {
			return []profileCheckCandidate{{label: "WARP", conn: connectionSettings{Protocol: "warp", Enabled: true}}}
		},
		evalVPN: func(ctx context.Context, _ settings, _ string, c profileCheckCandidate, _ []netip.Addr, _ directServicesReport) vpnEvalResult {
			if modeFor(ctx) == quickSearch {
				t.Error("short check")
			}
			return vpnEvalResult{Candidate: c, RequiredOK: true, AllServicesOK: true, UDP: tunnelUDPReport{OK: true, Got: 30, Sent: 30, MedianRTT: 50 * time.Millisecond}}
		}}
	run := func() autoSetupOutcome {
		return runAutoSetup(context.WithValue(context.Background(), repairKey{}, plan), nil, s, false, deps, func(string, string) {})
	}
	out := run()
	if !out.res.Success || gameRouteID(*out.nextSettings) != "warp" {
		t.Fatal(out.res.Headline)
	}
	plan.failed["warp"] = true
	if run().res.Success {
		t.Fatal("reused failed route")
	}
}

func TestMatchSilence(t *testing.T) {
	now := time.Now()
	f := &uflow{match: true, last: now}
	e := engine{flows: map[flowKey]*uflow{{}: f}}
	var silence matchSilence
	f.totalOut.Store(30)
	if silence.observe(&e, matchEvent{}, now).repair {
		t.Fatal("too soon")
	}
	f.totalOut.Add(40)
	f.last = now.Add(10 * time.Second)
	m := silence.observe(&e, matchEvent{}, f.last)
	if !m.repair || m.code != "" || m.phase != silentMatch {
		t.Fatal(m)
	}
	f.lastGameReply = f.last
	if silence.observe(&e, matchEvent{}, f.last).repair {
		t.Fatal("stale warning")
	}
}

func TestNoEntryOffersManualHelpOnly(t *testing.T) {
	now := time.Now()
	e := &engine{}
	m := matchEvent{phase: joinedSession, at: now.Add(-41 * time.Second)}
	if e.entryHelp(m, now.Add(-3*time.Second)).repair {
		t.Fatal("too soon")
	}
	h := e.entryHelp(m, now)
	if !h.canRetry() || h.phase != joinedSession || h.code != "" || !(offerMatchReport(stateOn, false, h, matchHealth{}, contentHealth{}, autoSetupSnapshot{}, now)) {
		t.Fatal(h)
	}
	e.flows = map[flowKey]*uflow{{}: {match: true, last: now}}
	if e.entryHelp(m, now).repair {
		t.Fatal("active game")
	}
}
