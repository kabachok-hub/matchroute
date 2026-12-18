package main

import (
	"testing"
	"time"
)

func TestGamePick(t *testing.T) {
	good := func(ms int) tunnelUDPReport {
		return tunnelUDPReport{OK: true, MedianRTT: time.Duration(ms) * time.Millisecond, Sent: 60, Got: 60}
	}
	dead := tunnelUDPReport{}
	stalled := good(30)
	stalled.Cutoff = 15
	lossy := good(60)
	lossy.LossPct = 5
	for _, tc := range []struct {
		d, w, m       tunnelUDPReport
		route, backup string
	}{
		{good(50), good(47), good(30), directPath, directPath},
		{stalled, good(71), good(60), warpPath, warpPath},
		{dead, good(105), good(65), relayPath, warpPath},
		{lossy, dead, good(55), relayPath, directPath},
		{dead, dead, good(60), relayPath, originalPath},
		{good(96), dead, good(90), directPath, directPath},
		{dead, good(110), dead, warpPath, warpPath},
		{dead, dead, dead, originalPath, originalPath},
	} {
		p := chooseGame(tc.d, tc.w, tc.m)
		if p.route != tc.route || p.backup != tc.backup {
			t.Fatal(tc, p)
		}
	}
	g := new(gameTrial)
	if g.routeForFlow() != originalPath || g.pick.CompareAndSwap(nil, &gamePick{route: relayPath}) {
		t.Fatal("late switch")
	}
}

func TestRespectSelectedTunnel(t *testing.T) {
	s := defaultSettings()
	if !allowAutoGame(s) {
		t.Fatal("default")
	}
	s.Connection.Enabled = true
	s.Connection.Protocol = "warp"
	if !allowAutoGame(s) {
		t.Fatal("warp")
	}
	s.Connection.GameNode = "selected"
	if allowAutoGame(s) {
		t.Fatal("game node changed")
	}
	s.Connection.GameNode = ""
	s.Connection.Protocol = "custom"
	if allowAutoGame(s) {
		t.Fatal("custom tunnel changed")
	}
}
