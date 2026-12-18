package main

import (
	"encoding/json"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"time"

	"gioui.org/layout"
	"gioui.org/widget"
	"golang.org/x/exp/shiny/materialdesign/icons"
)

// Only the date and optional UI number survive a restart. Past incidents
// never initiate a repair or exclude a route in a new session.
type matchIncident struct {
	At   time.Time
	Code int
}

func incidentPath() string {
	return filepath.Join(filepath.Dir(warpStatePath()), "matchroute-check.json")
}
func loadIncident(path string) matchIncident {
	var i matchIncident
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > 256 || json.Unmarshal(raw, &i) != nil || i.Code < 0 || i.Code > 99 {
		return matchIncident{}
	}
	return i
}
func (c *controller) recordIncident(e *engine, m matchEvent) {
	if m.phase != failedMatch && !m.entered() {
		return
	}
	var i matchIncident
	if m.phase == failedMatch {
		i.At = m.at
		if m.code != "" {
			fmt.Sscan(m.code, &i.Code)
		}
	}
	c.incidentMu.Lock()
	defer c.incidentMu.Unlock()
	c.mu.Lock()
	if c.eng != e || c.st != stateOn {
		c.mu.Unlock()
		return
	}
	c.incident = i
	c.mu.Unlock()
	path := incidentPath()
	if i.At.IsZero() {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			logf("Не удалось сбросить напоминание о матче")
		}
		return
	}
	raw, _ := json.Marshal(i)
	if os.WriteFile(path+".tmp", raw, 0600) != nil || os.Rename(path+".tmp", path) != nil {
		logf("Не удалось сохранить напоминание о матче")
	}
}

func incidentAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "только что"
	case d < time.Hour:
		return fmt.Sprintf("%d мин назад", int(d.Minutes()))
	default:
		return fmt.Sprintf("%d ч назад", int(d.Hours()))
	}
}
func matchNotice(on bool, m matchEvent, i matchIncident, now time.Time) (string, string) {
	if on {
		switch m.phase {
		case previousMatch:
			if !i.At.After(m.at) {
				return "Последний вход в " + m.at.Local().Format("15:04"), m.description()
			}
		case confirmedMatch:
			return "Вход в матч подтверждён", "В " + m.at.Local().Format("15:04") + " Fortnite подтвердил переход в игру."
		case failedMatch:
			title := "Не удалось войти в матч"
			if m.code != "" {
				title = "Ошибка подбора №" + m.code
				if m.code == "5" {
					title = "Ошибка подключения №5"
				}
			}
			if m.repair {
				return title, m.detail + " Вернитесь в лобби и нажмите «Решить проблему». Подберём другой маршрут."
			}
			return title, m.detail + " Проверьте сообщение в Fortnite."
		case silentMatch:
			return "Нет ответа сервера", m.description()
		case searchingMatch:
			return "Идёт подбор матча", "Оставьте MatchRoute включённым. Здесь появится результат подключения."
		case joinedSession, traveledSession:
			if m.repair {
				return "Вход пока не подтверждён", "Если Fortnite показал ошибку №5 и вы в лобби, нажмите «Решить проблему». Если игра ещё загружается, дождитесь входа."
			}
			return "Проверяем вход в матч", m.description()
		}
	}
	if age := now.Sub(i.At); !i.At.IsZero() && age >= 0 && age < 24*time.Hour {
		what := "Вход в матч не удался"
		if i.Code > 0 {
			what = fmt.Sprintf("Ошибка подбора №%d", i.Code)
		}
		action := "Попробуйте снова войти в матч Fortnite."
		if !on {
			action = "Включите MatchRoute и попробуйте войти в матч Fortnite."
		}
		return "Нужна проверка", what + " · " + incidentAge(age) + ". С тех пор вход не подтверждён. " + action
	}
	if on {
		return "Ждём входа в матч", "Зайдите в матч Fortnite. Здесь появится результат подключения."
	}
	return "Проверка матча", "Включите MatchRoute и попробуйте войти в матч Fortnite. Результат появится здесь."
}

var noticeClock, _ = widget.NewIcon(icons.ActionSchedule)
var noticeOK, _ = widget.NewIcon(icons.ActionCheckCircle)
var noticeAlert, _ = widget.NewIcon(icons.AlertWarning)

func offerMatchReport(st state, startupFailed bool, m matchEvent, h matchHealth, assets contentHealth, snap autoSetupSnapshot, now time.Time) bool {
	if snap.Running {
		return false
	}
	if st == stateOff {
		return startupFailed || (snap.Result != nil && !snap.Result.Success)
	}
	if st != stateOn {
		return false
	}
	if m.pendingEntry() && m.repair || assets.problem(now) || m.phase == failedMatch || m.phase == silentMatch {
		return true
	}
	return m.phase == confirmedMatch && (m.detail != "" || h.stalls > 0 || (h.quality.hasPing && h.quality.ping >= 90 && !h.quality.at.Before(m.at) && now.Sub(h.quality.at) >= 4*time.Second))
}

