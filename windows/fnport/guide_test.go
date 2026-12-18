package main

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGuideRetryNeedsFreshLobby(t *testing.T) {
	start := time.Date(2026, 12, 17, 11, 40, 0, 0, time.UTC)
	now := start.Add(30 * time.Second)
	log := "[2026.12.17-11.40.10:001][ 22]LogFortUI: Matchmaking Error (#1)\n[2026.12.17-11.40.12:000][110]LogFortPerformance: Display: Creating new Performance Chart for phase: Frontend_AthenaLobby_C\r\n"
	path := filepath.Join(t.TempDir(), "game.log")
	write := func(data string) {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now, now); err != nil {
			t.Fatal(err)
		}
	}
	write(log)
	var cursor matchLogCursor
	m, ok := cursor.read(path, start, now)
	if !ok || !cursor.guide.eligible(m, now) || !cursor.safeToRetry(path, m.at, now) {
		t.Fatal(m, cursor.guide)
	}
	c := controller{st: stateOn, eng: &engine{sessionNetwork: "fixture-wifi"}, guide: cursor.guide, match: m, watchPath: path, watchCursor: cursor}
	if c.retryCandidate(now).eng != nil {
		t.Fatal("manual route was armed")
	}
	c.retryArmed = true
	guard := c.retryCandidate(now)
	if guard.eng == nil {
		t.Fatal("no automatic retry")
	}
	c.cancelRetry()
	if c.retryCandidate(now).eng != nil {
		t.Fatal("cancel failed")
	}
	for _, phase := range []matchPhase{confirmedMatch, searchingMatch, joinedSession, traveledSession, silentMatch} {
		other := m
		other.phase = phase
		if cursor.guide.eligible(other, now) {
			t.Fatal(phase)
		}
	}
	if cursor.guide.eligible(m, now.Add(time.Minute)) {
		t.Fatal("stale")
	}
	for _, bad := range []string{strings.Replace(log, "LogFortPerformance", "LogChat", 1), strings.Replace(log, "40.12", "40.09", 1), strings.Replace(log, "Frontend_AthenaLobby_C", "Athena_WarmupPhase", 1)} {
		var g gameGuide
		g.logAt = now
		g.read([]byte(bad), start, now)
		if g.eligible(m, now) {
			t.Fatal(g)
		}
	}
	write(log + "[2026.12.17-11.40.29:001][ 22]LogMatchmaking: StartMatch")
	if cursor.safeToRetry(path, m.at, now) {
		t.Fatal("incomplete search entry")
	}
	for _, line := range []string{"LogMatchmaking: StartMatchmaking", "LogFortPerformance: Display: Creating new Performance Chart for phase: Athena_FlyingPhase"} {
		write(log + "[2026.12.17-11.40.29:001][ 22]" + line + "\n")
		if cursor.safeToRetry(path, m.at, now) {
			t.Fatal(line)
		}
	}
}
func TestCountdownAndTraffic(t *testing.T) {
	var r retryCountdown
	now := time.Now()
	for i := 0; i <= 12; i++ {
		if r.tick(now.Add(time.Duration(i)*time.Second), now, true) != 12-i {
			t.Fatal(i)
		}
	}
	if r.tick(now.Add(20*time.Second), now, true) != 12 || r.tick(now, now, false) != -1 || !r.at.IsZero() {
		t.Fatal(r)
	}
	f := &uflow{last: now}
	e := engine{flows: map[flowKey]*uflow{{dst: netip.MustParseAddrPort("192.0.2.1:9010")}: f}}
	if !e.gameActive(now) || e.gameActive(now.Add(13*time.Second)) {
		t.Fatal("traffic")
	}
}
func TestGuideNotifications(t *testing.T) {
	var n guideNotifications
	now := time.Now()
	c := controller{st: stateOn, match: matchEvent{at: now, phase: failedMatch, repair: true}}
	k := checker{}
	if title, _ := n.update(&c, &k, now); title == "" {
		t.Fatal("no warning")
	}
	if title, _ := n.update(&c, &k, now); title != "" {
		t.Fatal("repeat warning")
	}
	c.match.phase = confirmedMatch
	c.health.quality = phaseQuality{at: now, ping: 110, hasPing: true}
	if title, _ := n.update(&c, &k, now); title != "" {
		t.Fatal("in match warning")
	}
	c.guide = gameGuide{phaseAt: now.Add(time.Second), logAt: now, lobby: true}
	c.match.phase = returnedMatch
	c.eng = &engine{sessionNetwork: "wifi", sessionNode: "warp"}
	if title, _ := n.update(&c, &k, now.Add(2*time.Second)); title != "" {
		t.Fatal("one final sample triggered a warning")
	}
	c.latency = map[routeKey]latencyHistory{{"wifi", "warp"}: {high: 2, last: now}}
	if _, body := n.update(&c, &k, now.Add(2*time.Second)); !strings.Contains(body, "110") {
		t.Fatal(body)
	}
	if title, _ := n.update(&c, &k, now.Add(3*time.Second)); title != "" {
		t.Fatal("repeat ping alert")
	}
}

