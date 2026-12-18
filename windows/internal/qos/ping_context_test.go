package qos

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type blockedEchoSocket struct {
	reading, closed     chan struct{}
	readOnce, closeOnce sync.Once
	writes              atomic.Int32
}

func (s *blockedEchoSocket) WriteToUDPAddrPort(p []byte, _ netip.AddrPort) (int, error) {
	s.writes.Add(1)
	return len(p), nil
}
func (s *blockedEchoSocket) ReadFromUDPAddrPort([]byte) (int, netip.AddrPort, error) {
	s.readOnce.Do(func() { close(s.reading) })
	<-s.closed
	return 0, netip.AddrPort{}, net.ErrClosed
}
func (*blockedEchoSocket) SetReadDeadline(time.Time) error { return nil }
func (s *blockedEchoSocket) Close() error {
	s.closeOnce.Do(func() { close(s.closed) })
	return nil
}

func TestPingContextClosesBlockedEcho(t *testing.T) {
	s := &blockedEchoSocket{reading: make(chan struct{}), closed: make(chan struct{})}
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan time.Duration, 1)
	go func() { done <- pingSocket(ctx, s, netip.MustParseAddr("192.0.2.1"), 3) }()
	select {
	case <-s.reading:
	case <-time.After(3 * time.Second):
		t.Fatal("no pending read")
	}
	cancel()
	select {
	case rtt := <-done:
		if rtt != 0 {
			t.Fatal("a canceled echo has no RTT")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation did not unblock the socket")
	}
	if n := s.writes.Load(); n != 1 {
		t.Fatalf("sent %d requests after blocking on first echo", n)
	}
}
