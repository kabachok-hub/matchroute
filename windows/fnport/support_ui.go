package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"gioui.org/io/clipboard"
	"gioui.org/layout"
	"gioui.org/widget"
	"github.com/YUNGSLXRD/fnport/windows/internal/support"
	"golang.org/x/exp/shiny/materialdesign/icons"
)

const supportURL = "https://135-106-197-135.sslip.io" + support.Path

var (
	ticketID          = regexp.MustCompile("^MR-[A-F0-9]{12}$")
	reportPromptAfter = 20 * time.Minute
	reportPromptIcon, _ = widget.NewIcon(icons.ActionAssessment)
)

type reportPanel struct {
	fallback                                 widget.Clickable
	quickSend, quickDismiss                  widget.Clickable
	short                                    string
	failed                                   bool
	preview, send, copyID, dismiss           widget.Clickable
	fromMain, fromPrompt                     bool
	promptDismissed, promptSent              bool
	snapshot                                 *support.Report
	done                                     chan string
	status, id                               string
}

func (p *reportPanel) showPrompt(st state, since, now time.Time) bool {
	if p.promptDismissed {
		return false
	}
	if p.fromPrompt && (p.done != nil || p.id != "" || p.failed || p.status != "") {
		return true
	}
	if p.promptSent || p.snapshot != nil || p.id != "" || p.done != nil || p.fromMain {
		return false
	}
	return st == stateOn && !since.IsZero() && !now.Before(since) && now.Sub(since) >= reportPromptAfter
}

func (c *controller) supportSnapshot(now time.Time, r *autoSetupResult) support.Report {
	st, why := c.state()
	s := support.Report{Version: version, Active: st == stateOn, Events: c.supportEvents(now)}
	c.addDiagnostics(&s, now)
	if st == stateOff && why != "" {
		if len(s.Events) == 16 {
			s.Events = s.Events[1:]
		}
		s.Events = append(s.Events, support.Event{Stage: "Ошибка подключения", Route: "неизвестно"})
	}
	if r != nil {
		s.Checked = true
		s.SetupOK = r.Success
		s.Nodes = r.TestedNodes
		s.DirectMS = r.DirectPingMs
		s.VPNMS = r.VPNPingMs
		s.LossPct = r.VPNLossPct
		s.JitterMS = r.VPNJitterMs
	}
	return s
}

func previewText(s support.Report) string {
	enabled := "выключен"
	if s.Active {
		enabled = "включён"
	}
	text := fmt.Sprintf("MatchRoute %s · %s", s.Version, enabled)
	if s.Checked {
		result := "не завершена"
		if s.SetupOK {
			result = "успешна"
		}
		text += fmt.Sprintf("\nАвтонастройка %s · узлов %d · напрямую %d мс · ВПН %d мс · потери ВПН %d%% · разброс ВПН %d мс. Нулевое время означает отсутствие замера.", result, s.Nodes, s.DirectMS, s.VPNMS, s.LossPct, s.JitterMS)
	}
	return text + diagnosticText(s) + formatEvents(s.Events)
}