func TestRealGameHistory(t *testing.T) {
	c := &controller{}
	now := time.Now()
	key := routeKey{"wifi", "warp"}
	q := phaseQuality{at: now, hasPing: true, ping: 110}
	c.observePing(key, q, now)
	c.observePing(key, q, now)
	if len(c.repairPlan(now).slow) > 0 {
		t.Fatal("duplicate")
	}
	now = now.Add(time.Minute)
	q.at = now
	c.observePing(key, q, now)
	plan := c.repairPlan(now)
	if !plan.slow[key] || plan.slow[routeKey{"other", "warp"}] || len(c.repairPlan(now.Add(31*time.Minute)).slow) > 0 {
		t.Fatal(plan)
	}
	list := []profileCheckCandidate{{label: "Warp", conn: connectionSettings{Protocol: "warp"}}, {label: "B", ping: time.Second, conn: connectionSettings{Protocol: "socks", Config: []byte(`{"server":"b.example"}`)}}}
	ctx := context.WithValue(context.Background(), repairKey{}, plan)
	check := func(context.Context, profileCheckCandidate) vpnEvalResult {
		return vpnEvalResult{RequiredOK: true, AllServicesOK: true, UDP: tunnelUDPReport{OK: true, MedianRTT: 50 * time.Millisecond}}
	}
	results := searchAutomatically(ctx, list, []routeHint{{Network: "wifi", Node: "warp"}}, "wifi", 0, directServicesReport{}, func(string, string) {}, check)
	if len(results) != 1 || results[0].Candidate.label != "B" {
		t.Fatal(results)
	}
	results = searchAutomatically(ctx, list[:1], nil, "wifi", 0, directServicesReport{}, func(string, string) {}, check)
	if len(results) != 1 || results[0].Candidate.label != "Warp" {
		t.Fatal("lost fallback")
	}
	q.at = now.Add(time.Minute)
	q.ping = 59
	c.observePing(key, q, q.at)
	if len(c.repairPlan(q.at).slow) > 0 {
		t.Fatal("recovery")
	}
}

func TestExitPreservesResultsWithoutLiveAlert(t *testing.T) {
	start := time.Date(2026, 12, 17, 18, 29, 45, 0, time.UTC)
	now := start.Add(50 * time.Second)
	m := matchEvent{at: start, phase: confirmedMatch, detail: "high"}
	var g gameGuide
	for _, line := range []string{
		"[2026.12.17-18.30.27:328][442]LogNet: Browse: /Game/Maps/Frontend?game\n",
		"[2026.12.17-18.30.33:759][443]LogFortPerformance: Display: Creating new Performance Chart for phase: Frontend_AthenaLobby_C\n",
		"[2026.12.17-18.30.34:759][444]LogFortPerformance: Display: Creating new Performance Chart for phase: Frontend_WBP_SeasonPassScreen_B_C\n",
	} {
		g.read([]byte(line), start, now)
		out := g.afterExit(m)
		if out.phase != returnedMatch || out.detail != "" || out.repair || !out.canRetry() {
			t.Fatal(out)
		}
		c := controller{st: stateOn, eng: &engine{}, match: out, health: matchHealth{quality: phaseQuality{at: now, hasPing: true, ping: 96, peak: 904}}}
		if status, warn := c.liveGameStatus(now); warn || !strings.Contains(status, "Лобби") {
			t.Fatal(status)
		}
		if s := c.shortReport(); !strings.Contains(s, "904") || !strings.Contains(s, "завершён") {
			t.Fatal(s)
		}
	}
	for _, p := range []matchPhase{failedMatch, searchingMatch, joinedSession} {
		m.phase = p
		if g.afterExit(m).phase != p {
			t.Fatal(p)
		}
	}
	m.phase = confirmedMatch
	m.at = now
	if g.afterExit(m).phase != confirmedMatch {
		t.Fatal("old exit hid new match")
	}
}

func TestLatencyComparisonRanksBeforeLimit(t *testing.T) {
	list := []profileCheckCandidate{}
	for _, name := range []string{"a", "b", "c", "saved"} {
		list = append(list, profileCheckCandidate{label: name, ping: time.Millisecond, conn: connectionSettings{Protocol: "socks", Config: []byte(`{"server":"` + name + `.example"}`)}})
	}
	hints := []routeHint{{Network: "net", Node: routeID(list[3].conn)}}
	ctx := context.WithValue(context.Background(), latencyProbeKey{}, 100)
	check := func(_ context.Context, c profileCheckCandidate) vpnEvalResult {
		return vpnEvalResult{RequiredOK: true, AllServicesOK: true, UDP: tunnelUDPReport{OK: true, MedianRTT: 50 * time.Millisecond, primary: c.label == "b"}}
	}
	got := searchAutomatically(ctx, list, hints, "net", 89, directServicesReport{}, func(string, string) {}, check)
	if len(got) != 3 || got[0].Candidate.label != "saved" || beatsDirect(got[0], 100) || !beatsDirect(got[2], 100) {
		t.Fatal(got)
	}
	got = searchAutomatically(ctx, list[:1], nil, "net", 89, directServicesReport{}, func(string, string) {}, check)
	if len(got) != 1 {
		t.Fatal("retried a lone node", len(got))
	}
}
