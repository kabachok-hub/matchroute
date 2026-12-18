package main

import (
	"net"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
)

func (e *engine) assignConnection(f *uflow) {
	router := e.connection
	if e.trialMatch(f) && e.trial.routeForFlow() == warpPath && e.trial.standalone != nil {
		router = e.trial.standalone
	} else if f.game && router.game != nil {
		router = router.game
	}
	ctx, cancel := router.flowContext(e.tcp.ctx, 12*time.Second)
	c, err := router.dial(ctx, f.key.dst, true)
	cancel()
	if err != nil {
		f.mu.Lock()
		report := !f.reported
		f.reported = true
		f.failed = true
		f.retryAfter = time.Now().Add(5 * time.Second)
		f.pending = nil
		f.mu.Unlock()
		if report {
			router.reportFailure(true, err)
		}
		return
	}

	channel := "ВПН"
	if router.native == nil && router.settings.Protocol == "warp" {
		channel = warpPath
	}
	e.attachTunnel(f, c, channel)
}
func (e *engine) attachTunnel(f *uflow, c net.Conn, channel string) {
	if !e.lockLiveFlow(f) {
		c.Close()
		return
	}
	queue := make(chan queuedUDP, maxPending)
	for _, b := range f.pending {
		queue <- e.queued(b)
	}
	f.pending = nil
	f.localChannel = channel
	f.tunnel, f.send = c, queue
	f.mu.Unlock()
	done := make(chan struct{})
	go func() { defer close(done); e.backConnection(f, c) }()
	// A tunnel waiting for its handshake must never block the shared TUN reader.
	go func() {
		for {
			select {
			case <-done:
				return
			case <-e.done:
				c.Close()
				return
			case b := <-queue:
				measured := !b.arrived.IsZero()
				started := time.Now()
				if measured {
					maxDuration(&f.localQueue, started.Sub(b.arrived))
					if e.connection != nil && e.connection.trace != nil {
						maxDuration(&f.queueMaxNS, started.Sub(b.arrived))
					}
				}
				c.SetWriteDeadline(started.Add(5 * time.Second))
				if _, err := c.Write(b.payload); err != nil {
					c.Close()
					return
				}
				if measured {
					elapsed := time.Since(started)
					maxDuration(&f.localWrite, elapsed)
					if e.connection != nil && e.connection.trace != nil {
						maxDuration(&f.writeMaxNS, elapsed)
					}
				}
				f.out.Add(1)
				f.totalOut.Add(1)
			}
		}
	}()

}

func (e *engine) backConnection(f *uflow, c net.Conn) {
	defer c.Close()
	defer func() {
		e.mu.Lock()
		removed := e.flows[f.key] == f
		if removed {
			delete(e.flows, f.key)
		}
		e.mu.Unlock()
		if removed && f.game && e.gone != nil {
			e.gone(f.info(false))
		}
	}()
	buf := make([]byte, 65535)
	client := netip.AddrPortFrom(f.key.srcIP, f.key.cport)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return
		}
		f.in.Add(1)
		if f.match {
			e.matchReplies.Add(1)
		}
		f.totalIn.Add(1)
		f.mu.Lock()
		f.last = time.Now()
		f.observeArrival(f.last)
		f.lastGameReply = f.last
		f.mu.Unlock()
		if e.dev.WritePacket(wnet.BuildUDP4(f.key.dst, client, buf[:n], uint16(e.ipID.Add(1)))) != nil {
			return
		}
	}
}

func (e *engine) queued(b []byte) queuedUDP {
	return queuedUDP{payload: append([]byte(nil), b...), arrived: time.Now()}
}
func maxDuration(v *atomic.Int64, d time.Duration) {
	n := d.Nanoseconds()
	for old := v.Load(); n > old; old = v.Load() {
		if v.CompareAndSwap(old, n) {
			return
		}
	}
}
