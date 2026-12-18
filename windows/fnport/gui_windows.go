package main

import (
	"context"
	"image/color"
	"unsafe"

	"sync"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"gioui.org/app"
	"gioui.org/io/system"
	"gioui.org/op"
	"gioui.org/unit"
)

// The window. It exists only while open: closing it destroys it (GPU resources go with it) and
// the program stays in the tray. It draws only when something changed, at most twice a second.

type window struct {
	g *gui
	w *app.Window
	v *view
}

type gui struct {
	ctl   *controller
	tray  *tray
	ping  pinger
	check checker

	mu      sync.Mutex
	open    *window
	exiting bool
}

// show opens the window, or brings it to the front
func (g *gui) show() {
	g.mu.Lock()
	if g.open != nil {
		w := g.open.w
		g.mu.Unlock()
		w.Option(app.Windowed.Option())
		w.Perform(system.ActionRaise)
		return
	}
	win := &window{g: g, w: new(app.Window), v: newView(g.ctl, &g.ping, &g.check, openPath, func() { g.quitApp() })}
	ch := make(chan string, 1)
	win.v.foreignInitDone = ch
	go func() {
		ch <- networkConflictFor(g.ctl.settings().Adapter)
		changes.Add(1)
	}()
	task, err := installedStartupTask()
	if err != nil {
		win.v.startupHint = err.Error()
	} else {
		win.v.startupRead = func() (bool, error) {
			_, enabled, err := task.status()
			return enabled, err
		}
		win.v.startupWrite = task.set
	}
	g.open = win
	g.mu.Unlock()
	go win.run()
}

func (win *window) run() {
	win.w.Option(app.Title("MatchRoute"), app.Decorated(false), app.Size(unit.Dp(880), unit.Dp(660)), app.MinSize(unit.Dp(760), unit.Dp(560)))
	win.v.onWindowAction = func(act system.Action) { win.w.Perform(act) }

	ctx, cancel := context.WithCancel(context.Background())
	go win.g.ping.run(ctx, &win.g.check.beacons, func() { changes.Add(1) })
	// Only the frame/event loop may read the view. This worker observes a
	// process-wide generation, never a tab or a widget being changed by a frame.
	go func() {
		last := changes.Load()
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if c := changes.Load(); c != last {
					last = c
					win.w.Invalidate()
				}
			}
		}
	}()

	var ops op.Ops
	for {
		switch e := win.w.Event().(type) {
		case app.Win32ViewEvent:
			if e.HWND != 0 {
				hwnd := e.HWND
				foreground := windows.NewLazySystemDLL("user32.dll").NewProc("GetForegroundWindow")
				win.v.foreground = func() bool { active, _, _ := foreground.Call(); return active == uintptr(hwnd) }
				win.v.pickAWGFile = func() (string, error) { return pickNativeAWGFile(hwnd) }
				win.v.pickPresetFile = func() (string, error) { return pickPresetFile(hwnd) }
				win.v.savePresetFile = func() (string, error) { return savePresetFile(hwnd) }
				smoothMove(hwnd)
				dark := win.v.themeDark()
				win.v.applyThemePalette(dark)
				win.v.onTheme = func(d bool) { titleBar(hwnd, d) }
				titleBar(hwnd, dark)
			}
		case app.ConfigEvent:
			win.v.winMaximized = e.Config.Mode == app.Maximized
		case app.DestroyEvent:
			win.v.connections.cancelImport()
			cancel()
			win.g.closed(win)
			return
		case app.FrameEvent:
			gtx := app.NewContext(&ops, e)
			win.v.frame(gtx)
			if win.v.needsTimedFrame(gtx.Now) {
				gtx.Execute(op.InvalidateCmd{At: gtx.Now.Add(time.Second)})
			}
			e.Frame(gtx.Ops)
		}
	}
}

// Called exclusively by the frame event loop, after handling tab changes.
// Read only the few flags needed for the timer, not a copy of the entire log.
func (v *view) needsTimedFrame(now time.Time) bool {
	switch v.tab {
	case tabMain, tabSummary, tabWarp:
		if st, _ := v.ctl.state(); st == stateOn {
			return true
		}
	}
	switch v.tab {
	case tabSettings, tabMain:
		v.check.mu.Lock()
		defer v.check.mu.Unlock()
		return v.check.running || v.check.auto.Running ||
			(!v.check.finished.IsZero() && now.Before(v.check.finished.Add(checkCooldown)))
	}
	return false
}

