package main

import (
	"fmt"
	"strconv"
	"time"
)

type matchOverviewCopy struct {
	title, body string
}

// A response from a current match is evidence of exchange, not of which route
// carried it. The selected route and health.route are never used as attribution.
func desktopHasLiveMatchReply(now time.Time, m matchEvent, health matchHealth) bool {
	return m.phase == confirmedMatch && !m.at.IsZero() && health.matchAt.Equal(m.at) &&
		health.sent > 0 && health.received > 0 &&
		!health.observed.Before(m.at) && !health.observed.After(now) &&
		!health.lastReply.Before(m.at) && !health.lastReply.After(health.observed) &&
		now.Sub(health.lastReply) < 12*time.Second
}

func desktopMatchSupplement(now time.Time, m matchEvent, health matchHealth) string {
	if m.phase != confirmedMatch || m.at.IsZero() || !health.matchAt.Equal(m.at) {
		return ""
	}
	if m.detail != "" {
		return m.detail + " Проверяйте другой маршрут только в лобби."
	}
	if health.stalls > 0 && health.lossAt.After(m.at) && health.lastReply.After(health.lossAt) &&
		desktopHasLiveMatchReply(now, m, health) {
		return "Сервер снова отвечает после паузы."
	}
	if health.quality.hasPing && health.quality.ping >= 90 && !health.quality.at.Before(m.at) &&
		now.Sub(health.quality.at) >= 4*time.Second {
		if stats := health.quality.summary(); stats != "" {
			return stats + " Если мешает задержка, проверьте другой маршрут из лобби."
		}
	}
	return ""
}

// The common desktop flow is read-only. Actions and recovery eligibility
// remain in the controller; a screen update never selects a different route.
func desktopMatchOverview(now time.Time, m matchEvent, health matchHealth, guide gameGuide, selected bool) matchOverviewCopy {
	switch m.phase {
	case waitingMatch:
		if !selected {
			return matchOverviewCopy{"Подключение ещё не готово", "Дождитесь готовности, затем начните поиск в Fortnite."}
		}
		action := "Откройте Fortnite и начните поиск матча."
		if guide.lobby && !guide.logAt.IsZero() && !guide.logAt.After(now) && now.Sub(guide.logAt) < 45*time.Second {
			action = "В Fortnite нажмите «Играть»."
		}
		return matchOverviewCopy{"Маршрут выбран", action + " В матче он ещё не подтверждён."}
	case searchingMatch:
		return matchOverviewCopy{"Идёт поиск матча", "Дождитесь подключения к серверу. Фактический маршрут пока неизвестен."}
	case joinedSession, traveledSession:
		if m.repair {
			return matchOverviewCopy{"Вход в матч не подтверждён", "Если Fortnite показал ошибку, вернитесь в лобби. Затем нажмите «Решить проблему»."}
		}
		return matchOverviewCopy{"Подключение к матчу", "Fortnite подключается. Фактический маршрут пока неизвестен."}
	case confirmedMatch:
		if path := liveChannel(now, m, health); path != "" {
			return matchOverviewCopy{"Матч подключён", "Игровой сервер отвечает. Канал MatchRoute — " + path + "."}
		}
		observation := "Fortnite сообщил о входе в матч."
		if desktopHasLiveMatchReply(now, m, health) {
			observation = "Игровой сервер отвечает."
		}
		return matchOverviewCopy{"Матч подключён", observation + " Фактический маршрут не подтверждён."}
	case failedMatch, silentMatch:
		reason := "Вход в матч не удался."
		if m.phase == silentMatch {
			reason = "Нет свежего ответа от игрового сервера."
		} else if code, err := strconv.Atoi(m.code); err == nil && code >= 1 && code <= 99 {
			reason = fmt.Sprintf("Fortnite показал ошибку №%d.", code)
		}
		action := "Затем проверьте статус на вкладке «Обзор»."
		if m.repair {
			action = "Затем нажмите «Решить проблему»."
		}
		if !m.at.IsZero() && guide.returned(m, now) {
			if m.repair {
				return matchOverviewCopy{"Вы в лобби", reason + " Нажмите «Решить проблему», если хотите повторить проверку."}
			}
			return matchOverviewCopy{"Вы в лобби", reason + " Проверьте статус на вкладке «Обзор»."}
		}
		return matchOverviewCopy{"Вернитесь в лобби", reason + " " + action}
	case returnedMatch:
		return matchOverviewCopy{"Вы в лобби", "Матч завершён. Начните новый поиск, когда будете готовы."}
	default:
		// Previous-match notices retain their existing dated wording.
		return matchOverviewCopy{}
	}
}
