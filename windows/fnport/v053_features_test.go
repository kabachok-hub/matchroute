package main

import (
	"context"
	"image"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/layout"
	"gioui.org/op"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
)

func TestAutoSetupUIStartSyncAndManualToggle(t *testing.T) {
	prevIdx, prevAddr := wnet.PhysIndex, wnet.PhysAddr
	t.Cleanup(func() { wnet.PhysIndex, wnet.PhysAddr = prevIdx, prevAddr })
	s := defaultSettings()
	s.Fake = ""
	ctl := newController(s)
	ctl.persist = func(settings) error { return nil }

	unblock := make(chan struct{})
	doneAuto := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
		<-doneAuto
	})

	started := 0
	chk := &checker{
		startSelected: func() error { started++; return nil },
		autoFn: func(_ context.Context, cur settings, _ bool, _ bool, progress autoSetupProgress) autoSetupOutcome {
			defer close(doneAuto)
			progress("Этап 1/3 · Игра напрямую", "Тестовый замер линии")
			<-unblock
			next := cur
			next.Fake = "quic_initial_vk_com.bin"
			next.FakeTTL = 4
			next.Connection.Enabled = false
			return autoSetupOutcome{
				beaconsHit:   true,
				nextSettings: &next,
				res: &autoSetupResult{
					Success:          true,
					ReadyPct:         100,
					DirectGamePct:    100,
					DirectPingMs:     48,
					DirectServicesOK: true,
					ChosenMode:       "direct",
					Headline:         "Готовность: 100% — прямой режим без ВПН (минимальный пинг)",
					SummaryLines:     []string{"Прямой пинг до Epic (Европа): 48 мс"},
					ActionHint:       "Нажмите «Включить MatchRoute» и заходите в игру.",
					WinningFake:      "quic_initial_vk_com.bin",
					WinningTTL:       4,
				},
			}
		},
	}

	v := newView(ctl, &pinger{}, chk, nil, func() {})
	v.draftFor = 1
	router := new(input.Router)
	renderMain := func() {
		ops := new(op.Ops)
		gtx := connectionTestContext(router, ops)
		gtx.Constraints = layout.Exact(image.Pt(680, 900))
		v.mainTab(gtx)
		router.Frame(ops)
	}
	renderSettings := func() {
		ops := new(op.Ops)
		gtx := connectionTestContext(router, ops)
		gtx.Constraints = layout.Exact(image.Pt(680, 900))
		v.settingsTab(gtx)
		router.Frame(ops)
	}

	// Start auto-setup directly from Обзор (mainTab).
	v.autoSetupBtn.Click()
	renderMain()

	snap, _ := chk.autoState()
	if !snap.Running {
		t.Fatal("expected auto-setup to start on Обзор click")
	}

	// Switch to Настройки mid-run: settingsTab should keep manual diagnostics collapsed by default.
	renderSettings()
	if v.manualChecksOpen {
		t.Fatal("manual checks should stay collapsed by default")
	}

	// Complete auto-setup and ensure UI marks draft stale and unlocks result state.
	close(unblock)
	deadline := time.Now().Add(2 * time.Second)
	for {
		renderSettings()
		snap, wait := chk.autoState()
		if !snap.Running && snap.Result != nil && v.lastAutoGen == snap.Gen {
			if !snap.Result.AutoStarted || started != 1 {
				t.Fatal("one click did not start the selected profile exactly once")
			}
			if wait <= 0 {
				t.Fatal("expected beacon cooldown to arm when beaconsHit=true")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("auto-setup did not complete in UI; snap=%+v", snap)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if v.draftFor != 0 {
		t.Fatalf("expected settings draft to invalidate after auto-setup, got draftFor=%d", v.draftFor)
	}
	if got := ctl.settings(); got.Fake != "quic_initial_vk_com.bin" || got.FakeTTL != 4 || got.Connection.Enabled {
		t.Fatalf("applied settings mismatch: %+v", got)
	}

	// Toggle manual diagnostics open and verify frame renders cleanly without duplicate clickable panics.
	v.autoToggleManual.Click()
	renderSettings()
	if !v.manualChecksOpen {
		t.Fatal("expected manual checks toggle to open")
	}

	// Conflict abort path must NOT arm check cooldown, and UI supports Close Conflict + Skip buttons.
	closeCalled := false
	skipObserved := false
	chkConflict := &checker{
		autoFn: func(_ context.Context, cur settings, _ bool, skip bool, _ autoSetupProgress) autoSetupOutcome {
			skipObserved = skip
			if !skip && !closeCalled {
				return autoSetupOutcome{
					beaconsHit: false,
					res: &autoSetupResult{
						Success:  false,
						Conflict: "Zapret (winws.exe)",
						Headline: "Закройте Zapret (winws.exe) перед автонастройкой",
					},
				}
			}
			return autoSetupOutcome{
				beaconsHit: false,
				res: &autoSetupResult{
					Success:    true,
					ReadyPct:   100,
					ChosenMode: "direct",
					Headline:   "Готовность: 100%",
				},
			}
		},
	}
	ctl2 := newController(s)
	ctl2.persist = func(settings) error { return nil }
	v2 := newView(ctl2, &pinger{}, chkConflict, nil, func() {})
	v2.foreignTunnel = "Zapret (winws.exe)"
	v2.closeConflictFn = func() conflictCleanupReport {
		closeCalled = true
		return conflictCleanupReport{Closed: []string{"Zapret (winws.exe)"}, Remaining: ""}
	}

	render2 := func() {
		ops := new(op.Ops)
		gtx := connectionTestContext(router, ops)
		gtx.Constraints = layout.Exact(image.Pt(680, 900))
		v2.mainTab(gtx)
		router.Frame(ops)
	}

	if !chkConflict.startAuto(ctl2) {
		t.Fatal("failed to start conflict check")
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, wait := chkConflict.autoState()
		if !snap.Running && snap.Result != nil {
			if wait > 0 || !strings.Contains(snap.Result.Headline, "Zapret") {
				t.Fatalf("unexpected conflict cooldown/result: wait=%v res=%+v", wait, snap.Result)
			}
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Render conflict screen and click "Пропустить" to run immediately with skipConflict=true.
	render2()
	v2.autoSkipConflictBtn.Click()
	render2()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		render2()
		snap, _ := chkConflict.autoState()
		if !snap.Running && snap.Result != nil && snap.Result.Success {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !skipObserved {
		t.Fatal("expected Clicking Пропустить to re-run auto-setup with skipConflict=true")
	}

	// Also verify "Закрыть ... и продолжить" invokes cleanup and clears conflict state.
	v3 := newView(ctl2, &pinger{}, chkConflict, nil, func() {})
	v3.foreignTunnel = "Zapret (winws.exe)"
	closeCalled = false
	v3.closeConflictFn = func() conflictCleanupReport {
		closeCalled = true
		return conflictCleanupReport{Closed: []string{"Zapret (winws.exe)"}, Remaining: ""}
	}
	chkConflict.mu.Lock()
	chkConflict.auto.Result = &autoSetupResult{Conflict: "Zapret (winws.exe)", Headline: "Закройте Zapret (winws.exe) перед автонастройкой"}
	chkConflict.mu.Unlock()
	render3 := func() {
		ops := new(op.Ops)
		gtx := connectionTestContext(router, ops)
		gtx.Constraints = layout.Exact(image.Pt(680, 900))
		v3.mainTab(gtx)
		router.Frame(ops)
	}
	render3()
	v3.autoCloseConflictBtn.Click()
	render3()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		render3()
		snap, _ := chkConflict.autoState()
		if closeCalled && v3.foreignTunnel == "" && !snap.Running && snap.Result != nil && snap.Result.Success {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("expected autoCloseConflictBtn to clean up and auto-continue; closeCalled=%v foreign=%q", closeCalled, v3.foreignTunnel)
}
