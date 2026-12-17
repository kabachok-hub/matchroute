package main

import (
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestMatchLossAfterEntry(t *testing.T) {
	start := time.Now()
	dst := netip.MustParseAddrPort("192.0.2.1:9017")
	ctrl := netip.MustParseAddrPort("192.0.2.1:15017")
	for _, tunnel := range []bool{false, true} {
		event := matchEvent{at: start, phase: confirmedMatch}
		if tunnel {
			event.peers = []netip.AddrPort{dst, ctrl}
		}
		f, other := &uflow{match: !tunnel}, &uflow{match: true}
		e := engine{flows: map[flowKey]*uflow{{dst: dst}: f, {dst: ctrl}: other}}
		var watch matchSilence
		h := matchHealth{route: "напрямую"}
		tick := func(sec int, reply bool) matchEvent {
			now := start.Add(time.Duration(sec) * time.Second)
			other.totalOut.Add(400)
			other.last, other.lastGameReply = now, now
			f.last = now
			f.totalOut.Add(64)
			if reply {
				f.totalIn.Add(62)
				f.lastGameReply = now
			}
			display := watch.observe(&e, event, now)
			h.sample(watch, now)
			return display
		}
		for sec := 0; sec <= 10; sec += 2 {
			if tick(sec, true).repair {
				t.Fatal("healthy")
			}
		}
		if watch.stable(f.last) {
			t.Fatal("saved at entry")
		}
		for sec := 12; sec <= 20; sec += 2 {
			tick(sec, false)
		}
		if got := tick(22, false); got.phase != silentMatch || !got.repair || got.code != "" {
			t.Fatal(got)
		}
		if h.stalls != 1 {
			t.Fatal(h)
		}
		if !watch.observe(&e, event, start.Add(time.Minute)).repair {
			t.Fatal("lost action in lobby")
		}
		for sec := 62; sec <= 120; sec += 2 {
			if tick(sec, true).repair {
				t.Fatal("recovered")
			}
		}
		if watch.stable(f.last) {
			t.Fatal("saved broken match")
		}
		var healthy matchSilence
		watch = healthy
		for sec := 122; sec <= 170; sec += 2 {
			tick(sec, true)
		}
		if !watch.stable(f.last) {
			t.Fatal("stable match ignored")
		}
	}
}
func TestMatchIdleAndUnrelatedUDP(t *testing.T) {
	now := time.Now()
	f := &uflow{last: now}
	f.totalOut.Store(30)
	e := engine{flows: map[flowKey]*uflow{{dst: netip.MustParseAddrPort("192.0.2.1:9017")}: f}}
	var watch matchSilence
	event := matchEvent{phase: confirmedMatch}
	for i := 0; i < 20; i++ {
		f.totalOut.Add(50)
		f.last = now.Add(time.Duration(i) * time.Second)
		if watch.observe(&e, event, f.last).repair {
			t.Fatal("unrelated flow")
		}
	}
	f.match = true
	watch.observe(&e, event, f.last)
	if watch.observe(&e, event, f.last.Add(time.Minute)).repair {
		t.Fatal("idle")
	}
}
func TestChatReportAndTemporaryRouteExclusion(t *testing.T) {
	now := time.Now()
	c := controller{st: stateOn, eng: &engine{sessionNetwork: "home"}, match: matchEvent{phase: confirmedMatch}, health: matchHealth{sent: 555, received: 400, route: "напрямую", observed: now, lastReply: now, stalls: 1, lossAt: now}}
	c.set.Connection.SourceText = "private.example"
	c.failedRoutes = noteFailed(nil, "home", "direct", now)
	if !c.repairPlan(now).failed["direct"] || c.repairPlan(now.Add(16 * time.Minute)).failed["direct"] {
		t.Fatal("expiry")
	}
	c.eng.sessionNetwork = "other"
	if c.repairPlan(now).failed["direct"] {
		t.Fatal("wrong network")
	}
	c.st = stateOff
	report := c.shortReport()
	if len([]rune(report)) > 350 || strings.Contains(report, "private") || !strings.Contains(report, "555/400") || !strings.Contains(report, "Пауз без ответа: 1") {
		t.Fatal(report)
	}
}
