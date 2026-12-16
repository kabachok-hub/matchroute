package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestWarpAdaptiveMemoryRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "warp-adaptive.json")
	netKey := "192.168.1.50"
	ws := warpSettings{StrongObfuscation: true, MTU: 1200, I1: "<b 0xc0>"}
	saveWarpAdaptiveTo(path, netKey, ws)

	got, ok := loadWarpAdaptiveFrom(path, netKey)
	if !ok {
		t.Fatal("expected remembered adaptive WARP mode to load")
	}
	if !got.StrongObfuscation || got.MTU != 1200 || got.I1 != "<b 0xc0>" {
		t.Fatalf("unexpected loaded adaptive WARP mode: %+v", got)
	}
	if _, wrongNet := loadWarpAdaptiveFrom(path, "10.0.0.5"); wrongNet {
		t.Fatal("adaptive WARP mode leaked across different networks")
	}
}

func TestWorksContextFastRespectsParentCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := &warpTunnel{}
	defer w.close()

	// Ensure cancelled ctx and nil network stack return false immediately instead of blocking.
	done := make(chan bool, 1)
	go func() {
		done <- w.worksContextFast(ctx)
	}()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("expected worksContextFast to return false on canceled ctx")
		}
	case <-time.After(time.Second):
		t.Fatal("worksContextFast blocked")
	}
}
