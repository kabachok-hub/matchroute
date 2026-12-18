package main

import (
	"testing"
	"time"
)

func TestWindowTimedRedrawFollowsActiveTab(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	v := &view{ctl: &controller{st: stateOn}, check: &checker{}}
	test := func(reason string, want map[tab]bool) {
		t.Helper()
		for _, page := range []tab{tabMain, tabSettings, tabSummary, tabWarp, tabLog} {
			v.tab = page
			if got := v.needsTimedFrame(now); got != want[page] {
				t.Fatalf("%s, tab %v: timed redraw = %v, want %v", reason, page, got, want[page])
			}
		}
	}
	test("connected", map[tab]bool{tabMain: true, tabWarp: true, tabSummary: true})
	v.ctl.st = stateOff
	test("idle", nil)
	wantCheck := map[tab]bool{tabMain: true, tabSettings: true}
	v.check.running = true
	test("running checks", wantCheck)
	v.check.running = false
	v.check.auto.Running = true
	test("auto checks", wantCheck)
	v.check.auto.Running = false
	v.check.finished = now.Add(-checkCooldown + time.Nanosecond)
	test("countdown", wantCheck)
	now = now.Add(time.Nanosecond)
	test("expired", nil)
}
