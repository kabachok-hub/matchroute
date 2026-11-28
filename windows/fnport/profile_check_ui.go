package main

import (
	"context"
	"time"

	"gioui.org/layout"
	"gioui.org/widget"
)

type profileCheckView struct {
	fortnite, youtube, discord, allIPv4 widget.Bool
	run, apply                          widget.Clickable
	done                                chan profileCheckResult
	applied                             chan error
	result                              *profileCheckResult
	message                             string
	messageError                        bool
}

func (p *profileCheckView) busy() bool { return p.done != nil || p.applied != nil }

func (p *profileCheckView) targets() profileTargets {
	return profileTargets{p.fortnite.Value, p.youtube.Value, p.discord.Value, p.allIPv4.Value}
}

func (v *view) updateProfileCheck(gtx C, otherCheck bool) {
	p := &v.profileCheck
	select {
	case result := <-p.done:
		p.done = nil
		p.result, p.message = &result, result.message
		p.messageError = result.profile == nil
	default:
	}
	select {
	case err := <-p.applied:
		p.applied = nil
		p.result = nil
		p.message, p.messageError = "Профиль сохранён. Включите MatchRoute на вкладке «Обзор», если он выключен.", err != nil
		if err != nil {
			p.message = err.Error()
		}
		v.connections.loaded = false
	default:
	}
	targets := p.targets()
	if p.run.Clicked(gtx) && !p.busy() && !otherCheck && targets != (profileTargets{}) {
		p.result = nil
		p.message, p.messageError = "Проверяю сохранённые профили…", false
		done, snapshot := make(chan profileCheckResult, 1), v.ctl.settings()
		p.done = done
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			done <- checkProfileCandidates(ctx, snapshot, targets)
			changes.Add(1)
		}()
	}
	if p.apply.Clicked(gtx) && !p.busy() && !otherCheck && p.result != nil && p.result.profile != nil && p.result.targets == targets {
		result, done := p.result, make(chan error, 1)
		p.applied = done
		go func() {
			done <- v.ctl.update(result.apply)
			changes.Add(1)
		}()
	}
}

func (v *view) profileCheckCard(gtx C, otherCheck bool) D {
	p := &v.profileCheck
	return v.card(gtx, func(gtx C) D {
		kids := v.sectionTitle("Подбор VPN для сервисов", "Проверяет до шести сохранённых профилей и предлагает первый, который прошёл выбранные пробы.")
		kids = append(kids, layout.Rigid(func(gtx C) D {
			if otherCheck || p.busy() {
				gtx = gtx.Disabled()
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					return v.switchRow(gtx, &p.allIPv4, "Все приложения по IPv4", "Проверяет все три сервиса и UDP. IPv6 идёт напрямую.")
				}),
				layout.Rigid(func(gtx C) D {
					if p.allIPv4.Value {
						return D{}
					}
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							return v.switchRow(gtx, &p.fortnite, "Fortnite", "HTTPS-сервис подбора матчей. Игровые пробы UDP доступны в «Проверке провайдера».")
						}),
						layout.Rigid(func(gtx C) D { return v.switchRow(gtx, &p.youtube, "YouTube", "Сайт и CDN.") }),
						layout.Rigid(func(gtx C) D { return v.switchRow(gtx, &p.discord, "Discord", "Доступ к API.") }),
					)
				}),
			)
		}))
		kids = append(kids, vspace(8), layout.Rigid(func(gtx C) D {
			return v.button(gtx, &p.run, "Подобрать профиль", true, !p.busy() && !otherCheck && p.targets() != (profileTargets{}))
		}))
		if p.message != "" {
			color := colMuted
			if p.messageError {
				color = colRed
			}
			kids = append(kids, vspace(8), layout.Rigid(v.label(13, color, p.message).Layout))
		}
		if p.result != nil && p.result.profile != nil && p.result.targets == p.targets() {
			kids = append(kids, vspace(8), layout.Rigid(func(gtx C) D {
				return v.button(gtx, &p.apply, "Применить профиль", false, !p.busy() && !otherCheck)
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}
