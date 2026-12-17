package main

import (
	"context"
	"fmt"
	"net/netip"
	"testing"
	"time"
)

func TestStreamingQueue(t *testing.T) {
	start := time.Date(2026, 12, 17, 11, 40, 0, 0, time.UTC)
	var h contentHealth
	sample := func(minute, pending, errors int, kind string) bool {
		now := start.Add(time.Duration(minute) * time.Minute)
		line := fmt.Sprintf("[%s:000][449]%s: Http: Category: Streaming, Cancel=99, Error=%d, CurPending=%d, CurDurationMsAvg=33208, CurDurationMsMax=88000\n", now.Format("2006.01.02-15.04.05"), kind, errors, pending)
		h.read([]byte(line), start, now)
		return h.problem(now)
	}
	const stream = "LogIoStoreOnDemand"
	if sample(-1, 98, 1, stream) || sample(0, 98, 1, "LogChat") || sample(1, 98, 19, stream) || sample(1, 98, 19, stream) || !sample(2, 98, 19, stream) {
		t.Fatal(h)
	}
	if h.problem(start.Add(5*time.Minute)) || sample(3, 0, 19, stream) || !sample(4, 0, 23, stream) || sample(5, 0, 23, stream) {
		t.Fatal(h)
	}
	var relay tcpRelay
	relay.assetUntil.Store(start.Add(time.Minute).Unix())
	const cdn = "egs-cloudfront-chunks.epicgamescdn.com"
	if !relay.preferContent(cdn, start) || relay.preferContent(cdn+".example", start) || relay.preferContent("account.epicgames.com", start) || relay.preferContent(cdn, start.Add(time.Minute)) {
		t.Fatal("CDN scope")
	}
}
func TestCompareGameplayLatency(t *testing.T) {
	list := []profileCheckCandidate{}
	for i := range 5 {
		list = append(list, profileCheckCandidate{label: fmt.Sprint(i), ping: time.Millisecond, conn: connectionSettings{Protocol: "socks", Config: []byte(fmt.Sprintf(`{"server":"node%d.example"}`, i))}})
	}
	i := 0
	results := searchAutomatically(context.Background(), list, nil, "", 10, directServicesReport{}, func(string, string) {}, func(context.Context, profileCheckCandidate) vpnEvalResult {
		ms := []int{98, 93, 43, 35, 20}[i]
		i++
		return vpnEvalResult{RequiredOK: true, AllServicesOK: true, UDP: tunnelUDPReport{OK: true, primary: true, Got: 60, Sent: 60, MedianRTT: time.Duration(ms) * time.Millisecond}}
	})
	if len(results) != 3 || !betterVPNEval(results[2], results[0]) {
		t.Fatal(results)
	}
	fast, slow := results[2], results[0]
	fast.AllServicesOK = false
	if !betterVPNEval(fast, slow) {
		t.Fatal("optional site outweighed game")
	}
	fast.UDP.Got = 108
	fast.UDP.Sent = 120
	fast.UDP.LossPct = 10
	if betterVPNEval(fast, slow) {
		t.Fatal("lossy longer test won")
	}
	s := defaultSettings()
	s.Connection.Enabled = true
	s.Connection.AllIPv4 = true
	for _, tc := range []struct {
		same   bool
		direct int
		mode   string
	}{{true, 115, "vpn_all"}, {false, 115, "direct"}, {true, 101, "direct"}} {
		slow.UDP.primary = tc.same
		r, _ := decideAutoSetupPlan(s, tc.direct, nil, 100, "", directServicesReport{}, &slow, nil)
		if r.ChosenMode != tc.mode {
			t.Fatal(tc, r.ChosenMode)
		}
	}
	a, b := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
	targets := []netip.Addr{a, b}
	if measureDirectBeaconsPing(targets, func(ip netip.Addr) time.Duration {
		if ip == a {
			return 110 * time.Millisecond
		}
		return 49 * time.Millisecond
	}) != 49 || targets[0] != b {
		t.Fatal(targets)
	}
}

func TestContentEntryRepair(t *testing.T) {
	now := time.Date(2026, 12, 6, 21, 0, 10, 0, time.UTC)
	data := gameSummary("2026.12.06-21.00.07:000", "Download Content - 500ms - Failed:\nTravel To Session - Immediate - NotExecuted:")
	m := latestMatchEvent([]byte(data), now.Add(-time.Minute), now)
	s := defaultSettings()
	s.Connection.Enabled = false
	if !m.repair || !m.repairAssets(s) {
		t.Fatal(m)
	}
	svc := directServicesReport{EpicOK: true, DiscordOK: true, YouTubeOK: true, repairAssets: true}
	v := vpnEvalResult{RequiredOK: true, AllServicesOK: true, UDP: tunnelUDPReport{OK: true, MedianRTT: 40 * time.Millisecond}}
	r, next := decideAutoSetupPlan(s, 45, nil, 75, "", svc, &v, nil)
	if !r.Success || r.ChosenMode != "hybrid" || !next.Connection.EpicAlways || m.repairAssets(*next) {
		t.Fatal(r)
	}
	if r, next = decideAutoSetupPlan(s, 45, nil, 75, "", svc, nil, nil); r.Success || next != nil {
		t.Fatal("failed repair changed settings")
	}
}
