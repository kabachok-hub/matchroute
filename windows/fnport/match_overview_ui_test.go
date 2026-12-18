package main

import (
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget/material"
	"github.com/YUNGSLXRD/fnport/windows/internal/fonts"
	"image"
	"strings"
	"testing"
	"time"
)

func TestDesktopMatchOverviewSeparatesSelectionAndLiveStatus(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	at := now.Add(-time.Second)
	freshLobby := gameGuide{phaseAt: at.Add(time.Millisecond), logAt: now, lobby: true}
	for _, tc := range []struct {
		name      string
		m         matchEvent
		guide     gameGuide
		selected  bool
		wantTitle string
		wantBody  string
	}{
		{"not selected", matchEvent{phase: waitingMatch}, gameGuide{}, false, "Подключение ещё не готово", "дождитесь"},
		{"selected does not imply actual", matchEvent{phase: waitingMatch}, gameGuide{}, true, "Маршрут выбран", "ещё не подтверждён"},
		{"search", matchEvent{phase: searchingMatch, at: at}, gameGuide{}, true, "Идёт поиск матча", "неизвестен"},
		{"assigned only", matchEvent{phase: joinedSession, at: at}, gameGuide{}, true, "Подключение к матчу", "неизвестен"},
		{"entered log, route unknown", matchEvent{phase: confirmedMatch, at: at}, gameGuide{}, true, "Матч подключён", "маршрут не подтверждён"},
		{"error before return", matchEvent{phase: failedMatch, at: at, code: "5", repair: true}, gameGuide{}, true, "Вернитесь в лобби", "ошибку №5"},
		{"explicit retry after return", matchEvent{phase: failedMatch, at: at, code: "1", repair: true}, freshLobby, true, "Вы в лобби", "Нажмите «Решить проблему»"},
		{"no fake retry button", matchEvent{phase: silentMatch, at: at}, gameGuide{}, true, "Вернитесь в лобби", "вкладке «Обзор»"},
		{"returned", matchEvent{phase: returnedMatch, at: at}, freshLobby, true, "Вы в лобби", "Матч завершён"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := desktopMatchOverview(now, tc.m, matchHealth{}, tc.guide, tc.selected)
			if got.title != tc.wantTitle || !strings.Contains(strings.ToLower(got.body), strings.ToLower(tc.wantBody)) {
				t.Fatalf("got %#v, want %q + %q", got, tc.wantTitle, tc.wantBody)
			}
		})
	}
}

func TestDesktopMatchReplyNeedsCurrentInboundAndOutbound(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	current := matchEvent{phase: confirmedMatch, at: now.Add(-time.Minute)}
	fresh := matchHealth{route: "selected is not actual", matchAt: current.at, sent: 15, received: 10,
		observed: now.Add(-time.Second), lastReply: now.Add(-2 * time.Second)}
	for _, tc := range []struct {
		name string
		m    matchEvent
		edit func(*matchHealth)
		want bool
	}{
		{"current fresh exchange", current, func(*matchHealth) {}, true},
		{"no replies", current, func(h *matchHealth) { h.received = 0 }, false},
		{"incoming only", current, func(h *matchHealth) { h.sent = 0 }, false},
		{"wrong match", current, func(h *matchHealth) { h.matchAt = h.matchAt.Add(-time.Second) }, false},
		{"stale", current, func(h *matchHealth) { h.lastReply = now.Add(-13 * time.Second) }, false},
		{"future snapshot", current, func(h *matchHealth) { h.observed = now.Add(time.Second) }, false},
		{"reply after observation", current, func(h *matchHealth) { h.lastReply = now }, false},
		{"searching is not entered", matchEvent{phase: searchingMatch, at: current.at}, func(*matchHealth) {}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := fresh
			tc.edit(&h)
			if got := desktopHasLiveMatchReply(now, tc.m, h); got != tc.want {
				t.Fatalf("reply = %v, want %v", got, tc.want)
			}
			if tc.want {
				copy := desktopMatchOverview(now, tc.m, h, gameGuide{}, true)
				if !strings.Contains(copy.body, "Игровой сервер отвечает") ||
					!strings.Contains(copy.body, "маршрут не подтверждён") {
					t.Fatal(copy)
				}
			}
		})
	}
}

func TestDesktopMatchSupplementRejectsStaleAndForeignClaims(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	m := matchEvent{phase: confirmedMatch, at: now.Add(-time.Minute)}
	fresh := matchHealth{matchAt: m.at, observed: now, lastReply: now.Add(-time.Second),
		lossAt: now.Add(-5 * time.Second), stalls: 1, sent: 15, received: 10}
	if got := desktopMatchSupplement(now, m, fresh); !strings.Contains(got, "снова отвечает") {
		t.Fatal(got)
	}
	stale := fresh
	stale.lastReply = now.Add(-20 * time.Second)
	stale.lossAt = now.Add(-25 * time.Second)
	if got := desktopMatchSupplement(now, m, stale); got != "" {
		t.Fatal("stale recovery became current:", got)
	}
	foreign := fresh
	foreign.matchAt = m.at.Add(-time.Second)
	foreign.quality = phaseQuality{at: now.Add(-5 * time.Second), hasPing: true, ping: 200}
	if got := desktopMatchSupplement(now, m, foreign); got != "" {
		t.Fatal("foreign match health leaked into notice:", got)
	}
	stale.quality = phaseQuality{at: m.at.Add(-time.Second), hasPing: true, ping: 200}
	if got := desktopMatchSupplement(now, m, stale); got != "" {
		t.Fatal("quality predates match:", got)
	}
	stale.quality.at = now.Add(-6 * time.Second)
	if got := desktopMatchSupplement(now, m, stale); !strings.Contains(got, "200") || strings.Contains(got, "снова отвечает") {
		t.Fatal("completed quality sample was replaced by a live claim:", got)
	}
}

func TestDesktopMatchNoticeLayoutsFitSyntheticViewport(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	th := material.NewTheme()
	th.Shaper = text.NewShaper(text.NoSystemFonts(), text.WithCollection(fonts.Collection()))
	th.Face = fonts.UI
	v := &view{th: th, ctl: &controller{st: stateOn, eng: &engine{}}, check: &checker{}}
	for _, size := range []image.Point{image.Pt(440, 300), image.Pt(700, 300)} {
		for _, phase := range []matchPhase{waitingMatch, searchingMatch, confirmedMatch, silentMatch, returnedMatch} {
			v.ctl.match = matchEvent{at: now.Add(-time.Second), phase: phase}
			var ops op.Ops
			gtx := layout.Context{Ops: &ops, Now: now, Metric: unit.Metric{PxPerDp: 1.25, PxPerSp: 1.25},
				Constraints: layout.Constraints{Max: size}}
			dims := v.matchNoticeCard(gtx)
			if dims.Size.X != size.X || dims.Size.Y < 45 || dims.Size.Y > size.Y {
				t.Fatalf("phase %d and limit %v gave %v", phase, size, dims.Size)
			}
		}
	}
}
