package main

import (
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestLocalSocketEvidence(t *testing.T) {
	start := time.Now()
	dst := netip.MustParseAddrPort("192.0.2.1:9021")
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	f := &uflow{match: true, tunnel: a, localChannel: relayPath}
	e := engine{flows: map[flowKey]*uflow{{dst: dst}: f}}
	m := matchEvent{at: start, phase: confirmedMatch, peers: []netip.AddrPort{dst}}
	var s matchSilence
	tick := func(sec int, want string) {
		now := start.Add(time.Duration(sec) * time.Second)
		f.totalOut.Add(4)
		f.totalIn.Add(4)
		f.last = now
		f.lastGameReply = now
		s.observe(&e, m, now)
		if s.channel.live != want {
			t.Fatalf("tick %d, got %q", sec, s.channel.live)
		}
	}
	tick(1, "")
	tick(3, relayPath)
	f.writeFailures.Add(1)
	tick(5, "")
	tick(7, relayPath)
	f.tunnel = nil
	f.conn = &net.UDPConn{}
	tick(9, "")
	tick(11, directPath)
	f.conn = &net.UDPConn{}
	tick(13, "")
	tick(20, "")
	tick(22, directPath)
	m.at = start.Add(23 * time.Second)
	tick(24, "")
	m.peers = nil
	tick(26, "")
}
func TestLiveChannelRejectsGuesses(t *testing.T) {
	now := time.Now()
	m := matchEvent{at: now.Add(-time.Minute), phase: confirmedMatch}
	h := matchHealth{sent: 3, received: 3, observed: now, lastReply: now, matchAt: m.at, route: relayPath}
	if liveChannel(now, m, h) != "" {
		t.Fatal("selection treated as evidence")
	}
	h.channel = warpPath
	if liveChannel(now, m, h) != warpPath || liveChannel(now.Add(5*time.Second), m, h) != "" {
		t.Fatal("freshness")
	}
	h.channel = "confidential"
	if liveChannel(now, m, h) != "" {
		t.Fatal("unknown label")
	}
}
