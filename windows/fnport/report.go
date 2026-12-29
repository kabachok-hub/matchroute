package main

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/geo"
	"github.com/YUNGSLXRD/fnport/windows/internal/qos"
)

// Shared reports are rendered from fixed labels and measurements. The local
// log and arbitrary status/error text must never be treated as shareable data.

const issueURL = "https://github.com/kabachok-hub/matchroute/issues/new?template=provider-report.yml&setup=MatchRoute%20%D0%B4%D0%BB%D1%8F%20Windows"

// winVersion: "Windows 10.0.22631" (set by main_windows.go)
var winVersion = func() string { return "" }

var ipRe = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)

// maskAddresses: servers become aws-frankfurt and the like, every other address x.x.x.x
func maskAddresses(line string) string {
	return ipRe.ReplaceAllStringFunc(line, func(s string) string {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return "x.x.x.x"
		}
		if c := geo.City(a); c != "eu" {
			return "aws-" + c
		}
		if r := geo.CloudOf(a); r.Provider != "" {
			return "[" + r.Label() + "]"
		}
		return "x.x.x.x"
	})
}

func joinReplies(rs []int) string {
	if len(rs) == 0 {
		return "нет измерения"
	}
	var p []string
	for _, r := range rs {
		s := fmt.Sprint(qos.Got(r))
		if qos.IsShortTail(r) {
			s += " (одинаковый обрыв)"
		} else if qos.IsLossy(r) {
			s += " (потери)"
		}
		p = append(p, s)
	}
	return strings.Join(p, ", ")
}

func reportRound(round qos.Round) string {
	out := joinReplies(round.Results())
	var patterns []string
	for i, e := range round {
		if pat := replyPattern(e); pat != "" {
			patterns = append(patterns, fmt.Sprintf("проба %d — %s", i+1, pat))
		}
	}
	if len(patterns) > 0 {
		out += " (" + strings.Join(patterns, ", ") + ")"
	}
	return out
}

