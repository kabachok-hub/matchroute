package main

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/qos"
)

func TestReportHidesAddresses(t *testing.T) {
	if got := maskAddresses("игра 18.157.38.117:15036 (у игры порт 60325) с 192.168.1.137 и 5.6.7.8"); got !=
		"игра aws-frankfurt:15036 (у игры порт 60325) с x.x.x.x и x.x.x.x" {
		t.Fatal(got)
	}
	logf("соединение 13.41.10.112:9082 с порта 44270 замёрзло (ушло 64, пришло 25), ПК 192.168.1.137")
	c := newController(defaultSettings())
	r := finish(&checkResult{PortKept: "yes", Freeze: "yes", Fake: "works", TTL: 4, WorksFrom: 3, FakeFile: "quic_initial_vk_com.bin",
		FakeCity: "Франкфурт", Control: []cityReplies{
			{City: "Франкфурт", Round: qos.Round{1<<25 - 1, 1<<25 - 1}},
			{City: "Лондон", Fast: qos.Round{1<<12 - 1, 1<<25 - 1}, Round: qos.Round{1<<30 - 1, 1<<30 - 1}},
			{City: "Париж", Fast: qos.Round{1<<12 - 1, 1<<12 - 1}},
		},
		Scans: []fakeScan{{Fake: "quic_initial_vk_com.bin", Steps: []ttlReplies{{3, []int{30, 25, 25, 30}}}}}, Settings: defaultSettings()}, defaultSettings())
	rep := c.report(r)
	for _, want := range []string{"**Роутер сохраняет порт**: да", "Франкфурт 25, 25", "проба 1 — только первые 25", "Лондон 12, 25", "медленный повтор 30, 30", "медленный повтор нет измерения", "TTL 3: 30, 25, 25, 30", "TTL 4 (две полные серии)",
		"Исходный журнал и имена адаптеров в отчёт не включены"} {
		if !strings.Contains(rep, want) {
			t.Errorf("no %q in\n%s", want, rep)
		}
	}
	if strings.Contains(rep, "192.168.") || strings.Contains(rep, "13.41.10.112") {
		t.Errorf("an address leaked:\n%s", rep)
	}
}

func TestReportKeepsSystemTunnelAtCheckTime(t *testing.T) {
	ok := []epicResult{{"вход", "ok", 1024}}
	r := finish(&checkResult{
		Adapter: "happ-tun", AdapterWarning: "Выбранный адаптер похож на VPN.",
		Epic: ok, EpicWarp: ok, Freeze: "unclear",
	}, defaultSettings())
	rep := newController(defaultSettings()).report(r)
	header, _, _ := strings.Cut(rep, "<details>")
	for _, s := range []string{header, strings.Join(r.Summary, " ")} {
		if !strings.Contains(s, "без встроенного WARP") || !strings.Contains(s, "похож на VPN") ||
			strings.Contains(s, "Сервисы Epic напрямую") || strings.Contains(s, "WARP не нужен") {
			t.Fatal("system tunnel reported as a direct connection", s)
		}
	}
	if strings.Contains(header, "happ-tun") || !strings.Contains(header, "имя скрыто") {
		t.Fatal("adapter alias exposed or check-time evidence lost")
	}
}

func TestReportSeparatesGameFlowsFromChecks(t *testing.T) {
	c := newController(defaultSettings())
	r := &checkResult{Settings: defaultSettings(), Freeze: "no"}
	c.err = "private detail"
	c.stats.Tested, c.stats.Good = 4, 4
	rep := c.report(r)
	if !strings.Contains(rep, "не удалось включить") || !strings.Contains(rep, "пока не увидел игровых соединений") || strings.Contains(rep, c.err) {
		t.Fatal("probes presented as a match or private error exposed")
	}
	c.history = []flowInfo{
		{Server: netip.MustParseAddrPort("192.0.2.12:15038"), Out: 68, Remaps: 2},
		{Server: netip.MustParseAddrPort("192.0.2.12:9038"), Match: true, GamePort: 51322, Out: 71, In: 2},
	}
	c.stats.GameFlows = 2
	rep = c.report(r)
	if !strings.Contains(rep, "управление, порт сервера 15038, отправок 68, ответов 0, смен порта 2") ||
		!strings.Contains(rep, "матч, порт сервера 9038, отправок 71, ответов 2") ||
		strings.Contains(rep, "192.0.2.12") || strings.Contains(rep, "пока не увидел игровых соединений") {
		t.Fatal("missing or unmasked game flows")
	}
}

func TestReportPromptAfter20Minutes(t *testing.T) {
	var p reportPanel
	since := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	if p.showPrompt(stateOff, since, since.Add(30*time.Minute)) {
		t.Fatal("prompt must not show when off")
	}
	if p.showPrompt(stateOn, since, since.Add(19*time.Minute+59*time.Second)) {
		t.Fatal("prompt showed before 20 minutes")
	}
	if !p.showPrompt(stateOn, since, since.Add(20*time.Minute)) {
		t.Fatal("prompt did not show at 20 minutes")
	}
	p.fromMain = true
	if p.showPrompt(stateOn, since, since.Add(25*time.Minute)) {
		t.Fatal("prompt conflicted with manual overview report")
	}
	p.fromMain = false
	p.promptSent = true
	if p.showPrompt(stateOn, since, since.Add(25*time.Minute)) {
		t.Fatal("prompt showed again after sending")
	}
	p.fromPrompt = true
	p.id = "MR-0123456789AB"
	if !p.showPrompt(stateOn, since, since.Add(25*time.Minute)) {
		t.Fatal("prompt hid confirmation before dismiss")
	}
	p.promptDismissed = true
	if p.showPrompt(stateOn, since, since.Add(25*time.Minute)) {
		t.Fatal("prompt ignored dismiss")
	}
}
