package main

import (
	"context"
	"testing"
)

func TestFullWARPPreflight(t *testing.T) {
	s := settings{Connection: connectionSettings{Enabled: true, Protocol: "warp", AllIPv4: true}, Warp: warpSettings{Address: "test", PrivateKey: "test", PeerKey: "test"}}
	ctx := context.Background()
	closed := 0
	stub := func() *warpTunnel { return &warpTunnel{release: func() { closed++ }} }
	w, err := prepareFullWARP(ctx, s, func(ws warpSettings) (*warpTunnel, error) {
		if _, ok := ws.ctx.Deadline(); !ok {
			t.Fatal("unbounded")
		}
		return stub(), nil
	})
	if err != nil || w == nil || closed != 0 {
		t.Fatal(err)
	}
	w.close()
	child, cancel := context.WithCancel(ctx)
	w, err = prepareFullWARP(child, s, func(warpSettings) (*warpTunnel, error) { cancel(); return stub(), nil })
	if err == nil || w != nil || closed != 2 {
		t.Fatal("unreleased cancelled tunnel")
	}
	w, err = prepareFullWARP(ctx, s, func(warpSettings) (*warpTunnel, error) { return nil, nil })
	if err == nil || w != nil {
		t.Fatal("accepted missing tunnel")
	}
	s.Connection.AllIPv4 = false
	_, err = prepareFullWARP(ctx, s, func(warpSettings) (*warpTunnel, error) { t.Fatal("split mode preflight"); return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
}
func TestManualWARPRecovery(t *testing.T) {
	c := &controller{st: stateOn, tcp: &tcpRelay{}, set: settings{Connection: connectionSettings{Enabled: true, Protocol: "warp"}}}
	c.tcp.state.Store("не подключился: тест")
	s := autoSetupSnapshot{}
	if !c.manualWarpRetry(s) {
		t.Fatal("retry blocked")
	}
	c.tcp.warpWait.Store(true)
	if c.manualWarpRetry(s) {
		t.Fatal("interrupted startup")
	}
	c.tcp.warpWait.Store(false)
	c.match.phase = joinedSession
	if c.manualWarpRetry(s) {
		t.Fatal("interrupted join")
	}
	c.st = stateOff
	if c.manualWarpRetry(s) {
		t.Fatal("unrelated cooldown")
	}
	s.WarpRetry = true
	if !c.manualWarpRetry(s) {
		t.Fatal("failed startup")
	}
}