func (c *controller) report(r *checkResult) string {
	var b strings.Builder
	line := func(k, v string) { fmt.Fprintf(&b, "**%s**: %s\n", k, v) }
	head := "**MatchRoute для Windows** " + version
	if v := winVersion(); v != "" {
		head += ", " + v
	}
	b.WriteString(head + "\n")
	line("Провайдер, город, тип подключения", "<впишите>")
	s := c.settings()
	if r != nil {
		r.writeChecks(line)
	} else {
		line("Проверка провайдера", "нет завершённой проверки")
	}
	if s.Connection.Enabled || s.Warp.Enabled {
		proto := s.Connection.Protocol
		if !s.Connection.Enabled {
			proto = "warp"
		}
		line("Подключение при копировании ("+reportProtocol(proto)+")", "включено в настройках; это не подтверждает работу туннеля")
	}
	if s.Connection.Enabled && s.Connection.Epic {
		mode := "автоматически"
		if s.Connection.EpicAlways {
			mode = "все сервисы через подключение"
		}
		line("Режим сервисов Epic при копировании", mode)
	}
	if s.Connection.Enabled && s.Connection.EpicIslands {
		line("Творческие карты", "острова и подбор сначала через подключение")
	}
	if s.Connection.Enabled {
		routeMode := "выборочно"
		if s.Connection.tunnelsAllIPv4() {
			routeMode = "весь IPv4"
		}
		bypass := "нет"
		if s.Connection.BypassGames {
			bypass = "да"
		}
		line("Режим маршрутизации", routeMode+", игры напрямую: "+bypass)
		if s.Connection.Protocol == "warp" {
			mtuLabel := "по умолчанию (1280)"
			if s.Warp.MTU > 0 {
				mtuLabel = fmt.Sprint(s.Warp.MTU)
			}
			line("WARP MTU", mtuLabel)
		}
	}
	c.mu.Lock()
	skipped := c.lastSkippedConflict
	peers := c.health.peers
	trial := (*gameTrial)(nil)
	if c.eng != nil {
		trial = c.eng.trial
	}
	c.mu.Unlock()
	if skipped != "" {
		line("Конфликт при проверке", "пропущен ("+safeConflictCategory(skipped)+")")
	}
	if trial != nil {
		extra := fmt.Sprintf("исх/вх %d/%d", trial.sent.Load(), trial.received.Load())
		if trial.manualSkip.Load() {
			extra += ", исключён вручную"
		}
		if sk := trial.skippedNon9k.Load(); sk > 0 {
			extra += fmt.Sprintf(", игровых потоков вне 9000–9999: %d", sk)
		}
		line("MASQUE за запуск", extra)
	}
	if peers.Peers > 0 {
		line("UDP к адресам матча", fmt.Sprintf("адресов %d, потоков %d (в игровых сетях %d, порты 9k=%d / 15k=%d / др=%d), исх/вх %d/%d",
			peers.Peers, peers.Matched, peers.InRoutes, peers.Port9k, peers.Port15k, peers.PortOther, peers.Out, peers.In))
	}
	phase, status := "в настройках", "выключен"
	st, why := c.state()
	switch {
	case st == stateOn:
		phase, status = "в работе", "включён"
	case st == stateStarting:
		status = "включается"
	case why != "":
		status = "не удалось включить"
	}
	line("MatchRoute при копировании отчёта", status)
	line("Фейк и TTL сейчас ("+phase+")", c.reportFakeNow(s))
	t := c.totals()
	line("За этот запуск", fmt.Sprintf("%d соединений игры, %d без годного порта, %d замёрзло, %d переведено на новый порт, "+
		"%d из %d проверенных портов прошли", t.GameFlows, t.NoGood, t.Frozen, t.Remaps, t.Good, t.Tested))

	// Unlike the probe totals, these are actual game flows. Show both
	// directions across remaps without including the player's IP or port.
	flows := c.flows()
	if len(flows) == 0 && t.GameFlows == 0 {
		line("Игровой трафик", "MatchRoute пока не увидел игровых соединений. Для разбора ошибки входа скопируйте отчёт сразу после попытки с включённым MatchRoute.")
	} else if len(flows) > 0 {
		b.WriteString("\n<details><summary>Последние игровые соединения (пакеты за все смены порта)</summary>\n\n```\n")
		now := time.Now()
		for _, f := range flows[:min(8, len(flows))] {
			kind := "управление"
			if f.Match {
				kind = "матч"
			}
			extra := ""
			if r := geo.CloudOf(f.Server.Addr()); r.Provider != "" {
				extra += ", " + r.Label()
			}
			if f.Initial.packets > 0 {
				extra += fmt.Sprintf(", ожидание %d мс (очередь %d, сброс %d)", f.Initial.wait.Milliseconds(), f.Initial.packets, f.Initial.dropped)
			}
			fmt.Fprintf(&b, "%s %s, порт сервера %d, отправок %d, ответов %d, смен порта %d%s\n",
				reportAge(f.Started, now), kind, f.Server.Port(), f.Out, f.In, f.Remaps, extra)
		}
		b.WriteString("```\n</details>\n")
	}

	b.WriteString("\nИсходный журнал и имена адаптеров в отчёт не включены.\n")
	return b.String()
}

