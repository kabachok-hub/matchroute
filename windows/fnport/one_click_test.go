package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
)

func TestOneClickSearch(t *testing.T) {
	var list []profileCheckCandidate
	for i := 0; i < 36; i++ {
		list = append(list, profileCheckCandidate{label: fmt.Sprint(i), ping: time.Millisecond, conn: connectionSettings{Protocol: "socks", Config: []byte(fmt.Sprintf(`{"server":"node%d.example"}`, i))}})
	}
	good := vpnEvalResult{RequiredOK: true, AllServicesOK: true, UDP: tunnelUDPReport{OK: true, Got: 30, Sent: 30, MedianRTT: 40 * time.Millisecond}}
	progress := func(string, string) {}
	for _, tc := range []struct {
		successAt int
		depth     searchMode
	}{{1, quickSearch}, {3, extendedSearch}, {17, deepSearch}, {32, deepSearch}} {
		calls := 0
		result := searchAutomatically(context.Background(), list, nil, "", 10, directServicesReport{}, progress, func(ctx context.Context, _ profileCheckCandidate) vpnEvalResult {
			calls++
			if calls == tc.successAt {
				if modeFor(ctx) != tc.depth {
					t.Fatal("wrong automatic depth", modeFor(ctx))
				}
				return good
			}
			return vpnEvalResult{}
		})
		if calls != tc.successAt || len(result) != calls || !result[calls-1].UDP.OK {
			t.Fatal("unexpected attempts", calls)
		}
	}
	warp := []profileCheckCandidate{{label: "WARP", conn: connectionSettings{Protocol: "warp"}}}
	var rounds []int
	result := searchAutomatically(context.Background(), warp, nil, "", 0, directServicesReport{}, progress, func(ctx context.Context, _ profileCheckCandidate) vpnEvalResult {
		rounds = append(rounds, modeFor(ctx).plan().rounds)
		if len(rounds) == 3 {
			return good
		}
		return vpnEvalResult{RequiredOK: true, UDP: tunnelUDPReport{DNSUDPOnly: true}}
	})
	if fmt.Sprint(rounds) != "[2 3 4]" || len(result) != 1 || !result[0].UDP.OK {
		t.Fatal(rounds, result)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if len(searchAutomatically(ctx, list, nil, "", 0, directServicesReport{}, progress, func(context.Context, profileCheckCandidate) vpnEvalResult { t.Fatal("cancel ignored"); return good })) != 0 {
		t.Fatal("canceled verdict")
	}
}

func TestOneClickStartFailureRestoresOffProfile(t *testing.T) {
	idx, ip := wnet.PhysIndex, wnet.PhysAddr
	t.Cleanup(func() { wnet.PhysIndex, wnet.PhysAddr = idx, ip })
	original := defaultSettings()
	ctl := newController(original)
	ctl.persist = func(settings) error { return nil }
	started := 0
	k := &checker{startSelected: func() error { started++; return errors.New("test startup failure") }}
	k.autoFn = func(_ context.Context, s settings, _, _ bool, _ autoSetupProgress) autoSetupOutcome {
		s.FakeTTL++
		return autoSetupOutcome{res: &autoSetupResult{Success: true}, nextSettings: &s}
	}
	if !k.startAuto(ctl) {
		t.Fatal("no start")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ := k.autoState()
		if !snap.Running {
			if snap.Result == nil || snap.Result.Success || started != 1 || ctl.settings().FakeTTL != original.FakeTTL {
				t.Fatal("rollback failed")
			}
			return
		}
		time.Sleep(time.Millisecond * 5)
	}
	t.Fatal("no result")
}
