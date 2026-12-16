package main

import (
	"image"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/layout"
	"gioui.org/op"
)

func TestQuickSetupDoesNotAbortSameFrameWhenStartingCheck(t *testing.T) {
	s := defaultSettings()
	s.Fake = ""
	ctl := newController(s)
	ctl.persist = func(settings) error { return nil }

	unblock := make(chan struct{})
	doneCheck := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
		<-doneCheck
	})

	chk := &checker{
		runFn: func(settings) *checkResult {
			defer close(doneCheck)
			<-unblock
			return &checkResult{Freeze: "no"}
		},
	}
	v := newView(ctl, &pinger{}, chk, nil, func() {})
	v.quickSetupRunning = true
	v.quickSetupMsg = "Шаг 1/2: подбираю самый быстрый ВПН-профиль для сервисов…"
	done := make(chan profileCheckResult, 1)
	done <- profileCheckResult{before: s, message: "WARP — WARP не подключился"}
	v.profileCheck.done = done

	router := new(input.Router)
	render := func() {
		ops := new(op.Ops)
		gtx := connectionTestContext(router, ops)
		gtx.Constraints = layout.Exact(image.Pt(680, 900))
		v.settingsTab(gtx)
		router.Frame(ops)
	}
	render()

	if !v.quickSetupRunning {
		t.Fatalf("quickSetupRunning flipped false on the same frame Step 2 started (msg=%q)", v.quickSetupMsg)
	}
	if v.quickSetupDone != nil || strings.Contains(v.quickSetupMsg, "Готово:") {
		t.Fatalf("quickSetup completed prematurely against nil checkResult: msg=%q", v.quickSetupMsg)
	}
	if running, _, _, _ := chk.state(); !running {
		t.Fatal("expected Step 2 provider check to be running")
	}

	// Let Step 2 finish and verify quick setup transitions cleanly to done.
	close(unblock)
	deadline := time.Now().Add(2 * time.Second)
	for v.quickSetupRunning && time.Now().Before(deadline) {
		render()
		time.Sleep(5 * time.Millisecond)
	}
	if v.quickSetupRunning || v.quickSetupErr || !strings.Contains(v.quickSetupMsg, "Готово:") {
		t.Fatalf("expected clean completion after Step 2, got running=%v err=%v msg=%q", v.quickSetupRunning, v.quickSetupErr, v.quickSetupMsg)
	}

	// Test cooldown path: when check is within cooldown and returns false, fail gracefully instead of reporting fake success.
	v2 := newView(ctl, &pinger{}, &checker{finished: time.Now()}, nil, func() {})
	v2.quickSetupRunning = true
	v2.startQuickSetupCheck()
	if v2.quickSetupRunning || !v2.quickSetupErr || !strings.Contains(v2.quickSetupMsg, "на паузе") {
		t.Fatalf("expected graceful cooldown error, got running=%v err=%v msg=%q", v2.quickSetupRunning, v2.quickSetupErr, v2.quickSetupMsg)
	}
}