func (g *gui) closed(win *window) {
	g.mu.Lock()
	if g.open == win {
		g.open = nil
	}
	exiting := g.exiting
	g.mu.Unlock()
	if exiting {
		return
	}
	text := "Свёрнуто в трей. Нажмите на значок, чтобы открыть окно."
	if st, _ := g.ctl.state(); st == stateOn {
		text = "Работает в трее. Нажмите на значок, чтобы открыть окно."
	}
	g.tray.balloon("MatchRoute", text)
}

var (
	dwmapi                 = windows.NewLazySystemDLL("dwmapi.dll")
	pDwmSetWindowAttribute = dwmapi.NewProc("DwmSetWindowAttribute")
)

// titleBar paints the window's title bar for the theme (Windows 10 2004+, 11): dark or light
// mode, and on Windows 11 a caption a shade apart from the window
func titleBar(hwnd uintptr, dark bool) {
	set := func(attr uint32, v uint32) {
		pDwmSetWindowAttribute.Call(hwnd, uintptr(attr), uintptr(unsafe.Pointer(&v)), 4)
	}
	d := uint32(0)
	if dark {
		d = 1
	}
	set(20, d)                                                                                   // DWMWA_USE_IMMERSIVE_DARK_MODE
	set(19, d)                                                                                   // the same attribute on Windows 10 before 20H1
	set(33, 2)                                                                                   // DWMWA_WINDOW_CORNER_PREFERENCE = DWMWCP_ROUND
	cref := func(c color.NRGBA) uint32 { return uint32(c.B)<<16 | uint32(c.G)<<8 | uint32(c.R) } // COLORREF
	set(35, cref(colBg))                                                                         // DWMWA_CAPTION_COLOR matches app canvas
	set(36, cref(colText))                                                                       // DWMWA_TEXT_COLOR
	set(34, cref(colBg))                                                                         // DWMWA_BORDER_COLOR
}

func init() {
	// Windows remembers the apps' theme as AppsUseLightTheme = 1 or 0
	systemLight = func() bool {
		k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
		if err != nil {
			return false
		}
		defer k.Close()
		v, _, err := k.GetIntegerValue("AppsUseLightTheme")
		return err == nil && v == 1
	}
}

// openPath opens a file or folder the way Explorer would
func openPath(path string) {
	verb, _ := windows.UTF16PtrFromString("open")
	file, _ := windows.UTF16PtrFromString(path)
	windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL)
}

// Gio redraws the whole window, synchronously and waiting for the screen's refresh, on every
// WM_WINDOWPOSCHANGED, and dragging the window sends dozens of them a second: the drag stutters.
// A move alone changes nothing inside the window, so those messages skip Gio.

var (
	pSetWindowLongPtrW = user32.NewProc("SetWindowLongPtrW")
	pCallWindowProcW   = user32.NewProc("CallWindowProcW")
	pGetWindowLongPtrW = user32.NewProc("GetWindowLongPtrW")
	oldProcs           sync.Map // hwnd -> Gio's window procedure
	moveProc           = windows.NewCallback(func(hwnd, msg, wParam, lParam uintptr) uintptr {
		old, _ := oldProcs.Load(hwnd)
		if msg == 0x0047 { // WM_WINDOWPOSCHANGED
			type windowPos struct {
				hwnd, after  uintptr
				x, y, cx, cy int32
				flags        uint32
			}
			const swpNoSize, swpFrameChanged, swpShow, swpHide = 0x1, 0x20, 0x40, 0x80
			p := (*windowPos)(unsafe.Add(nil, lParam)) // lParam points to a WINDOWPOS
			if p.flags&swpNoSize != 0 && p.flags&(swpFrameChanged|swpShow|swpHide) == 0 {
				return 0
			}
		}
		r, _, _ := pCallWindowProcW.Call(old.(uintptr), hwnd, msg, wParam, lParam)
		if msg == 0x0082 { // WM_NCDESTROY: the window is gone
			oldProcs.Delete(hwnd)
		}
		return r
	})
)

func smoothMove(hwnd uintptr) {
	if _, ok := oldProcs.Load(hwnd); ok {
		return
	}
	gwlpWndProc := -4
	// Gio's procedure is stored before ours takes over, so no message finds it missing
	old, _, _ := pGetWindowLongPtrW.Call(hwnd, uintptr(gwlpWndProc))
	if old == 0 {
		return
	}
	oldProcs.Store(hwnd, old)
	pSetWindowLongPtrW.Call(hwnd, uintptr(gwlpWndProc), moveProc)
}
