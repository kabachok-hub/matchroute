package main

import (
	"fmt"
	"gioui.org/layout"
)

func (v *view) routeButtons(kids []layout.FlexChild, r *autoSetupResult, compact, busy bool) []layout.FlexChild {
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
	if compact {
		return kids
	}
	kids = append(kids, vspace(12), layout.Rigid(bold(v.label(13, colText, "Профили маршрутизации")).Layout),
		vspace(4), layout.Rigid(v.label(12, colText, "Сохраняются применённые правила приложений и сайтов. Для узла нужен действующий ключ или подписка. Переключение может прервать матч.").Layout))
	for i, p := range v.ctl.settings().RouteSlots {
		kids = append(kids, vspace(6), layout.Rigid(func(gtx C) D {
			if p == nil {
				return v.smallButton(gtx, &v.routeSave[i], fmt.Sprintf("Сохранить текущие правила в профиль %d", i+1), !busy)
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
	if v.routeUndo.Clicked(gtx) && r != nil && r.previous != nil {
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
		if v.routeSave[i].Clicked(gtx) {
			action = func(s *settings) error {
				if s.RouteSlots[i] != nil {
					return fmt.Errorf("Профиль уже занят")
				}
				p := captureRoute(*s)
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
