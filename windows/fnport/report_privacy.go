package main

import (
	"fmt"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/fakes"
	"github.com/YUNGSLXRD/fnport/windows/internal/support"
	"github.com/YUNGSLXRD/fnport/windows/internal/vpn"
)

// Both the clipboard and upload use the validated event schema. Don't append a UI
// status line: such strings are intended for the local screen and may hold details
// from the network, settings, or errors. The short summary contains counters only.
func (c *controller) copiedReportText(now time.Time, r *checkResult, auto *autoSetupResult) string {
	text := c.report(r) + "\n" + c.shortReportAt(now) + "\n"
	if s := c.supportSnapshot(now, auto); s.Valid() {
		text += "\n" + previewText(s) + "\n"
	}
	return text
}

// Shared diagnostics express age but never include the local wall clock.
// Only fixed labels and counts. Never leak a provider, conflict name or raw error.
func setupForChat(r *autoSetupResult) string {
	if r == nil || r.Success {
		return ""
	}
	switch {
	case r.Conflict != "":
		return " Настройка остановилась из-за другого сетевого подключения."
	case r.TestedNodes == 0 && r.DirectPingMs == 0:
		return " Настройка не завершена. Замеров узлов и прямого пинга нет."
	case r.TestedNodes == 0:
		return fmt.Sprintf(" Прямой тест %d мс. Проверенных узлов ВПН нет.", r.DirectPingMs)
	case r.DNSOnly:
		return " Ответил только DNS. Игровой UDP не подтверждён."
	default:
		return fmt.Sprintf(" Проверено узлов ВПН %d, прошли игровую проверку %d.", r.TestedNodes, r.GameNodes)
	}
}

func reportAge(at, now time.Time) string {
	switch age := now.Sub(at); {
	case at.IsZero() || age < 0:
		return "время неизвестно"
	case age < time.Minute:
		return "меньше минуты назад"
	case age < 24*time.Hour:
		return fmt.Sprintf("%d мин. назад", int(age/time.Minute))
	default:
		return "больше суток назад"
	}
}

func reportProtocol(p string) string {
	switch p {
	case "warp", "amneziawg", "wireguard", "vless", "hysteria2", "anytls", "tuic", "shadowsocks", "trojan", "socks":
		return vpn.ProtocolLabel(p)
	}
	return "другой"
}

func reportCity(city string) string {
	switch city {
	case "Франкфурт", "Лондон", "Париж", "Европа":
		return city
	}
	return "тестовый узел"
}

// Built-ins can be named, whereas a user-chosen filename can contain anything.
var reportFakeLabels = func() map[string]string {
	labels := map[string]string{}
	for _, f := range fakes.Load() {
		labels[f.Name] = fakes.Label(f.Name)
	}
	return labels
}()

func reportFake(name string) string {
	if label, ok := reportFakeLabels[name]; ok {
		return label
	}
	return "пользовательский"
}

func (c *controller) reportFakeNow(s settings) string {
	switch {
	case s.Passthrough:
		return "без проверок и фейка (обработка выполняется на роутере)"
	case s.Fake == "":
		return "без фейка"
	}
	ttl := s.FakeTTL
	c.mu.Lock()
	if c.eng != nil && c.eng.prober != nil {
		ttl = c.eng.prober.fakeTTL()
	}
	c.mu.Unlock()
	return fmt.Sprintf("фейк %s, TTL %d", reportFake(s.Fake), ttl)
}

func reportEpic(e epicResult) string {
	label := "сервис"
	for _, probe := range epicProbes {
		if e.Label == probe.Label {
			label = probe.Label
			break
		}
	}
	switch e.State {
	case "ok", "dns", "connect", "tls", "frozen":
		return label + ": " + epicStateRU(e)
	}
	return label + ": нет результата"
}

func reportErrorCode(code string) string {
	if len(code) == 0 || len(code) > 2 || code[0] == '0' {
		return ""
	}
	for i := range len(code) {
		if code[i] < '0' || code[i] > '9' {
			return ""
		}
	}
	return code
}

func fallbackSnapshotText(s support.Report) string {
	if !s.Valid() {
		return ""
	}
	// The first lines and at most one event from this exact preview. No second
	// controller read, no new fields, and no credentials or raw status strings.
	s.Selection, s.CurrentRegion = nil, nil
	s.LogState, s.NetworkChanged, s.RelayOut, s.RelayIn = "", false, 0, 0
	if n := len(s.Events); n > 1 {
		s.Events = s.Events[n-1:]
	}
	return previewText(s)
}
