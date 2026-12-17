package main

import (
	"fmt"
	"gioui.org/layout"
	"gioui.org/widget"
	"strings"
)

func (v *view) routeButtons(kids []layout.FlexChild, r *autoSetupResult, compact, busy bool) []layout.FlexChild {
	if compact {
		return kids
	}
	if r != nil && r.alternate != nil {
		kids = append(kids, vspace(6), layout.Rigid(func(gtx C) D {
			return v.smallButton(gtx, &v.routeAlternate, "Запасной узел · "+r.alternate.label(), !busy)
		}))
	}
	if r != nil && r.previous != nil {
		kids = append(kids, vspace(6), layout.Rigid(func(gtx C) D {
			return v.smallButton(gtx, &v.routeUndo, "Вернуть настройки до проверки", !busy)
		}))
	}

	kids = append(kids, vspace(12), layout.Rigid(bold(v.label(13, colText, "Профили маршрутизации")).Layout),
		vspace(4), layout.Rigid(v.label(12, colText, "Новые профили сохраняют правила, ключ и настройки WARP для этой учётной записи Windows. Для переименования нажмите Enter в поле имени. Переключайтесь в лобби.").Layout))
	s := v.ctl.settings()
	if s.LastMatch != nil {
		kids = append(kids, vspace(6), layout.Rigid(func(gtx C) D {
			return v.smallButton(gtx, &v.routeLast, "Вернуть настройки последнего успешного матча", !busy)
		}))
	}
	for i, p := range s.RouteSlots {
		ed := &v.routeNames[i]
		if v.routeEditing[i] != p {
			v.routeEditing[i] = p
			ed.SingleLine, ed.Submit, ed.MaxLen = true, true, 32
			if p != nil {
				ed.SetText(p.Name)
			}
		}
		if p != nil {
			hint := "Имя профиля"
			if len(p.Protected) == 0 {
				hint += " · старый профиль без копии ключа"
			}
			kids = append(kids, vspace(6), layout.Rigid(func(gtx C) D { return v.field(gtx, ed, hint, 1) }))
		}
		kids = append(kids, vspace(6), layout.Rigid(func(gtx C) D {
			if p == nil {
				return v.smallButton(gtx, &v.routeSave[i], fmt.Sprintf("Сохранить настройки в профиль %d", i+1), !busy)
			}
			del := "Удалить"
			if v.routePending == i+1 {
				del = "Подтвердить"
			}
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					return v.smallButton(gtx, &v.routeLoad[i], fmt.Sprintf("%d · %s", i+1, p.label()), !busy)
				}),
				hspace(8), layout.Rigid(func(gtx C) D { return v.smallButton(gtx, &v.routeDelete[i], del, !busy) }))
		}))
	}
	return kids
}

func (v *view) routeActions(gtx C, r *autoSetupResult, busy bool) bool {
	if busy {
		return false
	}
	var action func(*settings) error
	switching := false
	if v.routeLast.Clicked(gtx) {
		action = func(s *settings) error {
			if s.LastMatch == nil {
				return fmt.Errorf("Нет сохранённого матча")
			}
			return s.LastMatch.apply(s)
		}
		switching = true
	} else if v.routeUndo.Clicked(gtx) && r != nil && r.previous != nil {
		prev := *r.previous
		action = func(s *settings) error {
			s.Fake, s.FakeTTL, s.Warp, s.Connection, s.RouteHints = prev.Fake, prev.FakeTTL, prev.Warp, prev.Connection, prev.RouteHints
			return nil
		}
		switching = true
	} else if v.routeAlternate.Clicked(gtx) && r != nil && r.alternate != nil {
		action = r.alternate.apply
		switching = true
	}
	for i := range v.routeSave {
		if old := v.routeEditing[i]; old != nil {
			for {
				ev, ok := v.routeNames[i].Update(gtx)
				if !ok {
					break
				}
				if submit, ok := ev.(widget.SubmitEvent); ok {
					name := strings.TrimSpace(submit.Text)
					action = func(s *settings) error {
						if s.RouteSlots[i] != old {
							return fmt.Errorf("Профиль изменился")
						}
						p := *old
						p.Name = name
						s.RouteSlots[i] = &p
						return nil
					}
				}
			}
		}
		if v.routeSave[i].Clicked(gtx) {
			action = func(s *settings) error {
				if s.RouteSlots[i] != nil {
					return fmt.Errorf("Профиль уже занят")
				}
				p, err := completeProfile(*s)
				if err != nil {
					return err
				}
				s.RouteSlots[i] = &p
				return nil
			}
		} else if v.routeLoad[i].Clicked(gtx) {
			action = func(s *settings) error {
				if s.RouteSlots[i] == nil {
					return fmt.Errorf("Профиль пуст")
				}
				return s.RouteSlots[i].apply(s)
			}
			switching = true
		} else if v.routeDelete[i].Clicked(gtx) {
			if v.routePending != i+1 {
				v.routePending = i + 1
				return true
			}
			action = func(s *settings) error { s.RouteSlots[i] = nil; return nil }
		}
	}
	if action == nil {
		return false
	}
	v.routePending = 0
	done := make(chan error, 1)
	v.autoActionDone = done
	v.autoActionMsg, v.autoActionErr = "Обновляю профиль…", false
	ctl, check := v.ctl, v.check
	go func() {
		err := ctl.updateRoute(action)
		if err == nil && switching {
			check.mu.Lock()
			check.auto.Result = nil
			check.auto.Gen++
			check.mu.Unlock()
		}
		done <- err
		changes.Add(1)
	}()
	return true
}

func (c *controller) updateRoute(change func(*settings) error) error {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	before := c.settings()
	next := before
	if err := change(&next); err != nil {
		return err
	}
	stateBefore, _ := c.state()
	err := c.applyLocked(next)
	if err == nil || stateBefore != stateOn {
		return err
	}
	if current, _ := c.state(); current == stateOn {
		return err
	}
	if e := c.applyLocked(before); e != nil {
		return fmt.Errorf("%v. Не удалось восстановить профиль: %w", err, e)
	}
	c.startLocked()
	if st, reason := c.state(); st != stateOn {
		return fmt.Errorf("%v. Профиль восстановлен, запуск не удался: %s", err, reason)
	}
	return fmt.Errorf("%v. Предыдущий профиль снова включён", err)
}
