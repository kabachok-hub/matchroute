package main

import (
	"context"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitBeaconWindow(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("beacon worker timed out")
	}
}

func TestBeaconWindowReopenDuringDiscovery(t *testing.T) {
	var p pinger
	var probes sync.Mutex
	started, drained, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oldDone := make(chan struct{})
	var oldPings atomic.Int32
	go func() {
		defer close(oldDone)
		p.runWindow(ctx, &probes, func() {}, func(ctx context.Context) []netip.Addr {
			close(started)
			<-ctx.Done()
			close(drained)
			<-release // simulate an old OS callback finishing late
			return []netip.Addr{netip.MustParseAddr("192.0.2.1")}
		}, func(context.Context, netip.Addr, int) time.Duration { oldPings.Add(1); return 0 })
	}()
	waitBeaconWindow(t, started)
	cancel()
	waitBeaconWindow(t, drained)

	// A second closed window must not accumulate behind the unwinding callback.
	queued, closeQueued := context.WithCancel(context.Background())
	queuedDone := make(chan struct{})
	var queuedCalls atomic.Int32
	go func() {
		defer close(queuedDone)
		p.runWindow(queued, &probes, func() {}, func(context.Context) []netip.Addr {
			queuedCalls.Add(1)
			return nil
		}, func(context.Context, netip.Addr, int) time.Duration { queuedCalls.Add(1); return 0 })
	}()
	closeQueued()
	waitBeaconWindow(t, queuedDone)

	next, closeNext := context.WithCancel(context.Background())
	defer closeNext()
	nextDone, sampled := make(chan struct{}), make(chan struct{})
	var sampleOnce sync.Once
	fresh := netip.MustParseAddr("198.51.100.1")
	go func() {
		defer close(nextDone)
		p.runWindow(next, &probes, func() {
			if !p.busy() {
				sampleOnce.Do(func() { close(sampled) })
			}
		}, func(context.Context) []netip.Addr { return []netip.Addr{fresh} },
			func(context.Context, netip.Addr, int) time.Duration { return 13 * time.Millisecond })
	}()
	unblock()
	waitBeaconWindow(t, oldDone)
	waitBeaconWindow(t, sampled)
	closeNext()
	waitBeaconWindow(t, nextDone)
	got := p.snapshot()
	if len(got) != 1 || got[0].Addr != fresh || !got[0].Checked || got[0].RTT != 13*time.Millisecond {
		t.Fatalf("reopened window published stale/duplicate beacons: %+v", got)
	}
	if oldPings.Load() != 0 || queuedCalls.Load() != 0 {
		t.Fatal("closed window performed another lookup or ping")
	}
}

func TestBeaconWindowCancelDoesNotPublishPartialRound(t *testing.T) {
	first := netip.MustParseAddr("192.0.2.1")
	second := netip.MustParseAddr("192.0.2.2")
	p := pinger{list: []beacon{
		{Addr: first, RTT: 17 * time.Millisecond, Checked: true},
		{Addr: second, RTT: 25 * time.Millisecond, Checked: true},
	}}
	var probes sync.Mutex
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done, a, b := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var updates atomic.Int32
	go func() {
		defer close(done)
		p.runWindow(ctx, &probes, func() { updates.Add(1) },
			func(context.Context) []netip.Addr { return nil },
			func(ctx context.Context, addr netip.Addr, _ int) time.Duration {
				if addr == first {
					close(a)
					return time.Millisecond
				}
				close(b)
				<-ctx.Done()
				return 0
			})
	}()
	waitBeaconWindow(t, a)
	waitBeaconWindow(t, b)
	cancel()
	waitBeaconWindow(t, done)
	got := p.snapshot()
	if got[0].RTT != 17*time.Millisecond || got[1].RTT != 25*time.Millisecond || !got[0].Checked || !got[1].Checked {
		t.Fatalf("canceled round overwrote good measurements: %+v", got)
	}
	if p.busy() || !probes.TryLock() {
		t.Fatal("closed window left background sampler or probe gate busy")
	}
	probes.Unlock()
	if n := updates.Load(); n != 1 {
		t.Fatalf("published canceled round: %d updates", n)
	}
}
