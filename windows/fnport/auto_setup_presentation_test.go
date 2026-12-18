package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
)

func TestAutoSetupPresentationMissingDirectSample(t *testing.T) {
	res, _ := decideAutoSetupPlan(defaultSettings(), 0, nil, 100, "проверка пройдена",
		directServicesReport{EpicOK: true, YouTubeOK: true, DiscordOK: true}, nil, nil)
	if !res.Success || res.DirectPingMs != 0 {
		t.Fatalf("a successful route probe need not include a latency sample: %+v", res)
	}
	summary := strings.Join(res.SummaryLines, " ")
	if !strings.Contains(summary, "нет замера") || strings.Contains(summary, "0 мс") ||
		strings.Contains(summary, "не отвечает") || strings.Contains(summary, "игра без ВПН") {
		t.Fatalf("missing baseline misrepresented: %s", summary)
	}
	res.VPNPingMs = 62
	if got := strings.Join(autoSetupVisibleNotices(res), " "); !strings.Contains(got, "прямого замера до Epic нет") {
		t.Fatalf("positive VPN-only sample looked like a route comparison: %q", got)
	}
	res.DirectPingMs = 46
	if got := autoSetupVisibleNotices(res); len(got) != 0 {
		t.Fatalf("valid direct sample was hidden behind an absence warning: %q", got)
	}
}

func TestAutoSetupPresentationConflictPersistsEvenWithoutCompletedResult(t *testing.T) {
	const conflict = "ВПН «Radmin VPN (служба)»"
	deps := autoSetupDeps{
		skipConflict: true,
		conflict:     func() string { return conflict },
		adapterInfo: func(string) (wnet.IfaceInfo, error) {
			return wnet.IfaceInfo{}, errors.New("test adapter unavailable")
		},
	}
	report := func(string, string) {}
	out := runAutoSetup(context.Background(), nil, defaultSettings(), false, deps, report)
	if out.res == nil || out.res.Conflict != "" || out.res.SkippedConflict != conflict {
		t.Fatalf("skipped conflict lost during early return: %+v", out.res)
	}
	// The same notice is shown before optional details, even for a success.
	out.res.Success, out.res.DirectPingMs, out.res.VPNPingMs = true, 44, 63
	clone := (autoSetupSnapshot{Result: out.res}).clone()
	message := strings.Join(autoSetupVisibleNotices(clone.Result), " ")
	for _, want := range []string{"Radmin VPN (служба)", "не подтверждён", "из лобби"} {
		if !strings.Contains(message, want) {
			t.Fatalf("missing %q in result notice: %q", want, message)
		}
	}

	deps.skipConflict = false
	out = runAutoSetup(context.Background(), nil, defaultSettings(), false, deps, report)
	if out.res == nil || out.res.Conflict != conflict || out.res.SkippedConflict != "" ||
		len(autoSetupVisibleNotices(out.res)) != 0 || !strings.Contains(strings.Join(out.res.SummaryLines, " "), "в фоне") {
		t.Fatalf("blocked and skipped conflicts must remain distinct: %+v", out.res)
	}
}

func TestAutoSetupPresentationManualActionsDoNotPromiseLowerPing(t *testing.T) {
	if !strings.Contains(setupRecheckLabel, "Подобрать") ||
		!strings.Contains(setupRecheckNotice, "вернитесь в лобби") ||
		!strings.Contains(setupRecheckNotice, "может прервать соединение") ||
		!strings.Contains(setupRecheckNotice, "не измеряет пинг в текущем матче") {
		t.Fatal("auto setup looked like a live test")
	}
	if !strings.Contains(setupDirectSwitchLabel, "ВПН MatchRoute") || strings.Contains(setupDirectSwitchLabel, "пинг") {
		t.Fatal("unmeasured route must not be described as faster")
	}
}
