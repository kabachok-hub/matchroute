package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"
)

type failWriteConn struct {
	net.Conn
	left int
}

func (c *failWriteConn) Write(p []byte) (int, error) {
	if c.left == 0 {
		return 0, errors.New("write stopped")
	}
	c.left--
	return c.Conn.Write(p)
}
func echoProbe(t *testing.T, limit int) net.Conn {
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	go func() {
		defer b.Close()
		buf := make([]byte, 2048)
		for {
			n, err := b.Read(buf)
			if err != nil {
				return
			}
			if _, err = b.Write(buf[:n]); err != nil {
				return
			}
		}
	}()
	return &failWriteConn{a, limit}
}
func TestProbeAccounting(t *testing.T) {
	for _, limit := range []int{0, 3, 29} {
		r := probeUDPConn(context.Background(), echoProbe(t, limit))
		if r.OK || r.Sent != limit || r.Got != limit || r.LossPct != 0 || r.Cutoff != 0 {
			t.Fatal(r)
		}
	}
	var calls int
	r := measureGame(context.Background(), func(context.Context, netip.AddrPort) (net.Conn, error) {
		calls++
		if calls > 1 {
			return nil, errors.New("second endpoint unavailable")
		}
		return echoProbe(t, 30), nil
	})
	if calls != 2 || r.OK || r.Sent != 30 || r.Got != 30 || qualityCost(r) != 10000 {
		t.Fatal(r)
	}
}
func TestCancelledUDPSeries(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	a, b := net.Pipe()
	defer b.Close()
	defer a.Close()
	if r := probeUDPConn(ctx, a); r.OK || r.Sent != 0 || r.Got != 0 {
		t.Fatal(r)
	}
}