// The exact numeric snapshot shown in the preview is the only upload source.
// Do not attach the clipboard report, machine identifiers or log files.
func uploadSnapshot(url string, s support.Report) string {
	if !s.Valid() {
		return ""
	}
	b, err := json.Marshal(s)
	if err != nil || len(b) > support.MaxBytes {
		return ""
	}
	client := http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64))
	if err != nil || !ticketID.Match(raw) {
		return ""
	}
	return string(raw)
}
func (p *reportPanel) update(gtx C, v *view, r *autoSetupResult) {
	if p.done != nil {
		select {
		case id := <-p.done:
			p.done = nil
			if id == "" {
				p.failed = true
				p.status = "Сервер не подтвердил приём. Повторите позже или отправьте короткий отчёт в чат."
			} else {
				if p.fromMain {
					v.mainList.Position = layout.Position{}
				} else {
					v.page.Position = layout.Position{}
				}
				p.id = id
				p.snapshot = nil
				p.promptSent = true
				p.status = "Отчёт принят. Пришлите автору номер " + id
			}
		default:
		}
	}
	if p.dismiss.Clicked(gtx) && p.done == nil {
		p.id, p.status, p.fromMain, p.fromPrompt = "", "", false, false
		return
	}
	if p.quickDismiss.Clicked(gtx) && p.done == nil {
		p.promptDismissed = true
		p.fromPrompt = false
		p.snapshot = nil
		p.status = ""
		p.failed = false
		return
	}
	if p.quickSend.Clicked(gtx) && p.done == nil {
		s := v.ctl.supportSnapshot(time.Now(), r)
		if !s.Valid() {
			p.fromPrompt = true
			p.status = "Пока нет данных для отчёта."
			return
		}
		p.short = fallbackSnapshotText(s)
		p.snapshot = &s
		p.fromPrompt = true
		p.fromMain = false
		p.promptSent = true
		p.failed = false
		p.id = ""
		done := make(chan string, 1)
		p.done = done
		p.status = "Отправляю отчёт…"
		go func(rep support.Report) { done <- uploadSnapshot(supportURL, rep); changes.Add(1) }(s)
		return
	}
	if p.preview.Clicked(gtx) && p.done == nil {
		p.failed = false
		p.status = ""
		p.id = ""
		if p.snapshot != nil {
			p.snapshot = nil
			p.fromMain = false
			return
		}
		p.fromMain = v.tab == tabMain
		if p.fromMain {
			v.retry = retryCountdown{}
		}
		s := v.ctl.supportSnapshot(time.Now(), r)
		if !s.Valid() {
			p.status = "Пока нет данных. Включите MatchRoute или выполните автонастройку."
			return
		}
		p.short = fallbackSnapshotText(s)
		p.snapshot = &s
	}
	if p.copyID.Clicked(gtx) && p.id != "" {
		gtx.Execute(clipboard.WriteCmd{Type: "application/text", Data: io.NopCloser(strings.NewReader(p.id))})
		p.status = "Номер " + p.id + " скопирован. Вставьте его в чат."
	}
	if p.fallback.Clicked(gtx) && p.failed && p.snapshot != nil {
		gtx.Execute(clipboard.WriteCmd{Type: "application/text", Data: io.NopCloser(strings.NewReader(p.short))})
		p.status = "Короткий отчёт скопирован. Вставьте его в чат с автором."
	}
	if p.send.Clicked(gtx) && p.snapshot != nil && p.done == nil {
		done := make(chan string, 1)
		p.failed = false
		p.done = done
		p.status = "Отправляю отчёт…"
		go func(s support.Report) { done <- uploadSnapshot(supportURL, s); changes.Add(1) }(*p.snapshot)
	}
}
func (p *reportPanel) layout(gtx C, v *view) D {
	home := v.tab == tabMain
	label := "Показать расширенный отчёт"
	if home {
		label = "Отправить расширенный отчёт…"
	}
	if p.snapshot != nil {
		label = "Отмена"
	}
	var kids []layout.FlexChild
	if !home || p.id == "" {
		kids = append(kids, layout.Rigid(func(gtx C) D {
			if home && p.snapshot == nil {
				return v.button(gtx, &p.preview, label, true, true)
			}
			return v.smallButton(gtx, &p.preview, label, p.done == nil)
		}))
	}
	if p.snapshot != nil {
		kids = append(kids, vspace(8), layout.Rigid(v.label(12, colText, previewText(*p.snapshot)).Layout),
			vspace(8), layout.Rigid(v.label(12, colMuted, "Автор получит эти данные на сервер MatchRoute на 7 дней. Сервер видит IP при подключении. В отчёте нет IP, ключей, аккаунта и исходных журналов. Публикации на GitHub не будет.").Layout),
			vspace(8), layout.Rigid(func(gtx C) D { return v.button(gtx, &p.send, "Отправить отчёт", true, p.done == nil) }))
	}
	if p.status != "" {
		kids = append(kids, vspace(6), layout.Rigid(v.label(13, colText, p.status).Layout))
	}
	if p.failed && p.snapshot != nil {
		kids = append(kids, vspace(6), layout.Rigid(func(gtx C) D {
			return v.smallButton(gtx, &p.fallback, "Скопировать короткий отчёт для чата", true)
		}))
	}
	if p.id != "" {
		kids = append(kids, vspace(6), layout.Rigid(func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return v.smallButton(gtx, &p.copyID, "Скопировать номер", true) }), hspace(8),
				layout.Rigid(func(gtx C) D { return v.smallButton(gtx, &p.dismiss, "Готово", true) }))
		}))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

func (p *reportPanel) promptCard(gtx C, v *view, st state) D {
	if !p.showPrompt(st, v.ctl.startedAt(), time.Now()) {
		return D{}
	}
	return layout.Inset{Top: 14}.Layout(gtx, func(gtx C) D {
		return v.card(gtx, func(gtx C) D {
			kids := []layout.FlexChild{
				layout.Rigid(func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							return layout.Background{}.Layout(gtx,
								func(gtx C) D { return fill(gtx, colField, gtx.Dp(8)) },
								func(gtx C) D {
									return layout.UniformInset(6).Layout(gtx, func(gtx C) D {
										n := gtx.Dp(18)
										gtx.Constraints = layout.Exact(image.Pt(n, n))
										if reportPromptIcon != nil {
											return reportPromptIcon.Layout(gtx, colGreen)
										}
										return dot(gtx, colGreen, 8)
									})
								})
						}),
						hspace(10),
						layout.Flexed(1, bold(v.label(14, colText, "Помогите улучшить MatchRoute")).Layout))
				}),
				vspace(6),
			}
			if p.fromPrompt && (p.done != nil || p.id != "" || p.failed || p.status != "") {
				if p.status != "" {
					kids = append(kids, layout.Rigid(v.label(13, colText, p.status).Layout))
				}
				if p.failed && p.snapshot != nil {
					kids = append(kids, vspace(8), layout.Rigid(func(gtx C) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return v.smallButton(gtx, &p.fallback, "Скопировать короткий отчёт", true) }),
							hspace(8),
							layout.Rigid(func(gtx C) D { return v.smallButton(gtx, &p.quickDismiss, "Позже", true) }))
					}))
				} else if p.id != "" {
					kids = append(kids, vspace(8), layout.Rigid(func(gtx C) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return v.smallButton(gtx, &p.copyID, "Скопировать номер", true) }),
							hspace(8),
							layout.Rigid(func(gtx C) D { return v.smallButton(gtx, &p.dismiss, "Готово", true) }))
					}))
				} else if p.done == nil {
					kids = append(kids, vspace(8), layout.Rigid(func(gtx C) D {
						return v.smallButton(gtx, &p.quickDismiss, "Позже", true)
					}))
				}
			} else {
				kids = append(kids,
					layout.Rigid(v.label(12, colMuted, "Приложение работает уже 20 минут. Нажмите одну кнопку, чтобы отправить обезличенный отчёт автору (без IP, ключей, аккаунта и логов; хранится 7 дней, сервер видит IP при подключении).").Layout),
					vspace(10),
					layout.Rigid(func(gtx C) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return v.button(gtx, &p.quickSend, "Отправить отчёт", true, p.done == nil) }),
							hspace(10),
							layout.Rigid(func(gtx C) D { return v.smallButton(gtx, &p.quickDismiss, "Позже", true) }))
					}))
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
		})
	})
}
