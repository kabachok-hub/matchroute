package main

import (
	"strings"
	"testing"
	"time"
)

func TestDesktopWARPReadinessSeparatesLiveAndProbe(t *testing.T) {
	manual := connectionSettings{Enabled: true, Protocol: "vless", AllIPv4: true}
	warp := connectionSettings{Enabled: true, Protocol: "warp", AllIPv4: true}
	const failure = "не подключился: не удалось установить туннель или определить выход WARP. Повтор через 300 с"
	const oldPass = "Проверка игрового UDP пройдена через WARP"
	result := &autoSetupResult{
		Success: true, AutoStarted: true, ReadyPct: 100, Headline: oldPass,
		ActionHint: "Игра и сервисы пойдут через ВПН с исключениями для российских сайтов.",
	}
	for _, tc := range []struct {
		name      string
		state     state
		conn      connectionSettings
		runtime   string
		wait, has bool
		want      desktopWARPReadiness
		title     string
	}{
		{"failed startup after probe", stateOn, warp, failure, false, false, desktopWARPUnavailable, "WARP не подключился"},
		{"initial warmup", stateOn, warp, "ищет выход…", true, false, desktopWARPPending, "WARP подключается"},
		{"reconnect after backoff", stateOn, warp, failure, true, false, desktopWARPPending, "WARP подключается"},
		{"just started with no snapshot", stateOn, warp, "", false, false, desktopWARPPending, "WARP подключается"},
		{"live wins over old error", stateOn, warp, failure, false, true, desktopWARPLive, "Туннель WARP запущен"},
		{"manual profile keeps current mode", stateOn, manual, failure, false, false, desktopWARPNotSelected, ""},
		{"off ignores stale error", stateOff, warp, failure, false, false, desktopWARPNotSelected, ""},
		{"starting is adapter state", stateStarting, warp, failure, false, false, desktopWARPNotSelected, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relay := &tcpRelay{}
			relay.state.Store(tc.runtime)
			relay.warpWait.Store(tc.wait)
			if tc.has {
				relay.warp.Store(&warpTunnel{})
			}
			c := &controller{st: tc.state, set: settings{Connection: tc.conn}, tcp: relay}
			got := c.desktopWARP()
			badge, title, body := got.header()
			if got != tc.want || title != tc.title {
				t.Fatalf("readiness %v, title %q, want %v, %q", got, title, tc.want, tc.title)
			}
			if got == desktopWARPUnavailable && (badge != colRed || !strings.Contains(strings.ToLower(body), "предыдущий тест")) {
				t.Fatalf("live failure not visible: %q, %q (%v)", title, body, badge)
			}
			if got == desktopWARPPending && badge != colYellow {
				t.Fatal("warm-up cannot appear green or failed")
			}
			if got == desktopWARPLive && !strings.Contains(body, "входа") {
				t.Fatal("live transport treated as confirmed match")
			}
			past, color := desktopSetupDisplay(result, tc.state, true, got)
			if got != desktopWARPNotSelected && (color != colMuted || past == result ||
				!strings.HasPrefix(past.Headline, "Предыдущая проверка: ") ||
				strings.Contains(past.ActionHint, "Игра и сервисы пойдут")) {
				t.Fatalf("probe became a live success for state %v, result %+v", got, past)
			}
		})
	}
	if result.Headline != oldPass || !result.Success || !result.AutoStarted {
		t.Fatal("rendering changed saved setup result")
	}
}

func TestDesktopWARPReadinessPreservesObservedMatch(t *testing.T) {
	now := time.Date(2026, 12, 19, 13, 30, 0, 0, time.UTC)
	for _, warp := range []desktopWARPReadiness{desktopWARPUnavailable, desktopWARPPending} {
		waiting := warp.waitingMatch(matchEvent{})
		if waiting.title == "" || strings.Contains(waiting.body, "нажмите «Играть»") {
			t.Fatalf("looked ready without a live tunnel: %+v", waiting)
		}
		if hint := desktopSetupMatchHint(warp, matchEvent{}, false); hint != waiting.body {
			t.Fatal("auto setup still invites a match while WARP is unavailable", hint)
		}
		for _, phase := range []matchPhase{searchingMatch, joinedSession, traveledSession, failedMatch, confirmedMatch, silentMatch, returnedMatch, previousMatch} {
			m := matchEvent{phase: phase, at: now.Add(-time.Second)}
			if got := warp.waitingMatch(m); got.title != "" || got.body != "" {
				t.Fatalf("WARP notice hid current evidence for match phase %v: %+v", phase, got)
			}
		}
	}
	m := matchEvent{phase: confirmedMatch, at: now.Add(-time.Second)}
	if got := desktopMatchOverview(now, m, matchHealth{}, gameGuide{}, true); got.title != "Матч подключён" || !strings.Contains(got.body, "маршрут не подтверждён") {
		t.Fatalf("independent game-log entry not preserved: %+v", got)
	}
	for _, warp := range []desktopWARPReadiness{desktopWARPNotSelected, desktopWARPLive} {
		if got := warp.waitingMatch(matchEvent{}); got.title != "" {
			t.Fatal("unwarranted WARP warning", got)
		}
	}
}
