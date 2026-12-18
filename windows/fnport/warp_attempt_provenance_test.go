package main

import "testing"

func TestWarpSetupDoesNotPromoteFailedRememberedAttempt(t *testing.T) {
	hint := &rememberedWarpAdaptive{MTU: 1200, StrongObfuscation: true, I1: "remembered-test-value"}
	for _, tc := range []struct {
		name      string
		works     bool
		wantCalls int
	}{
		{name: "failed remembered attempt and healthy base", wantCalls: 2},
		{name: "remembered attempt actually works", works: true, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			base := warpSettings{}
			good := &warpTunnel{}
			w, err := startWarpWithRemembered(base, hint, func(ws warpSettings) (*warpTunnel, error) {
				calls++
				if ws.MTU == hint.MTU && !tc.works {
					return nil, errWarpNoExit
				}
				return good, nil
			})
			if err != nil || w != good || calls != tc.wantCalls {
				t.Fatalf("unexpected startup: same tunnel %t, calls %d, err %v", w == good, calls, err)
			}
			var eval vpnEvalResult
			eval.collectWarpAttempt(base, w)
			target := base
			applyAdaptiveWarp(&target, eval)
			if tc.works {
				if target.MTU != hint.MTU || !target.StrongObfuscation || target.I1 != hint.I1 {
					t.Fatal("only the chosen, verified remembered attempt should be copied")
				}
			} else if target.MTU != 0 || target.StrongObfuscation || target.I1 != "" {
				t.Fatal("failed remembered attempt became the settings for the next run")
			}
		})
	}
}

func TestWarpSetupProvenancePreservesExplicitSettings(t *testing.T) {
	current := warpSettings{MTU: 1370, StrongObfuscation: true, I1: "user-test-value"}
	active := &warpTunnel{attempt: warpAttemptConfig{mtu: 1200, strong: true, i1: "test-value"}}
	var eval vpnEvalResult
	eval.collectWarpAttempt(current, active)
	before := current
	applyAdaptiveWarp(&current, eval)
	if current.MTU != before.MTU || current.StrongObfuscation != before.StrongObfuscation || current.I1 != before.I1 {
		t.Fatal("provenance collection unexpectedly replaced explicit settings")
	}
}