func (v *view) matchNoticeCard(gtx C) D {
	c := v.ctl
	c.mu.Lock()
	eng := c.eng
	st, startupFailed := c.st, c.err != ""
	on, m, i := c.st == stateOn, c.match, c.incident
	tcp := c.tcp
	health := c.health
	assets := c.content
	guide := c.guide
	cursor := c.watchCursor
	c.mu.Unlock()
	title, body := matchNotice(on, m, i, gtx.Now)
	title, body = v.guideText(gtx.Now, on, m, guide, title, body)
	if on && m.phase == silentMatch {
		body = "В " + m.at.Local().Format("15:04:05") + " игровые пакеты уходили без ответа. Вернитесь в лобби и нажмите «Решить проблему»."
		if health.route == "напрямую" {
			body += " Проверим игру через ВПН."
		} else {
			body += " Проверим другой маршрут."
		}
	}
	if on && m.phase == confirmedMatch && health.stalls > 0 && health.lossAt.After(m.at) && health.lastReply.After(health.lossAt) {
		title = "Ответы сервера возобновились"
		body = fmt.Sprintf("За это подключение было пауз без ответа: %d. Если игра зависает, повторите настройку из лобби.", health.stalls)
	}
	if on && m.phase == confirmedMatch {
		if m.detail != "" {
			title = "Возможны задержки в матче"
			body = m.detail + " Если игра зависает, в лобби нажмите «Проверить другой маршрут»."
		} else if stats := health.quality.summary(); stats != "" && gtx.Now.Sub(health.quality.at) >= 4*time.Second {
			title = "Итоги игрового этапа"
			body = stats
			if health.quality.hasPing && health.quality.ping >= 90 {
				title = "Повышенный пинг по итогам этапа"
				body += " В лобби можно нажать «Проверить другой маршрут»."
			}
		}
	}
	if on && m.phase == waitingMatch && tcp != nil && tcp.warpWait.Load() && tcp.warp.Load() == nil {
		title, body = "WARP подключается", "Дождитесь подключения, затем запустите поиск матча в Fortnite."
	}
	snap, _ := v.check.autoState()
	if on && !c.changedNetwork() {
		if hint := regionHint(cursor, m, health, gtx.Now); hint != "" {
			body += "\n" + hint
		}
	}
	if on && c.changedNetwork() {
		title, body = "Сеть изменилась", "В лобби нажмите «Настроить для новой сети». Во время матча подключение не переключается."
	}
	offer := offerMatchReport(st, startupFailed, m, health, assets, snap, gtx.Now)
	if offer && !on && startupFailed && (snap.Result == nil || snap.Result.Success) {
		title, body = "Не удалось подключиться", "Проверьте подключение к интернету и повторите запуск MatchRoute."
	}
	bg, accent, icon := rgb(0xe0efff), rgb(0x1465a5), noticeClock
	if themeDark {
		bg, accent = rgb(0x253c52), rgb(0x98d2ff)
	}
	if on && m.entered() {
		accent, icon = colGreen, noticeOK
		bg = mix(colCard, accent, .13)
	}
	if on && assets.problem(gtx.Now) {
		body += "\n" + assets.summary() + " Если скины или эмоции не появились, проверьте файлы Fortnite в Epic Games Launcher."
		if m.phase == waitingMatch {
			title = "Загрузка ресурсов задерживается"
		}
	}
	if relayEnabled() && allowAutoGame(c.settings()) {
		if !on {
			body += "\nПри включении сравним маршруты игры. Подождите перед входом в матч."
		} else if eng != nil && eng.trial != nil {
			if !m.repair {
				body += "\n" + eng.trial.status()
			}
		} else {
			body += "\nMASQUE недоступен. Работает обычный маршрут."
		}
	}
	if offer {
		accent, icon = colYellow, noticeAlert
		bg = mix(colCard, accent, .12)
	}
	return layout.Background{}.Layout(gtx, func(gtx C) D { return fill(gtx, bg, gtx.Dp(12)) }, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		return layout.UniformInset(15).Layout(gtx, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							return layout.Background{}.Layout(gtx, func(gtx C) D { return fill(gtx, colCard, gtx.Dp(8)) }, func(gtx C) D {
								return layout.UniformInset(7).Layout(gtx, func(gtx C) D {
									n := gtx.Dp(20)
									gtx.Constraints = layout.Exact(image.Pt(n, n))
									return icon.Layout(gtx, accent)
								})
							})
						}), hspace(10), layout.Flexed(1, bold(v.label(19, colText, title)).Layout))
				}), vspace(7), layout.Rigid(v.label(13, colText, body).Layout),
				layout.Rigid(func(gtx C) D {
					p := &v.supportUI
					if !offer && !p.fromMain {
						return D{}
					}
					return layout.Inset{Top: 10}.Layout(gtx, func(gtx C) D {
						if p.snapshot != nil || p.id != "" || p.status != "" {
							return p.layout(gtx, v)
						}
						return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
							layout.Rigid(v.label(12, colText, "Не помогло? Проверьте отчёт перед отправкой. В чат достаточно прислать его номер.").Layout), vspace(6),
							layout.Rigid(func(gtx C) D { return p.layout(gtx, v) }))
					})
				}))
		})
	})
}
