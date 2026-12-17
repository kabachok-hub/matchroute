package main

import (
	"gioui.org/io/input"
	"gioui.org/layout"
	"gioui.org/op"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
	"image"
	"testing"
	"time"
)

func TestRelease070SettingsUI(t *testing.T) {
	idx, ip := wnet.PhysIndex, wnet.PhysAddr
	t.Cleanup(func() { wnet.PhysIndex, wnet.PhysAddr = idx, ip })
	s := defaultSettings()
	ctl := newController(s)
	ctl.persist = func(settings) error { return nil }
	chk := &checker{}
	v := newView(ctl, &pinger{}, chk, nil, func() {})
	router := new(input.Router)
	render := func(width int) {
		ops := new(op.Ops)
		g := connectionTestContext(router, ops)
		g.Constraints = layout.Exact(image.Pt(width, 900))
		v.settingsTab(g)
		router.Frame(ops)
	}
	render(680)
	for i := range v.searchChoice {
		v.searchChoice[i].Click()
		render(680)
		if chk.mode != searchMode(i) {
			t.Fatal("mode", i, chk.mode)
		}
	}
	wait := func() {
		until := time.Now().Add(time.Second * 3)
		for v.autoActionDone != nil && time.Now().Before(until) {
			time.Sleep(time.Millisecond * 10)
			render(680)
		}
		if v.autoActionDone != nil || v.autoActionErr {
			t.Fatal("action", v.autoActionMsg)
		}
	}
	v.routeSave[0].Click()
	render(680)
	wait()
	if ctl.settings().RouteSlots[0] == nil {
		t.Fatal("save")
	}
	v.routeLoad[0].Click()
	render(680)
	wait()
	v.routeDelete[0].Click()
	render(680)
	if ctl.settings().RouteSlots[0] == nil {
		t.Fatal("missing confirmation")
	}
	v.routeDelete[0].Click()
	render(680)
	wait()
	if ctl.settings().RouteSlots[0] != nil {
		t.Fatal("delete")
	}
	for _, width := range []int{560, 680, 850, 1024} {
		render(width)
	}
}
