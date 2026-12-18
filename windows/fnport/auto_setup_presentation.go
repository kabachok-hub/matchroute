package main

import (
	"fmt"
	"strings"

	"github.com/YUNGSLXRD/fnport/windows/internal/qos"
)

const (
	setupRecheckLabel            = "Подобрать маршрут заново"
	setupRecheckNotice           = "Сначала вернитесь в лобби. Подбор проверит другие варианты и может прервать соединение; он не измеряет пинг в текущем матче."
	setupContinueConflictLabel   = "Продолжить"
	setupDirectSwitchLabel       = "Отключить ВПН MatchRoute для игры"
	settlementNoDirectComparison = "Пинг маршрутов не сравнить: прямого замера до Epic нет."
)

// Fixed category only — never emit a raw third-party product or process name.
func safeConflictCategory(raw string) string {
	low := strings.ToLower(raw)
	switch {
	case strings.Contains(low, "прокси"):
		return "системный прокси"
	case strings.Contains(low, "zapret"), strings.Contains(low, "goodbyedpi"), strings.Contains(low, "byedpi"), strings.Contains(low, "spoofdpi"), strings.Contains(low, "dpi"):
		return "обход DPI"
	default:
		return "сторонний ВПН"
	}
}

// Show the direct-game switch on Overview only when full-IPv4 is active outside
// an ongoing match search and direct latency looks cleanly >= 20 ms faster.
func offerDirectOnOverview(res *autoSetupResult, curConn connectionSettings, match matchEvent, health matchHealth, trial *gameTrial) (bool, string) {
	if !curConn.Enabled || !curConn.tunnelsAllIPv4() || curConn.BypassGames {
		return false, ""
	}
	if match.phase == searchingMatch || match.phase == joinedSession || match.phase == traveledSession {
		return false, ""
	}
	if trial != nil {
		if pick := trial.pick.Load(); pick != nil {
			if pick.route == directPath {
				return false, ""
			}
			if sel := pick.diagnostics; sel != nil && sel.Direct.Received >= 2*qos.Pkts && sel.Direct.MedianMS > 0 {
				cmp := 0
				if pick.route == relayPath && sel.Masque.MedianMS > 0 {
					cmp = sel.Masque.MedianMS
				} else if sel.Warp.MedianMS > 0 {
					cmp = sel.Warp.MedianMS
				}
				if health.quality.hasPing && health.quality.ping > float64(cmp) {
					cmp = int(health.quality.ping)
				}
				if cmp-sel.Direct.MedianMS >= 20 {
					return true, fmt.Sprintf("Прямой тест до Epic — %d мс (ниже текущего %d мс). В лобби можно отключить ВПН для игры.", sel.Direct.MedianMS, cmp)
				}
			}
		}
	}
	if res != nil && res.DirectGamePct >= 40 && res.DirectPingMs > 0 {
		cmp := res.VPNPingMs
		if health.quality.hasPing && int(health.quality.ping) > cmp {
			cmp = int(health.quality.ping)
		}
		if cmp-res.DirectPingMs >= 20 {
			return true, fmt.Sprintf("Базовый пинг до Epic — %d мс (ниже %d мс). В лобби можно отключить ВПН для игры.", res.DirectPingMs, cmp)
		}
	}
	return false, ""
}

func autoSetupDirectPingLine(ms int) string {
	if ms <= 0 {
		return "Базовый пинг до Epic (Европа): нет замера."
	}
	return fmt.Sprintf("Базовый пинг до Epic (Европа): %d мс.", ms)
}

// Shown in the card even when a successful result's details are collapsed.
func autoSetupVisibleNotices(res *autoSetupResult) []string {
	if res == nil {
		return nil
	}
	var lines []string
	if res.SkippedConflict != "" {
		lines = append(lines, fmt.Sprintf("Проверка продолжилась с конфликтом (%s). Замер без стороннего ПО не подтверждён. Для сравнения закройте его и повторите подбор из лобби.", res.SkippedConflict))
	}
	if res.VPNPingMs > 0 && res.DirectPingMs <= 0 {
		lines = append(lines, settlementNoDirectComparison)
	}
	return lines
}