func (r *checkResult) writeChecks(line func(string, string)) {
	s := r.Settings
	if r.Adapter != "" {
		line("Сетевой адаптер при проверке", "определён; имя скрыто")
	}
	if r.AdapterWarning != "" {
		switch r.AdapterWarning {
		case "Выбранный адаптер похож на VPN.", "Выбранный адаптер похож на VPN. Проверка не показывает, как Epic работает без него.":
			line("Маршрут проверки", "Выбранный адаптер похож на VPN.")
		default:
			line("Маршрут проверки", "Маршрут проверки не подтверждён.")
		}
	}
	line("Роутер сохраняет порт", map[string]string{"yes": "да", "no": "нет, меняет", "unknown": "не удалось узнать"}[r.PortKept])
	if len(r.Epic) > 0 {
		var ep []string
		for _, e := range r.Epic {
			ep = append(ep, reportEpic(e))
		}
		line("Сервисы Epic "+r.epicPath(), strings.Join(ep, "; "))
	}
	if len(r.EpicWarp) > 0 {
		var ep []string
		for _, e := range r.EpicWarp {
			ep = append(ep, reportEpic(e))
		}
		line("Сервисы Epic через WARP", strings.Join(ep, "; "))
	}
	var ctl []string
	for _, c := range r.Control {
		detail := reportRound(c.Round)
		if len(c.Fast) > 0 {
			detail = reportRound(c.Fast) + " → медленный повтор " + detail
		}
		if n := c.cutoff(); n != 0 {
			detail += fmt.Sprintf(" (повторная остановка после №%d)", n)
		}
		ctl = append(ctl, reportCity(c.City)+" "+detail)
	}
	line("Без фейка (ответов из 30)", strings.Join(ctl, "; "))
	for i, sc := range r.Scans {
		var st []string
		for _, t := range sc.Steps {
			st = append(st, fmt.Sprintf("TTL %d: %s", t.TTL, joinReplies(t.Replies)))
		}
		k := "С фейком " + reportFake(sc.Fake)
		if i > 0 {
			k = "Запасной фейк " + reportFake(sc.Fake)
		}
		line(k+" ("+reportCity(r.FakeCity)+")", strings.Join(st, "; "))
		if len(sc.KillControl) > 0 {
			line("Контроль после тишины с фейком", joinReplies(sc.KillControl))
		}
	}
	if r.FakeCheck != nil {
		line("Сравнение на одном маяке", fmt.Sprintf("%s: без фейка %s; с %s при TTL %d: %s (ответов из 30)", reportCity(r.FakeCity), joinReplies(r.FakeControl), reportFake(r.FakeFile), r.FakeCheck.TTL, joinReplies(r.FakeCheck.Replies)))
	}
	res := map[string]string{"yes": "в пробах маяка ответы прекращались", "no": "на маяках заморозки нет", "no_reply": "маяки не ответили", "unclear": "неясно"}[r.Freeze]
	if f := map[string]string{"works": "две полные серии с фейком прошли", "kills": "фейк убивает соединения", "fails": "фейк не помогает",
		"partial": "смешанные ответы с фейком, без рекомендации менять TTL", "unclear": "влияние фейка на маяк неясно", "harmless": "маяк отвечает с фейком", "lower": "при текущем TTL ответы пропали, меньший прошел две серии"}[r.Fake]; f != "" {
		res += ", " + f
	}
	switch {
	case r.Fake == "works":
		res += fmt.Sprintf(", TTL %d (две полные серии)", r.TTL)
	case r.Fake == "lower":
		res += fmt.Sprintf(" %d", r.TTL)
	}
	line("Итог", res)
	set := fmt.Sprintf("TTL %d, ", s.FakeTTL)
	if s.Fake == "" {
		set += "фейк выключен"
	} else {
		set += "фейк " + reportFake(s.Fake)
	}
	if s.Passthrough {
		set += ", только пропуск"
	}
	line("Настройки при проверке", set)
	line("Применение проверки", "сама проверка не меняет фейк и TTL; рекомендация применяется только по кнопке")
}

// Append the game summary to the fnport snapshot taken at the time of the click.
func (s fortniteSnapshot) withFortniteAttempts(report string, attempts []fortniteAttempt) string {
	if len(attempts) == 0 {
		return report + "\n**Вход в Fortnite**: в FortniteGame.log не найдены итоги недавних попыток.\n"
	}
	var b strings.Builder
	b.WriteString(report)
	b.WriteString("\nПопытки перечислены по порядку, без местного времени. Попытка без итоговой записи может отсутствовать.\n")
	hasPeers, hasRoutes := false, false
	now := time.Now()
	for i, a := range attempts {
		fmt.Fprintf(&b, "\n**Fortnite, попытка %d** (%s): %s\n", i+1, reportAge(a.at, now), a.description())
		a.writeEntry(&b)
		if s.writeRoutes(&b, a) {
			hasRoutes = true
		}
		s.writeComparison(&b, a)
		hasPeers = hasPeers || len(a.peers) != 0
	}
	if hasRoutes {
		b.WriteString("\nПоказаны новые TCP-соединения, которые увидел fnport. «Напрямую» означает без туннеля fnport. Сервисы могут обслуживать и другие запросы. Объём указан за всё время завершённых соединений со счётчиком.\n")
	}
	if hasPeers {
		b.WriteString("\nАдрес в журнале игры сам по себе не подтверждает отправку UDP. Из закрытых UDP-соединений fnport хранит только игровые.\n")
	}
	return b.String()
}
