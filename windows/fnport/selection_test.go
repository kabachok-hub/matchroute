package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/YUNGSLXRD/fnport/windows/internal/qos"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestSearchDepth(t *testing.T) {
	var list []profileCheckCandidate
	for i := 0; i < 42; i++ {
		list = append(list, profileCheckCandidate{label: fmt.Sprint(i), ping: time.Millisecond, conn: connectionSettings{Protocol: "socks", Config: []byte(fmt.Sprintf(`{"server":"node%d.example"}`, i))}})
	}
	for m, want := range []int{8, 16, 32} {
		got := searchOrder(searchMode(m), list, nil, "")
		if len(got) != want {
			t.Fatalf("mode %d got %d", m, len(got))
		}
	}
}
func TestLateDropSameFlow(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	go func() {
		buf := make([]byte, 2048)
		for seq := 0; ; seq++ {
			n, e := server.Read(buf)
			if e != nil {
				return
			}
			if seq < qos.Pkts {
				if _, e = server.Write(buf[:n]); e != nil {
					return
				}
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	r := probeSeries(ctx, client, 2)
	if r.OK || r.Got != 30 || r.Sent != 60 || r.Cutoff != 30 || r.LossPct != 50 {
		t.Fatalf("missed delayed interruption: %+v", r)
	}
}
func TestSeparateGameRoute(t *testing.T) {
	s := defaultSettings()
	s.Warp = testFakeKeys()
	s.Connection.Enabled = true
	s.Connection.AllIPv4 = true
	game := vpnEvalResult{RequiredOK: true, UDP: tunnelUDPReport{OK: true}, Candidate: profileCheckCandidate{conn: s.Connection, label: "game"}}
	web := vpnEvalResult{RequiredOK: true, AllServicesOK: true, Candidate: profileCheckCandidate{conn: connectionSettings{Protocol: "socks", Config: []byte(`{"type":"socks","server":"de.example","server_port":1080}`)}, label: "web"}}
	var res autoSetupResult
	splitGameRoute(&res, &s, game, []vpnEvalResult{game, web})
	node, ok := gameCandidate(s)
	if !ok || node.Protocol != "warp" || s.Connection.Protocol != "socks" || res.ChosenMode != "dual" {
		t.Fatal("missing second route")
	}
	s.Warp = warpSettings{}
	if _, ok := gameCandidate(s); ok {
		t.Fatal("missing key treated as usable")
	}
}
func TestMatchHistoryPrivateAndBounded(t *testing.T) {
	file := filepath.Join(t.TempDir(), "history.json")
	now := time.Now()
	for i := 0; i < 30; i++ {
		if err := saveMatch(file, matchRecord{Network: "net", Node: fmt.Sprint(i), When: now, Replies: 30}); err != nil {
			t.Fatal(err)
		}
	}
	rec := readMatches(file)
	if len(rec) != 24 || provenHint(rec, "net", now) != "" {
		t.Fatal("legacy records exceed the limit or incorrectly prove a route")
	}
}

func TestStableRoutes(t *testing.T) {
	now := time.Now()
	path := filepath.Join(t.TempDir(), "history")
	r := matchRecord{Network: "a", Node: "steady", Session: now, When: now, Replies: 50, Ping: 55}
	for _, name := range []string{"steady", "lag", "lag"} {
		r.Node = name
		if name == "lag" {
			r.Ping = 30
			r.Stalls = 1
		}
		if err := saveMatch(path, r); err != nil {
			t.Fatal(err)
		}
	}
	records := readMatches(path)
	if len(records) != 2 || provenHint(records, "a", now) != "" {
		t.Fatal("one recorded session must not prove a route", records)
	}
	r.Node, r.Ping, r.Stalls, r.Session = "steady", 56, 0, now.Add(-time.Hour)
	if err := saveMatch(path, r); err != nil {
		t.Fatal(err)
	}
	// The conflicting original session is intentionally not evidence for either node.
	r.Session = now.Add(-2 * time.Hour)
	if err := saveMatch(path, r); err != nil {
		t.Fatal(err)
	}
	if provenHint(readMatches(path), "a", now) != "steady" {
		t.Fatal("missing two distinct confirmed good matches")
	}
}

func TestRecoveryBoundaries(t *testing.T) {
	now := time.Now()
	cur := settings{Fake: "old"}
	failed := settings{Fake: "failed"}
	p, err := completeProfile(cur)
	if err != nil {
		t.Fatal(err)
	}
	p.Network = "here"
	p.SavedAt = now
	cur.LastMatch = &p
	cur.Fake = "new"
	if got, ok := recoveryTarget(cur, failed, "here", now, repairPlan{}); !ok || got.Fake != "old" {
		t.Fatal("missing recovery")
	}
	for _, test := range []struct {
		network string
		at      time.Time
		plan    repairPlan
	}{{"elsewhere", now, repairPlan{}}, {"here", now.Add(8 * 24 * time.Hour), repairPlan{}}, {"here", now, repairPlan{failed: map[string]bool{"direct": true}}}} {
		if _, ok := recoveryTarget(cur, failed, test.network, test.at, test.plan); ok {
			t.Fatal("unsafe recovery")
		}
	}
}

// A synthesized result or a resumed report must not manufacture a good route.
func TestProvenRouteRequiresRecentIndependentMatches(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	record := func(node string, ago time.Duration, ping int) matchRecord {
		session := now.Add(-ago)
		return matchRecord{Session: session, When: session.Add(time.Minute), Network: "net", Node: node, Replies: qos.PassMin, Ping: ping}
	}
	stable := []matchRecord{record("steady", time.Hour, 52), record("steady", 79*time.Hour, 55)}
	baseline := []matchRecord{
		record("one-fast", 2*time.Hour, 5), record("one-fast", 2*time.Hour, 4), // same session
		record("old-fast", 80*time.Hour, 9), record("old-fast", 82*time.Hour, 8),
		record("unmeasured", 3*time.Hour, 0), record("unmeasured", 4*time.Hour, 0),
		record("expired", 8*24*time.Hour, 7), record("future", -time.Hour, 3),
		record("unclear-a", 5*time.Hour, 5), record("unclear-b", 5*time.Hour, 6), // changes in the same game
		record("unclear-a", 6*time.Hour, 5), record("unclear-b", 7*time.Hour, 6),
	}
	if got := provenHint(baseline, "net", now); got != "" {
		t.Fatalf("unreliable records promoted %q", got)
	}
	history := append(baseline, stable...)
	if got := provenHint(history, "net", now); got != "steady" {
		t.Fatalf("got %q, want measured steady", got)
	}
	if got := provenHint(history, "different-network", now); got != "" {
		t.Fatalf("cross-network route promoted: %q", got)
	}
	failure := record("steady", 91*time.Minute, 0)
	failure.Stalls = 2
	if got := provenHint(append(history, failure), "net", now); got != "" {
		t.Fatalf("recent instability was ignored: %q", got)
	}
}

func TestConfirmedHistoryOnlyBreaksNearTiesBetweenHealthyGameRoutes(t *testing.T) {
	eval := func(protocol string, ping time.Duration) vpnEvalResult {
		return vpnEvalResult{RequiredOK: true, AllServicesOK: true,
			Candidate: profileCheckCandidate{conn: connectionSettings{Protocol: protocol, Config: json.RawMessage("{}")}},
			UDP:       tunnelUDPReport{OK: true, primary: true, MedianRTT: ping}}
	}
	stable, synthetic := eval("warp", 68*time.Millisecond), eval("other", 58*time.Millisecond)
	if got := bestGameRoute([]vpnEvalResult{stable, synthetic}, "", nil); got == nil || got.Candidate.conn.Protocol != "other" {
		t.Fatal("baseline should prefer the faster current probe")
	}
	if got := bestGameRoute([]vpnEvalResult{synthetic, stable}, "warp", nil); got == nil || got.Candidate.conn.Protocol != "warp" {
		t.Fatal("confirmed evidence should only break a comparable synthetic near tie")
	}
	cases := map[string]func(*vpnEvalResult){
		"missing required service":   func(v *vpnEvalResult) { v.RequiredOK = false },
		"missing additional service": func(v *vpnEvalResult) { v.AllServicesOK = false },
		"UDP failure":                func(v *vpnEvalResult) { v.UDP.OK = false },
		"no measured probe time":     func(v *vpnEvalResult) { v.UDP.MedianRTT = 0 },
		"excess packet loss":         func(v *vpnEvalResult) { v.UDP.LossPct = 4 },
		"different beacon":           func(v *vpnEvalResult) { v.UDP.primary = false },
		"slower probe":               func(v *vpnEvalResult) { v.UDP.MedianRTT = 100 * time.Millisecond },
		"known recent slowdown":      func(v *vpnEvalResult) { v.slowInGame = true },
	}
	for name, modify := range cases {
		t.Run(name, func(t *testing.T) {
			candidate := stable
			modify(&candidate)
			got := bestGameRoute([]vpnEvalResult{candidate, synthetic}, "warp", nil)
			if got == nil || got.Candidate.conn.Protocol == "warp" {
				t.Fatal("history incorrectly overrode the current game checks")
			}
		})
	}
}

func TestGameRouteRankingDoesNotDependOnTrialOrder(t *testing.T) {
	makeRoute := func(proto string, primary bool, delay time.Duration) vpnEvalResult {
		return vpnEvalResult{RequiredOK: true, AllServicesOK: true,
			Candidate: profileCheckCandidate{conn: connectionSettings{Protocol: proto, Config: json.RawMessage("{}")}},
			UDP:       tunnelUDPReport{OK: true, primary: primary, MedianRTT: delay}}
	}
	p := makeRoute("warp", true, 70*time.Millisecond)
	b := makeRoute("quick", true, 57*time.Millisecond)
	c := makeRoute("backup", false, 64*time.Millisecond)
	for i, checked := range [][]vpnEvalResult{{p, b, c}, {p, c, b}, {b, p, c}, {b, c, p}, {c, p, b}, {c, b, p}} {
		if got := bestGameRoute(checked, "warp", nil); got == nil || got.Candidate.conn.Protocol != "warp" {
			t.Fatalf("order %d: inconsistent historical choice: %+v", i, got)
		}
		if got := bestGameRoute(checked, "", nil); got == nil || got.Candidate.conn.Protocol != "quick" {
			t.Fatalf("order %d: inconsistent baseline: %+v", i, got)
		}
	}
	backupWinner := makeRoute("backup", false, 53*time.Millisecond)
	if got := bestGameRoute([]vpnEvalResult{p, b, backupWinner}, "warp", nil); got == nil || got.Candidate.conn.Protocol != "backup" {
		t.Fatal("history must not replace a baseline on a different beacon")
	}
	forward := bestGameRoute([]vpnEvalResult{makeRoute("one", true, 57*time.Millisecond), makeRoute("two", true, 57*time.Millisecond)}, "", nil)
	reverse := bestGameRoute([]vpnEvalResult{makeRoute("two", true, 57*time.Millisecond), makeRoute("one", true, 57*time.Millisecond)}, "", nil)
	if forward.Candidate.conn.Protocol != reverse.Candidate.conn.Protocol {
		t.Fatal("synthetic ties must have a stable tie breaker")
	}
	if got := bestGameRoute([]vpnEvalResult{p, b}, "warp", func(v vpnEvalResult) bool {
		return v.Candidate.conn.Protocol != "warp"
	}); got == nil || got.Candidate.conn.Protocol != "quick" {
		t.Fatal("history must not resurrect an ineligible route")
	}
}

func TestMatchQualityAttributionRejectsMidMatchRouteChange(t *testing.T) {
	e := &engine{sessionNode: "warp", trial: &gameTrial{}}
	c := &controller{eng: e, st: stateOn}
	if !c.canRecordQualityLocked(e) {
		t.Fatal("active session route should be eligible")
	}
	e.trial.pick.Store(&gamePick{route: directPath})
	if c.canRecordQualityLocked(e) {
		t.Fatal("a completed match on another transport must not update the old route")
	}
	e.trial.pick.Store(&gamePick{route: warpPath})
	c.networkChanged = true
	if c.canRecordQualityLocked(e) {
		t.Fatal("network change makes attribution unsafe")
	}
}
