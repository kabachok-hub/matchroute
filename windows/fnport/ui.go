package main

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/clipboard"
	"gioui.org/io/event"
	"gioui.org/io/pointer"
	"gioui.org/io/system"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"golang.org/x/exp/shiny/materialdesign/icons"

	"github.com/YUNGSLXRD/fnport/windows/internal/fakes"
	"github.com/YUNGSLXRD/fnport/windows/internal/fonts"
	"github.com/YUNGSLXRD/fnport/windows/internal/geo"
	"github.com/YUNGSLXRD/fnport/windows/internal/vpn"
	"github.com/YUNGSLXRD/fnport/windows/internal/wnet"
)

// What the window draws. The window itself (gui_windows.go) exists only while open; this part
// draws a frame from the controller's state and does nothing between frames.

type (
	C = layout.Context
	D = layout.Dimensions
)

// The two themes. The package variables below hold the current one; only the window's
// goroutine draws, so switching them between frames is safe.
type palette struct {
	dark                                                    bool
	bg, side, card, field, line, hover, title               color.NRGBA
	text, muted, gray, green, greenBg, yellow, red, onGreen color.NRGBA
	btnHover, primaryHover, ringHover                       color.NRGBA
}

var (
	darkPalette = palette{dark: true,
		bg: rgb(0x11131a), side: rgb(0x151822), card: rgb(0x1a1e2a), field: rgb(0x131620), line: rgb(0x2b3144),
		hover: rgb(0x222737), title: rgb(0x252b3d),
		text: rgb(0xf0f4fc), muted: rgb(0x94a0b8), gray: rgb(0x69758f), green: rgb(0x67e8c8),
		greenBg: color.NRGBA{0x67, 0xe8, 0xc8, 0x22}, yellow: rgb(0xf59e0b), red: rgb(0xef4444), onGreen: rgb(0x0b1114),
		btnHover: rgb(0x2c344a), primaryHover: rgb(0x3ad4b1), ringHover: rgb(0x2c6e5f)}
	lightPalette = palette{
		bg: rgb(0xf1f5fa), side: rgb(0xe4edf6), card: rgb(0xffffff), field: rgb(0xf4f7fb), line: rgb(0xc8d8e8),
		hover: rgb(0xdde9f5), title: rgb(0xcfe0f2),
		text: rgb(0x141c2b), muted: rgb(0x4b627a), gray: rgb(0x8e9bab), green: rgb(0x0b8a7d),
		greenBg: color.NRGBA{0x0b, 0x8a, 0x7d, 0x1c}, yellow: rgb(0xca8a04), red: rgb(0xdc2626), onGreen: rgb(0xffffff),
		btnHover: rgb(0xd7e2ee), primaryHover: rgb(0x097368), ringHover: rgb(0x7ac4b8)}
)

var (
	colBg, colSide, colCard, colField, colLine, colHover, colTitle      color.NRGBA
	colText, colMuted, colGray, colGreen, colGreenBg, colYellow, colRed color.NRGBA
	colOnGreen, colBtnHover, colPrimaryHover, colRingHover              color.NRGBA
	themeDark                                                           bool
)

func usePalette(p palette) {
	colBg, colSide, colCard, colField, colLine, colHover, colTitle = p.bg, p.side, p.card, p.field, p.line, p.hover, p.title
	colText, colMuted, colGray, colGreen, colGreenBg, colYellow, colRed = p.text, p.muted, p.gray, p.green, p.greenBg, p.yellow, p.red
	colOnGreen, colBtnHover, colPrimaryHover, colRingHover = p.onGreen, p.btnHover, p.primaryHover, p.ringHover
	themeDark = p.dark
}

func init() { usePalette(darkPalette) }

// systemLight: whether Windows apps use the light theme (set by gui_windows.go)
var systemLight = func() bool { return false }

func rgb(v uint32) color.NRGBA {
	return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 0xff}
}

type tab int

const (
	tabMain tab = iota
	tabSummary
	tabLog
	tabWarp
	tabSettings
)

var tabNames = []string{"Обзор", "Сеансы", "Журнал", "Подключения", "Настройки"}

type startupResult struct {
	on  bool
	err error
}

type view struct {
	lab            masqueLab
	supportUI      reportPanel
	foreground     func() bool
	retry          retryCountdown
	firstRun       bool
	switches       map[*widget.Bool]*switchMotion
	connections    connectionView
	ctl            *controller
	ping           *pinger
	check          *checker
	open           func(path string) // opens a file or folder in Windows
	pickAWGFile    func() (string, error)
	pickPresetFile func() (string, error)
	savePresetFile func() (string, error)
	onQuit         func()

	onTheme        func(dark bool) // the window repaints its title bar
	onWindowAction func(system.Action)
	winMaximized   bool
	winMin         widget.Clickable
	winMax         widget.Clickable
	winClose       widget.Clickable

	th                  *material.Theme
	tab                 tab
	tabSince            time.Time
	tabs                [5]widget.Clickable
	animating           bool // a transition is running: ask for the next frame
	dark                bool
	themed              bool
	sysLight            bool
	sysChecked          time.Time
	titleAnim           colorAnim
	ringAnim            colorAnim
	glyphAnim           colorAnim
	fillAnim            colorAnim
	pingNow             widget.Clickable
	connProbe           widget.Clickable
	autoPingConnections bool
	copyShort           widget.Clickable
	copyReport          widget.Clickable
	openIssue           widget.Clickable
	openAuthor          widget.Clickable
	reportMsg           string
	reportDone          chan string
	scrolls             map[*widget.List]*smoothScroll
	theme               widget.Enum

	power      widget.Clickable
	flowList   widget.List
	mainList   widget.List
	logs       widget.List
	openLog    widget.Clickable
	openUpdate widget.Clickable

	// settings: a draft edited here, applied with "Save"
	page                              widget.List
	draftFor                          uint64 // changes counter when the draft was taken; 0 = take it again
	adapter                           widget.Enum
	fake                              widget.Enum
	ttl                               int
	ttlMinus                          widget.Clickable
	ttlPlus                           widget.Clickable
	routes                            widget.Editor
	ports                             widget.Editor
	batch                             widget.Editor
	rounds                            widget.Editor
	budget                            widget.Editor
	passthru                          widget.Bool
	warpPage                          widget.List
	warpSpeed                         widget.Clickable
	warpReg                           widget.Clickable
	save                              widget.Clickable
	reset                             widget.Clickable
	openFakes                         widget.Clickable
	licenses                          widget.Clickable
	runCheck                          widget.Clickable
	applyCheck                        widget.Clickable
	checkDone                         chan error // completion delivered back to the UI thread
	checkMsg                          string
	checkErr                          bool
	profileCheck                      profileCheckView
	autoSetupBtn                      widget.Clickable
	autoPowerBtn                      widget.Clickable
	routeNames                        [3]widget.Editor
	routeEditing                      [3]*routeProfile
	routeLast                         widget.Clickable
	routeSave, routeLoad, routeDelete [3]widget.Clickable
	routeUndo, routeAlternate         widget.Clickable
	autoDetails                       widget.Clickable
	showAutoDetails                   bool
	routePending                      int
	autoSwitchVPNBtn                  widget.Clickable
	autoSwitchDirectBtn               widget.Clickable
	autoOpenConnBtn                   widget.Clickable
	cleanupTarget                     string
	cleanupServices, cleanupForce     widget.Bool
	restoreProxy                      widget.Clickable
	proxyChanged                      bool
	autoCloseConflictBtn              widget.Clickable
	autoSkipConflictBtn               widget.Clickable
	autoToggleManual                  widget.Clickable
	manualChecksOpen                  bool
	skipConflict                      bool
	closeConflictFn                   func() conflictCleanupReport
	conflictCleanupDone               chan conflictCleanupResult
	autoActionDone                    chan error
	autoActionMsg                     string
	autoActionErr                     bool
	lastAutoGen                       uint64
	foreignTunnel                     string
	foreignInitDone                   chan string
	presetExport                      widget.Clickable
	presetImport                      widget.Clickable
	presetDone                        chan presetActionResult
	presetMsg                         string
	presetErr                         bool
	adapters                          []wnet.IfaceInfo
	autoAdapter                       string // resolved when the settings draft is loaded, not while drawing
	fakeFiles                         []fakes.File
	saveMsg                           string
	saveErr                           bool
	startupRead                       func() (bool, error)
	startupWrite                      func(bool) error
	startupHint                       string
	startupButton                     widget.Clickable
	startupPending                    chan startupResult
	startupLoaded                     bool
	startupState                      startupResult
}

func newView(ctl *controller, ping *pinger, check *checker, open func(string), onQuit func()) *view {
	th := material.NewTheme()
	th.Shaper = text.NewShaper(text.NoSystemFonts(), text.WithCollection(fonts.Collection()))
	th.Face = fonts.UI
	th.TextSize = unit.Sp(14)
	v := &view{ctl: ctl, ping: ping, check: check, open: open, onQuit: onQuit, th: th}
	v.firstRun = trialFolder == "" && needsInitialSetup(ctl)
	v.lab.address.SingleLine = true
	v.lab.address.MaxLen = 255
	v.profileCheck.fortnite.Value = true
	v.profileCheck.youtube.Value = true
	v.profileCheck.discord.Value = true
	v.flowList.Axis = layout.Vertical
	v.mainList.Axis = layout.Vertical
	v.logs.Axis = layout.Vertical
	v.warpPage.Axis = layout.Vertical
	v.page.Axis = layout.Vertical
	v.ports.SingleLine = true
	for _, e := range []*widget.Editor{&v.batch, &v.rounds, &v.budget} {
		e.SingleLine, e.Filter = true, "0123456789"
	}
	return v
}

// ---- small helpers

func fill(gtx C, c color.NRGBA, r int) D {
	sz := gtx.Constraints.Min
	paint.FillShape(gtx.Ops, c, clip.UniformRRect(image.Rectangle{Max: sz}, r).Op(gtx.Ops))
	return D{Size: sz}
}

func (v *view) card(gtx C, w layout.Widget) D {
	gtx.Constraints.Min.X = gtx.Constraints.Max.X
	return layout.Background{}.Layout(gtx,
		func(gtx C) D {
			r := gtx.Dp(16)
			d := fill(gtx, colCard, r)
			rr := clip.UniformRRect(image.Rectangle{Max: d.Size}, r)
			paint.FillShape(gtx.Ops, colLine, clip.Stroke{Path: rr.Path(gtx.Ops), Width: 1}.Op())
			return d
		},
		func(gtx C) D { return layout.UniformInset(unit.Dp(18)).Layout(gtx, w) })
}

func (v *view) label(size float32, c color.NRGBA, s string) material.LabelStyle {
	l := material.Label(v.th, unit.Sp(size), s)
	l.Color = c
	return l
}

func bold(l material.LabelStyle) material.LabelStyle {
	l.Font.Weight = font.Bold
	return l
}

func mono(l material.LabelStyle) material.LabelStyle {
	l.Font.Typeface = fonts.Mono
	return l
}

func dot(gtx C, c color.NRGBA, d unit.Dp) D {
	s := gtx.Dp(d)
	paint.FillShape(gtx.Ops, c, clip.Ellipse{Max: image.Pt(s, s)}.Op(gtx.Ops))
	return D{Size: image.Pt(s, s)}
}

func vspace(dp unit.Dp) layout.FlexChild { return layout.Rigid(layout.Spacer{Height: dp}.Layout) }
func hspace(dp unit.Dp) layout.FlexChild { return layout.Rigid(layout.Spacer{Width: dp}.Layout) }

// button: a rounded button; primary is filled green
func (v *view) button(gtx C, c *widget.Clickable, s string, primary, enabled bool) D {
	bg, fg := colLine, colText
	if primary {
		bg, fg = colGreen, colOnGreen
	}
	if !enabled {
		gtx = gtx.Disabled()
		bg, fg = colLine, colGray
	} else if c.Hovered() {
		if primary {
			bg = colPrimaryHover
		} else {
			bg = colBtnHover
		}
	}
	return c.Layout(gtx, func(gtx C) D {
		return layout.Background{}.Layout(gtx,
			func(gtx C) D { return fill(gtx, bg, gtx.Dp(12)) },
			func(gtx C) D {
				return layout.Inset{Top: 9, Bottom: 9, Left: 18, Right: 18}.Layout(gtx, bold(v.label(14, fg, s)).Layout)
			})
	})
}

// ---- vector icons in a 24x24 box, drawn as strokes

type glyph int

const (
	glyphHome glyph = iota
	glyphList
	glyphLog
	glyphGear
	glyphPower
	glyphCloud
)

func drawGlyph(gtx C, g glyph, c color.NRGBA, size unit.Dp, width float32) D {
	px := float32(gtx.Dp(size))
	k := px / 24
	var p clip.Path
	p.Begin(gtx.Ops)
	pt := func(x, y float32) f32.Point { return f32.Pt(x*k, y*k) }
	line := func(pts ...[2]float32) {
		p.MoveTo(pt(pts[0][0], pts[0][1]))
		for _, q := range pts[1:] {
			p.LineTo(pt(q[0], q[1]))
		}
	}
	arc := func(cx, cy, r, from, to float32) {
		const steps = 28
		for i := 0; i <= steps; i++ {
			a := float64(from + (to-from)*float32(i)/steps)
			x, y := cx+r*float32(math.Sin(a)), cy-r*float32(math.Cos(a))
			if i == 0 {
				p.MoveTo(pt(x, y))
			} else {
				p.LineTo(pt(x, y))
			}
		}
	}
	switch g {
	case glyphHome:
		line([2]float32{3, 11.5}, [2]float32{12, 3.5}, [2]float32{21, 11.5})
		line([2]float32{5.5, 10}, [2]float32{5.5, 20.5}, [2]float32{18.5, 20.5}, [2]float32{18.5, 10})
		line([2]float32{10, 20.5}, [2]float32{10, 15}, [2]float32{14, 15}, [2]float32{14, 20.5})
	case glyphList:
		for _, y := range []float32{6, 12, 18} {
			line([2]float32{9, y}, [2]float32{21, y})
			arc(4.5, y, 0.9, 0, 2*math.Pi)
		}
	case glyphLog:
		line([2]float32{6, 3}, [2]float32{14, 3}, [2]float32{19, 8}, [2]float32{19, 21}, [2]float32{6, 21}, [2]float32{6, 3})
		line([2]float32{14, 3}, [2]float32{14, 8}, [2]float32{19, 8})
		for _, y := range []float32{12, 16} {
			line([2]float32{9, y}, [2]float32{16, y})
		}
	case glyphGear:
		arc(12, 12, 3, 0, 2*math.Pi)
		arc(12, 12, 7, 0, 2*math.Pi)
		for i := 0; i < 8; i++ {
			a := float64(i) * math.Pi / 4
			s, cs := float32(math.Sin(a)), float32(math.Cos(a))
			line([2]float32{12 + 7*s, 12 - 7*cs}, [2]float32{12 + 10*s, 12 - 10*cs})
		}
	case glyphCloud:
		arc(7.5, 14.5, 4, math.Pi, 2*math.Pi)
		arc(12.5, 10.5, 5.5, -1.75, 1.6)
		arc(17.5, 15, 3.5, 0, math.Pi)
		line([2]float32{7.5, 18.5}, [2]float32{17.5, 18.5})
	case glyphPower:
		arc(12, 13, 8, 0.62, 2*math.Pi-0.62)
		line([2]float32{12, 2.5}, [2]float32{12, 11.5})
	}
	paint.FillShape(gtx.Ops, c, clip.Stroke{Path: p.End(), Width: width * k}.Op())
	return D{Size: image.Pt(int(px), int(px))}
}

// ---- animation

const (
	tabAnim   = 220 * time.Millisecond
	powerAnim = 280 * time.Millisecond
)

// easeOut: fast start, soft landing
func easeOut(t float64) float64 {
	t = math.Max(0, math.Min(1, t))
	return 1 - math.Pow(1-t, 3)
}

func mix(a, b color.NRGBA, t float64) color.NRGBA {
	t = math.Max(0, math.Min(1, t))
	m := func(x, y uint8) uint8 { return uint8(float64(x)*(1-t) + float64(y)*t + 0.5) }
	return color.NRGBA{m(a.R, b.R), m(a.G, b.G), m(a.B, b.B), m(a.A, b.A)}
}

// colorAnim moves a colour to a new target over powerAnim
type colorAnim struct {
	from, to color.NRGBA
	start    time.Time
	set      bool
}

func (a *colorAnim) at(now time.Time, target color.NRGBA) (color.NRGBA, bool) {
	if !a.set {
		a.from, a.to, a.set = target, target, true
	}
	if target != a.to {
		a.from, _ = a.at(now, a.to)
		a.to, a.start = target, now
	}
	t := float64(now.Sub(a.start)) / float64(powerAnim)
	if t >= 1 {
		return a.to, false
	}
	return mix(a.from, a.to, easeOut(t)), true
}

// ---- the frame: sidebar and page

func (v *view) themeDark() bool {
	switch v.ctl.settings().Theme {
	case "light":
		return false
	case "dark":
		return true
	}
	if time.Since(v.sysChecked) > 3*time.Second {
		v.sysLight, v.sysChecked = systemLight(), time.Now()
	}
	return !v.sysLight
}

func (v *view) applyThemePalette(dark bool) {
	v.dark, v.themed = dark, true
	if dark {
		usePalette(darkPalette)
	} else {
		usePalette(lightPalette)
	}
	v.th.Palette = material.Palette{Bg: colBg, Fg: colText, ContrastBg: colGreen, ContrastFg: colOnGreen}
}

func (v *view) frame(gtx C) {
	if v.reportDone != nil {
		select {
		case report := <-v.reportDone:
			v.reportDone = nil
			gtx.Execute(clipboard.WriteCmd{Type: "application/text", Data: io.NopCloser(strings.NewReader(report))})
			v.reportMsg = "Отчёт скопирован."
		default:
		}
	}
	if dark := v.themeDark(); dark != v.dark || !v.themed {
		v.applyThemePalette(dark)
		if v.onTheme != nil {
			v.onTheme(dark)
		}
	}
	for i := range v.tabs {
		if v.tabs[i].Clicked(gtx) && v.tab != tab(i) {
			if !v.retry.at.IsZero() {
				v.ctl.cancelRetry()
				v.retry = retryCountdown{}
			}
			v.tab, v.tabSince = tab(i), gtx.Now
			if v.tab == tabSettings {
				v.draftFor = 0
			}
		}
	}
	if v.power.Clicked(gtx) && !v.autoBusy() {
		v.retry = retryCountdown{}
		v.ctl.cancelRetry()
		if st, _ := v.ctl.state(); st == stateOff && v.firstRun && needsInitialSetup(v.ctl) {
			if running, _, _, _ := v.check.state(); !running && !v.profileCheck.busy() && v.checkDone == nil {
				v.tab = tabMain
				v.check.startAuto(v.ctl)
			}
		} else {
			v.firstRun = false
			go v.ctl.toggle()
		}
	}
	if v.openAuthor.Clicked(gtx) && v.open != nil {
		v.open(authorURL)
	}
	if v.openLog.Clicked(gtx) {
		logs.Lock()
		p := logs.path
		logs.Unlock()
		if p != "" && v.open != nil {
			v.open(p)
		}
	}
	if v.openUpdate.Clicked(gtx) && v.open != nil {
		if up := updateInfo.Load(); up != nil {
			v.open(up.setup)
		}
	}
	if v.onWindowAction != nil {
		if v.winMin.Clicked(gtx) {
			v.onWindowAction(system.ActionMinimize)
		}
		if v.winMax.Clicked(gtx) {
			if v.winMaximized {
				v.onWindowAction(system.ActionUnmaximize)
			} else {
				v.onWindowAction(system.ActionMaximize)
			}
		}
		if v.winClose.Clicked(gtx) {
			v.onWindowAction(system.ActionClose)
		}
	}
	v.animating = false
	paint.Fill(gtx.Ops, colBg)
	layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
		layout.Rigid(v.sidebar),
		layout.Flexed(1, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(v.windowBar),
				layout.Flexed(1, func(gtx C) D {
					// the page fades in and slides up a little after a tab switch
					// (no layer at all once the transition is over: an opacity layer costs a render pass)
					if t := easeOut(float64(gtx.Now.Sub(v.tabSince)) / float64(tabAnim)); t < 1 {
						v.animating = true
						defer paint.PushOpacity(gtx.Ops, float32(0.35+0.65*t)).Pop()
						defer pushOffset(gtx, 0, int(float64(gtx.Dp(12))*(1-t))).Pop()
					}
					return layout.Inset{Top: 6, Bottom: 22, Left: 24, Right: 24}.Layout(gtx, func(gtx C) D {
						switch v.tab {
						case tabSummary:
							return v.summary(gtx)
						case tabLog:
							return v.logTab(gtx)
						case tabWarp:
							return v.warpTab(gtx)
						case tabSettings:
							return v.settingsTab(gtx)
						}
						return v.mainTab(gtx)
					})
				}),
			)
		}))
	if v.animating {
		gtx.Execute(op.InvalidateCmd{})
	} else if v.reportDone != nil {
		gtx.Execute(op.InvalidateCmd{At: gtx.Now.Add(50 * time.Millisecond)})
	}
}

func (v *view) windowBar(gtx C) D {
	if v.onWindowAction == nil {
		return D{}
	}
	h := gtx.Dp(34)
	btn := func(c *widget.Clickable, kind int) layout.FlexChild {
		return layout.Rigid(func(gtx C) D {
			w := gtx.Dp(42)
			gtx.Constraints = layout.Exact(image.Pt(w, h))
			return c.Layout(gtx, func(gtx C) D {
				if c.Hovered() {
					bg := colHover
					if kind == 2 {
						bg = colRed
					}
					paint.FillShape(gtx.Ops, bg, clip.Rect{Max: image.Pt(w, h)}.Op())
				}
				fg := colMuted
				if c.Hovered() {
					fg = colText
				}
				cx, cy := float32(w)/2, float32(h)/2
				s := float32(gtx.Dp(4.5))
				var p clip.Path
				p.Begin(gtx.Ops)
				switch kind {
				case 0: // minimize
					p.MoveTo(f32.Pt(cx-s, cy+s*0.3))
					p.LineTo(f32.Pt(cx+s, cy+s*0.3))
				case 1: // maximize
					p.MoveTo(f32.Pt(cx-s, cy-s))
					p.LineTo(f32.Pt(cx+s, cy-s))
					p.LineTo(f32.Pt(cx+s, cy+s))
					p.LineTo(f32.Pt(cx-s, cy+s))
					p.Close()
				case 2: // close
					p.MoveTo(f32.Pt(cx-s, cy-s))
					p.LineTo(f32.Pt(cx+s, cy+s))
					p.MoveTo(f32.Pt(cx+s, cy-s))
					p.LineTo(f32.Pt(cx-s, cy+s))
				}
				paint.FillShape(gtx.Ops, fg, clip.Stroke{Path: p.End(), Width: float32(max(1, gtx.Dp(1.4)))}.Op())
				return D{Size: image.Pt(w, h)}
			})
		})
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Flexed(1, func(gtx C) D {
			sz := image.Pt(gtx.Constraints.Max.X, h)
			area := clip.Rect{Max: sz}.Push(gtx.Ops)
			system.ActionInputOp(system.ActionMove).Add(gtx.Ops)
			area.Pop()
			return D{Size: sz}
		}),
		btn(&v.winMin, 0),
		btn(&v.winMax, 1),
		btn(&v.winClose, 2),
	)
}

const authorURL = "https://github.com/kabachok-hub"

var authorLinkIcon, _ = widget.NewIcon(icons.ActionOpenInNew)

func (v *view) authorLink(gtx C) D {
	return v.openAuthor.Layout(gtx, func(gtx C) D {
		fg := colMuted
		if v.openAuthor.Hovered() {
			fg = colGreen
		}
		return layout.Inset{Left: 8, Top: 6, Bottom: 10}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					gtx.Constraints = layout.Exact(image.Pt(gtx.Dp(17), gtx.Dp(17)))
					return authorLinkIcon.Layout(gtx, fg)
				}), hspace(8),
				layout.Flexed(1, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(bold(v.label(13, fg, "GitHub автора")).Layout),
						layout.Rigid(v.label(12, fg, "@kabachok-hub").Layout))
				}))
		})
	})
}

func (v *view) sidebar(gtx C) D {
	w := gtx.Dp(194)
	gtx.Constraints.Min.X = w
	gtx.Constraints.Max.X = w
	gtx.Constraints.Min.Y = gtx.Constraints.Max.Y
	return layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx C) D {
			paint.FillShape(gtx.Ops, colSide, clip.Rect{Max: gtx.Constraints.Min}.Op())
			paint.FillShape(gtx.Ops, colLine, clip.Rect{Min: image.Pt(gtx.Constraints.Min.X-1, 0), Max: gtx.Constraints.Min}.Op())
			if v.onWindowAction != nil {
				drag := clip.Rect{Max: image.Pt(gtx.Constraints.Min.X, gtx.Dp(26))}.Push(gtx.Ops)
				system.ActionInputOp(system.ActionMove).Add(gtx.Ops)
				drag.Pop()
			}
			return D{Size: gtx.Constraints.Min}
		}),
		layout.Stacked(func(gtx C) D {
			return layout.Inset{Top: 22, Bottom: 16, Left: 12, Right: 13}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(v.navigation),
					layout.Flexed(1, func(gtx C) D { return D{Size: gtx.Constraints.Min} }),
					layout.Rigid(v.authorLink),
					layout.Rigid(func(gtx C) D {
						up := updateInfo.Load()
						if up == nil {
							return layout.Inset{Left: 8, Bottom: 2}.Layout(gtx, mono(v.label(11, colGray, version)).Layout)
						}
						return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
							layout.Rigid(func(gtx C) D {
								return layout.Inset{Left: 2, Bottom: 6}.Layout(gtx, mono(v.label(11, colGray, "Сейчас: "+version)).Layout)
							}),
							layout.Rigid(func(gtx C) D {
								return v.smallButton(gtx, &v.openUpdate, "Обновить до v"+up.version, true)
							}),
							vspace(6),
							layout.Rigid(v.label(11, colMuted, "Закройте в трее перед установкой").Layout),
						)
					}),
				)
			})
		}),
	)
}

func (v *view) navigation(gtx C) D {
	glyphs := [...]glyph{glyphHome, glyphList, glyphLog, glyphCloud, glyphGear}
	kids := make([]layout.FlexChild, 0, len(tabNames))
	for i, name := range tabNames {
		kids = append(kids, layout.Rigid(func(gtx C) D {
			return layout.Inset{Bottom: 6}.Layout(gtx, func(gtx C) D {
				return v.tabs[i].Layout(gtx, func(gtx C) D {
					active := v.tab == tab(i)
					fg, bg := colMuted, colSide
					if active {
						fg, bg = colText, colTitle
					} else if v.tabs[i].Hovered() {
						bg = colHover
					}
					return layout.Stack{}.Layout(gtx,
						layout.Expanded(func(gtx C) D {
							d := fill(gtx, bg, gtx.Dp(12))
							if active {
								barW := max(3, gtx.Dp(3))
								padY := gtx.Dp(8)
								bar := image.Rect(0, padY, barW, max(padY+4, d.Size.Y-padY))
								paint.FillShape(gtx.Ops, colGreen, clip.UniformRRect(bar, barW).Op(gtx.Ops))
							}
							return d
						}),
						layout.Stacked(func(gtx C) D {
							gtx.Constraints.Min.X = gtx.Constraints.Max.X
							return layout.Inset{Top: 10, Bottom: 10, Left: 14, Right: 12}.Layout(gtx, func(gtx C) D {
								iconCol := fg
								if active {
									iconCol = colGreen
								}
								lbl := v.label(14, fg, name)
								if active {
									lbl = bold(lbl)
								}
								return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
									layout.Rigid(func(gtx C) D { return drawGlyph(gtx, glyphs[i], iconCol, 16, 1.8) }),
									hspace(11),
									layout.Flexed(1, lbl.Layout),
								)
							})
						}),
					)
				})
			})
		}))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

// stateOn says only that MatchRoute's routing engine is running. A temporary
// successful setup probe did not keep its tunnel running for the live engine.
type desktopWARPReadiness uint8

const (
	desktopWARPNotSelected desktopWARPReadiness = iota
	desktopWARPPending
	desktopWARPUnavailable
	desktopWARPLive
)

func readDesktopWARP(st state, conn connectionSettings, relay *tcpRelay) desktopWARPReadiness {
	if st != stateOn || !conn.Enabled || conn.Protocol != "warp" || relay == nil {
		return desktopWARPNotSelected
	}
	if relay.warp.Load() != nil {
		return desktopWARPLive
	}
	status, _ := relay.state.Load().(string)
	if !relay.warpWait.Load() && strings.HasPrefix(status, "не подключился:") {
		return desktopWARPUnavailable
	}
	return desktopWARPPending
}

func (c *controller) desktopWARP() desktopWARPReadiness {
	c.mu.Lock()
	defer c.mu.Unlock()
	return readDesktopWARP(c.st, c.set.Connection, c.tcp)
}

func (c *controller) manualWarpRetry(s autoSetupSnapshot) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s.Running {
		return false
	}
	if c.st == stateOff {
		return s.WarpRetry
	}
	return c.match.phase == waitingMatch && readDesktopWARP(c.st, c.set.Connection, c.tcp) == desktopWARPUnavailable
}

func (w desktopWARPReadiness) header() (color.NRGBA, string, string) {
	switch w {
	case desktopWARPUnavailable:
		return colRed, "WARP не подключился", "MatchRoute включён, но рабочего туннеля WARP сейчас нет. Предыдущий тест не подтверждает текущий маршрут."
	case desktopWARPPending:
		return colYellow, "WARP подключается", "MatchRoute включён. Текущий туннель WARP пока не готов."
	case desktopWARPLive:
		return colGreen, "Туннель WARP запущен", "MatchRoute включён. Статус входа и обмена с игровым сервером показан ниже отдельно."
	}
	return color.NRGBA{}, "", ""
}

func (w desktopWARPReadiness) waitingMatch(m matchEvent) matchOverviewCopy {
	if m.phase != waitingMatch {
		return matchOverviewCopy{}
	}
	switch w {
	case desktopWARPUnavailable:
		return matchOverviewCopy{"Маршрут пока не готов", "Оставайтесь в лобби. Нажмите «Настроить заново» или дождитесь подключения WARP."}
	case desktopWARPPending:
		return matchOverviewCopy{"Подключение ещё не готово", "Дождитесь подключения WARP, затем начните поиск в Fortnite."}
	}
	return matchOverviewCopy{}
}

func desktopSetupMatchHint(warp desktopWARPReadiness, m matchEvent, compact bool) string {
	if compact {
		return ""
	}
	if notice := warp.waitingMatch(m); notice.body != "" {
		return notice.body
	}
	return m.description()
}

func desktopSetupDisplay(res *autoSetupResult, st state, trial bool, warp desktopWARPReadiness) (*autoSetupResult, color.NRGBA) {
	if res == nil || !res.Success {
		return res, colRed
	}
	if st == stateOn && warp != desktopWARPNotSelected {
		prior := *res
		prior.Headline = "Предыдущая проверка: " + res.Headline
		prior.ActionHint = "Это результат теста, не подтверждение текущего подключения WARP или пинга в матче."
		return &prior, colMuted
	}
	if st == stateOn && trial {
		prior := *res
		prior.Headline = "Базовое подключение настроено"
		prior.ActionHint = "Маршрут матча показан выше."
		res = &prior
	}
	if res.ReadyPct < 85 {
		return res, colYellow
	}
	return res, colGreen
}

func (v *view) stateLook() (color.NRGBA, string) {
	st, _ := v.ctl.state()
	switch st {
	case stateStarting:
		return colYellow, "Включается…"
	case stateStopping:
		return colYellow, "Выключается…"
	case stateOn:
		if v.ctl.warn() {
			return colYellow, "Были перебои связи"
		}
		return colGreen, "Работает"
	}
	return colMuted, "Выключено"
}

func (v *view) title(s string) layout.FlexChild {
	return layout.Rigid(func(gtx C) D {
		return layout.Inset{Bottom: 16}.Layout(gtx, bold(v.label(22, colText, s)).Layout)
	})
}

// ---- main page: the switch, the beacons, the counters

func (v *view) mainTab(gtx C) D {
	snap, _ := v.check.autoState()
	v.supportUI.update(gtx, v, snap.Result)
	v.syncAutoSetup(gtx)
	st, errText := v.ctl.state()
	c, s := v.stateLook()
	heading := "Маршрутизация Fortnite"
	sub, subC := "Пакеты Fortnite идут по обычному маршруту.", colMuted
	conn := v.ctl.settings().Connection
	allIPv4 := conn.tunnelsAllIPv4()
	if allIPv4 {
		heading = "Маршрутизация IPv4"
		sub = "Интернет-трафик идёт по обычному маршруту."
	}
	switch st {
	case stateStarting:
		sub = "Создаётся адаптер и настраиваются маршруты."
	case stateStopping:
		sub = "Восстанавливается обычная маршрутизация."
	case stateOn:
		sub = "MatchRoute включён. Оставьте приложение открытым или сверните его в трей."
		if allIPv4 {
			if relayEnabled() {
				sub = "Маршрут матча подбирается отдельно. Результат показан ниже."
			} else if conn.BypassGames {
				sub = "Публичные IPv4-соединения идут через ВПН, выбранные игры — напрямую."
			} else {
				sub = "Публичные IPv4-соединения TCP и UDP направляются через выбранное подключение."
			}
		}
	}
	if st == stateOff {
		sub = "Нажмите круглую кнопку, чтобы включить сохранённые настройки."
		if relayEnabled() {
			sub = "Нажмите круглую кнопку и дождитесь выбора маршрута игры."
		}
		if v.firstRun {
			heading = "Первый запуск"
			sub = "Нажмите «Настроить и включить». Когда подключение будет готово, откройте Fortnite."
			if _, wait := v.check.autoState(); wait > 0 {
				sub = "Повторная проверка станет доступна после паузы."
			}
		}
		if v.autoBusy() {
			c, s = colYellow, "Подбираю подключение"
			sub = "Идёт настройка. Подключение включится автоматически."
		}
	}
	warp := v.ctl.desktopWARP()
	if badge, title, detail := warp.header(); st == stateOn && title != "" {
		sub = detail
		if warp != desktopWARPLive {
			c, s, subC = badge, title, badge
		} else if c == colGreen {
			c, s = badge, title
		}
	}
	if st == stateOn {
		v.ctl.mu.Lock()
		separate := v.ctl.autoUplink && !v.ctl.networkChanged
		alias := v.ctl.iface.Alias
		v.ctl.mu.Unlock()
		if separate {
			sub += " Адаптер MatchRoute — «" + alias + "». Сторонний ВПН оставлен включённым."
		}
	}
	if errText != "" && st == stateOff {
		sub, subC = "Не включилось: "+errText, colRed
	} else if p := wintunCheck(); p != "" && st == stateOff {
		sub, subC = p, colRed
	}
	titleC, more := v.titleAnim.at(gtx.Now, c)
	v.animating = v.animating || more
	// a list, so the page scrolls when the check's results make it taller than the window
	return v.list(gtx, &v.mainList, 1, func(gtx C, _ int) D {
		return layout.Inset{Right: 10}.Layout(gtx, func(gtx C) D { return v.mainColumn(gtx, st, titleC, heading, s, sub, subC) })
	})
}

func (v *view) mainColumn(gtx C, st state, titleC color.NRGBA, heading, s, sub string, subC color.NRGBA) D {
	statusCard := v.matchNoticeCard
	setupCard := func(gtx C) D { return v.autoSetupCard(gtx, true, false) }
	firstCard, nextCard := statusCard, setupCard
	if v.firstRun && st == stateOff {
		// Put the already existing explicit setup action before the diagnostics.
		firstCard, nextCard = setupCard, statusCard
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			return v.card(gtx, func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D {
						_, wait := v.check.autoState()
						if v.autoBusy() || (v.firstRun && st == stateOff && wait > 0) {
							gtx = gtx.Disabled()
							st = stateStarting
						}
						return v.powerButton(gtx, st)
					}),
					hspace(22),
					layout.Flexed(1, func(gtx C) D {
						return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
							layout.Rigid(v.label(13, colMuted, heading).Layout),
							vspace(6),
							layout.Rigid(bold(v.label(26, titleC, s)).Layout),
							vspace(6),
							layout.Rigid(v.label(13, subC, sub).Layout),
						)
					}),
				)
			})
		}),
		layout.Rigid(func(gtx C) D { return v.supportUI.promptCard(gtx, v, st) }),
		vspace(14),
		layout.Rigid(firstCard),
		vspace(14),
		layout.Rigid(nextCard),
		vspace(14),
		layout.Rigid(v.beaconsCard),
		vspace(14),
		layout.Rigid(v.countersCard),
		layout.Rigid(func(gtx C) D {
			s := v.ctl.settings()
			migrateLegacyWarp(&s)
			if st != stateOn || !s.Connection.Enabled {
				return D{}
			}
			return layout.Inset{Top: 14}.Layout(gtx, v.connectionMainCard)
		}))
}

func exitName(colo string) string {
	return vpn.ExitName(colo)
}

func vpnPingColor(d time.Duration) (color.NRGBA, string) {
	if d <= 0 {
		return colGray, "—"
	}
	ms := max(int64(1), d.Milliseconds())
	switch {
	case d < 90*time.Millisecond:
		return colGreen, fmt.Sprintf("%d мс", ms)
	case d < 160*time.Millisecond:
		return colYellow, fmt.Sprintf("%d мс", ms)
	default:
		return colRed, fmt.Sprintf("%d мс", ms)
	}
}

func (v *view) connectionMainCard(gtx C) D {
	s := v.ctl.settings()
	migrateLegacyWarp(&s)
	cs := s.Connection
	probing := v.ctl.connectionProbing()
	if v.connProbe.Clicked(gtx) && !probing {
		v.ctl.probeConnectionNow()
		probing = true
	}
	if probing {
		gtx.Execute(op.InvalidateCmd{At: gtx.Now.Add(120 * time.Millisecond)})
	}

	title := vpn.ProtocolLabel(cs.Protocol)
	if modeOfProtocol(cs.Protocol, cs.Enabled) == "vpn" && cs.Subscription != nil {
		if n := cs.Subscription.ActiveNode(); n != nil {
			cleanName, _ := vpn.DisplayNodeName(n.Name)
			if cleanName != "" {
				title = vpn.ProtocolLabel(cs.Protocol) + " · " + cleanName
			}
		}
	}

	dotC := colYellow
	status := v.ctl.connectionStatus()
	canProbe := true
	if cs.Protocol == "warp" {
		if w := v.ctl.warpTunnel(); w != nil {
			dotC = colGreen
			status = fmt.Sprintf("подключён, открыто соединений: %d", w.conns.Load())
		} else {
			canProbe = false
			if strings.HasPrefix(status, "не подключился") {
				dotC = colRed
			} else if status == "" {
				status = "ищет выход…"
			}
		}
	} else {
		switch status {
		case statusVPNOnline:
			dotC = colGreen
		case statusVPNUnverified, statusCoreExited:
			dotC = colRed
		}
	}

	probeLabel := "Проверить"
	if probing {
		probeLabel = "Проверяю…"
	}

	exit := v.ctl.connectionExit()
	return v.card(gtx, func(gtx C) D {
		kids := []layout.FlexChild{
			layout.Rigid(func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return dot(gtx, dotC, 10) }), hspace(10),
					layout.Rigid(bold(v.label(14, colText, title)).Layout), hspace(10),
					layout.Flexed(1, v.label(13, colMuted, status).Layout),
					layout.Rigid(func(gtx C) D {
						if !canProbe {
							return D{}
						}
						return v.smallButton(gtx, &v.connProbe, probeLabel, !probing)
					}))
			}),
		}

		if exit != nil {
			isWARP := cs.Protocol == "warp"
			loc := vpn.FormatExitLocation(*exit, isWARP)
			cc := exit.Country
			if cc == "" && exit.Colo != "" {
				cc = vpn.ColoCountry[exit.Colo]
			}
			pingDur := exit.ServerPing
			if pingDur <= 0 {
				pingDur = exit.RTT
			}
			if loc != "" || pingDur > 0 {
				kids = append(kids, vspace(8), layout.Rigid(func(gtx C) D {
					row := []layout.FlexChild{
						layout.Rigid(v.label(13, colMuted, "Выход:").Layout),
						hspace(8),
					}
					if cc != "" {
						row = append(row,
							layout.Rigid(func(gtx C) D { return drawFlag(gtx, cc, 13) }),
							hspace(7),
						)
					}
					if loc == "" {
						loc = "локация уточняется"
					}
					row = append(row, layout.Flexed(1, v.label(13, colText, loc).Layout))
					if pingDur > 0 {
						pCol, pTxt := vpnPingColor(pingDur)
						if exit.LossPct >= 25 {
							pTxt += fmt.Sprintf(" (потери %d%%)", exit.LossPct)
							pCol = colRed
						} else if exit.Jitter >= 90*time.Millisecond {
							pTxt += fmt.Sprintf(" (+%d мс)", exit.Jitter.Milliseconds())
							if pCol == colGreen {
								pCol = colYellow
							}
						}
						row = append(row, hspace(10), layout.Rigid(bold(v.label(13, pCol, pTxt)).Layout))
					}
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx, row...)
				}))
				if exit.LossPct >= 25 || exit.Jitter >= 90*time.Millisecond {
					warnCol := colYellow
					if exit.LossPct >= 50 || exit.Jitter >= 160*time.Millisecond {
						warnCol = colRed
					}
					warnMsg := "Через ВПН нестабильный пинг или потери: нажмите «Сменить узел» или включите «MTU: 1200» в «Подключениях»."
					if cs.tunnelsAllIPv4() && !cs.BypassGames {
						warnMsg = "Через ВПН скачет пинг или теряются пакеты: нажмите «Сменить узел», включите «MTU: 1200» или проверьте «Игры напрямую → Fortnite»."
					}
					kids = append(kids, vspace(6), layout.Rigid(v.label(12, warnCol, warnMsg).Layout))
				} else if pingDur >= 120*time.Millisecond {
					warnCol := colYellow
					if pingDur >= 160*time.Millisecond {
						warnCol = colRed
					}
					warnMsg := "Высокий пинг ВПН: выберите сервер с меньшей задержкой во вкладке «Подключения»."
					if cs.tunnelsAllIPv4() && !cs.BypassGames {
						warnMsg = "Высокий пинг ВПН: в играх возможна задержка. Выберите сервер ближе или включите «Игры напрямую»."
					}
					kids = append(kids, vspace(6), layout.Rigid(v.label(12, warnCol, warnMsg).Layout))
				}
			}
		} else if probing && cs.Protocol != "warp" {
			kids = append(kids, vspace(8), layout.Rigid(v.label(12, colMuted, "Определяю страну, город и пинг до сервера…").Layout))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

func formatUptime(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int(d.Seconds())
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
}

func (v *view) powerButton(gtx C, st state) D {
	sz := gtx.Dp(132)
	ringTarget, glyphTarget, fillTarget := colLine, colMuted, colField
	caption := "ВКЛЮЧИТЬ"
	timerText := ""
	switch st {
	case stateOn:
		ringTarget, glyphTarget, fillTarget = colGreen, colGreen, colGreenBg
		if v.ctl.warn() {
			ringTarget, glyphTarget = colYellow, colYellow
		}
		caption = "ПОДКЛЮЧЁН"
		switch v.ctl.desktopWARP() {
		case desktopWARPUnavailable:
			caption = "НЕТ WARP"
			ringTarget, glyphTarget, fillTarget = colRed, colRed, colField
		case desktopWARPPending:
			caption = "ЖДЁМ WARP"
			ringTarget, glyphTarget, fillTarget = colYellow, colYellow, colField
		}
		if since := v.ctl.startedAt(); !since.IsZero() {
			timerText = formatUptime(time.Since(since))
		}
	case stateStarting, stateStopping:
		ringTarget, glyphTarget, fillTarget = colYellow, colYellow, color.NRGBA{colYellow.R, colYellow.G, colYellow.B, 0x1e}
		caption = "ПОДОЖДИТЕ…"
	default:
		if v.power.Hovered() {
			ringTarget, glyphTarget, fillTarget = colRingHover, colText, colHover
		}
	}
	ringC, m1 := v.ringAnim.at(gtx.Now, ringTarget)
	glyphC, m2 := v.glyphAnim.at(gtx.Now, glyphTarget)
	fillC, m3 := v.fillAnim.at(gtx.Now, fillTarget)
	v.animating = v.animating || m1 || m2 || m3

	enabled := st != stateStarting && st != stateStopping
	if !enabled {
		gtx = gtx.Disabled()
	}
	return v.power.Layout(gtx, func(gtx C) D {
		gtx.Constraints = layout.Exact(image.Pt(sz, sz))
		return layout.Stack{Alignment: layout.Center}.Layout(gtx,
			layout.Expanded(func(gtx C) D {
				halo := clip.Ellipse{Max: image.Pt(sz, sz)}
				haloCol := color.NRGBA{ringC.R, ringC.G, ringC.B, 0x18}
				paint.FillShape(gtx.Ops, haloCol, halo.Op(gtx.Ops))

				pad := gtx.Dp(10)
				inner := clip.Ellipse{Min: image.Pt(pad, pad), Max: image.Pt(sz-pad, sz-pad)}
				paint.FillShape(gtx.Ops, fillC, inner.Op(gtx.Ops))
				paint.FillShape(gtx.Ops, ringC, clip.Stroke{Path: inner.Path(gtx.Ops), Width: float32(max(2, gtx.Dp(2.2)))}.Op())
				return D{Size: image.Pt(sz, sz)}
			}),
			layout.Stacked(func(gtx C) D {
				kids := []layout.FlexChild{
					layout.Rigid(func(gtx C) D { return drawGlyph(gtx, glyphPower, glyphC, 30, 2.2) }),
					vspace(6),
					layout.Rigid(bold(v.label(10, glyphC, caption)).Layout),
				}
				if timerText != "" {
					kids = append(kids, vspace(2), layout.Rigid(mono(v.label(11, colMuted, timerText)).Layout))
				}
				return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx, kids...)
			}),
		)
	})
}

func pingColor(b beacon) (color.NRGBA, string) {
	switch {
	case !b.Checked:
		return colGray, "…"
	case b.RTT == 0:
		return colRed, "нет ответа"
	case b.RTT >= pingHigh:
		return colYellow, fmt.Sprintf("%d мс", b.RTT.Milliseconds())
	}
	return colGreen, fmt.Sprintf("%d мс", b.RTT.Milliseconds())
}

// beaconsCard: the ping to each city; "Проверить" pings again at once
func (v *view) beaconsCard(gtx C) D {
	if v.pingNow.Clicked(gtx) {
		v.ping.kickNow()
	}
	bs := v.ping.snapshot()
	busy := v.ping.busy()
	label := "Проверить"
	if busy {
		label = "Проверяю…"
	}
	return v.card(gtx, func(gtx C) D {
		kids := []layout.FlexChild{
			layout.Rigid(func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, bold(v.label(14, colText, "Пинг до серверов Epic")).Layout),
					layout.Rigid(func(gtx C) D { return v.button(gtx, &v.pingNow, label, false, !busy) }))
			}),
			vspace(8),
		}
		if len(bs) == 0 {
			kids = append(kids, layout.Rigid(v.label(13, colMuted, "Ищу маяки…").Layout))
		}
		for _, b := range bs {
			b := b
			c, s := pingColor(b)
			kids = append(kids, layout.Rigid(func(gtx C) D {
				return layout.Inset{Top: 4, Bottom: 4}.Layout(gtx, func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return dot(gtx, c, 10) }),
						hspace(10),
						layout.Rigid(func(gtx C) D { return drawFlag(gtx, cityCountry[b.City], 13) }),
						hspace(8),
						layout.Flexed(1, v.label(14, colText, b.City).Layout),
						layout.Rigid(bold(v.label(14, c, s)).Layout))
				})
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

func (v *view) countersCard(gtx C) D {
	s := v.ctl.totals()
	stat := func(value, name string, c color.NRGBA) layout.FlexChild {
		return layout.Flexed(1, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(bold(v.label(20, c, value)).Layout),
				layout.Rigid(v.label(12, colMuted, name).Layout))
		})
	}
	warnIf := func(n int) color.NRGBA {
		if n > 0 {
			return colYellow
		}
		return colText
	}
	return v.card(gtx, func(gtx C) D {
		kids := []layout.FlexChild{
			layout.Rigid(bold(v.label(14, colText, "За этот запуск")).Layout),
			vspace(10),
			layout.Rigid(func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					stat(fmt.Sprint(s.GameFlows), "соединений игры", colText),
					stat(fmt.Sprintf("%d / %d", s.Good, s.Tested), "годных портов / проверено", colText),
					stat(fmt.Sprint(s.Frozen), "замёрзло", warnIf(s.Frozen)),
					stat(fmt.Sprint(s.Remaps), "переводов на новый порт", warnIf(s.Remaps)))
			}),
		}
		if s.Tested >= 16 && s.Good == 0 && (s.Frozen > 0 || s.NoGood > 0) {
			cs := v.ctl.settings().Connection
			hint := "Прямые порты замораживаются (0 годных): запустите «Настройки → Проверка провайдера» или включите WARP / свой ВПН в «Подключениях»."
			if cs.Enabled && (!cs.tunnelsAllIPv4() || cs.BypassGames) {
				hint = "Прямые порты замораживаются (0 годных): запустите «Настройки → Проверка провайдера» или выберите профиль «Всё в ВПН + обход РФ» (без «Игры напрямую»)."
			}
			kids = append(kids, vspace(10), layout.Rigid(v.label(12, colYellow, hint).Layout))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

// ---- summary: game servers

var cols = []float32{0.22, 0.13, 0.20, 0.17, 0.09, 0.19}

func (v *view) tableRow(gtx C, cells []material.LabelStyle) D {
	var kids []layout.FlexChild
	for i, c := range cells {
		c := c
		c.MaxLines = 1
		kids = append(kids, layout.Flexed(cols[i], c.Layout))
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx, kids...)
}

type cityStat struct {
	city, country                       string
	matches, flows, ok, rescued, failed int
}

// byCity: how the game's connections went in each cloud region
func byCity(flows []flowInfo) []cityStat {
	m := map[string]*cityStat{}
	for _, f := range flows {
		r := geo.CloudOf(f.Server.Addr())
		c, cc := r.DisplayLabel(), r.CountryCode()
		if r.Provider == "" {
			c = geo.CityRU(f.Server.Addr())
			cc = cityCountry[c]
		}
		st := m[c]
		if st == nil {
			st = &cityStat{city: c, country: cc}
			m[c] = st
		}
		st.flows++
		if f.Match {
			st.matches++
		}
		switch {
		case f.Frozen:
			st.failed++
		case f.Remaps > 0:
			st.rescued++
		default:
			st.ok++
		}
	}
	out := make([]cityStat, 0, len(m))
	for _, st := range m {
		out = append(out, *st)
	}
	slices.SortFunc(out, func(a, b cityStat) int {
		return strings.Compare(a.city, b.city)
	})
	return out
}

var cityCols = []float32{0.31, 0.11, 0.14, 0.15, 0.15, 0.14}

func (v *view) citiesCard(gtx C, flows []flowInfo) D {
	cs := byCity(flows)
	return v.card(gtx, func(gtx C) D {
		row := func(gtx C, cells []material.LabelStyle, c *color.NRGBA, country string) D {
			var kids []layout.FlexChild
			for i, l := range cells {
				i, l := i, l
				l.MaxLines = 1
				kids = append(kids, layout.Flexed(cityCols[i], func(gtx C) D {
					if i > 0 || c == nil {
						return l.Layout(gtx)
					}
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return dot(gtx, *c, 9) }), hspace(8),
						layout.Rigid(func(gtx C) D { return drawFlag(gtx, country, 12) }), hspace(7),
						layout.Rigid(l.Layout))
				}))
			}
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, kids...)
		}
		head := func(s string) material.LabelStyle { return v.label(12, colMuted, s) }
		kids := []layout.FlexChild{
			layout.Rigid(func(gtx C) D {
				return row(gtx, []material.LabelStyle{head("Регион"), head("Матчей"), head("Соединений"), head("Без проблем"),
					head("Переведено"), head("Не удалось")}, nil, "")
			}),
			vspace(6),
		}
		for _, st := range cs {
			st := st
			c := colGreen
			if st.rescued > 0 {
				c = colYellow
			}
			if st.failed > 0 {
				c = colRed
			}
			num := func(n int, warn color.NRGBA) material.LabelStyle {
				col := colText
				if n > 0 {
					col = warn
				}
				return bold(v.label(14, col, fmt.Sprint(n)))
			}
			kids = append(kids, layout.Rigid(func(gtx C) D {
				return layout.Inset{Top: 5, Bottom: 5}.Layout(gtx, func(gtx C) D {
					return row(gtx, []material.LabelStyle{v.label(12, colText, st.city), bold(v.label(14, colText, fmt.Sprint(st.matches))),
						bold(v.label(14, colText, fmt.Sprint(st.flows))), num(st.ok, colGreen), num(st.rescued, colYellow), num(st.failed, colRed)}, &c, st.country)
				})
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

func (v *view) summary(gtx C) D {
	flows := v.ctl.flows()
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		v.title("Сводка"),
		layout.Rigid(func(gtx C) D {
			if len(flows) == 0 {
				return D{}
			}
			return layout.Inset{Bottom: 12}.Layout(gtx, func(gtx C) D { return v.citiesCard(gtx, flows) })
		}),
		layout.Flexed(1, func(gtx C) D {
			if len(flows) == 0 {
				msg := "Соединений игры пока не было. Включите MatchRoute и зайдите в матч: здесь появятся " +
					"серверы, их города и порты, которые нашёл MatchRoute."
				if st, _ := v.ctl.state(); st == stateOn {
					cs := v.ctl.settings().Connection
					if cs.tunnelsAllIPv4() && !cs.BypassGames {
						msg = "Сейчас включён режим «Весь интернет-трафик IPv4» без обхода игр — весь игровой трафик идёт напрямую внутрь туннеля ВПН, " +
							"поэтому отдельные игровые сеансы и смена портов здесь не отображаются. Это нормально: можно смело играть."
					}
				}
				return v.card(gtx, v.label(14, colMuted, msg).Layout)
			}
			head := func(s string) material.LabelStyle { return v.label(12, colMuted, s) }
			gtx.Constraints.Min = gtx.Constraints.Max
			return v.card(gtx, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D {
						return v.tableRow(gtx, []material.LabelStyle{head("Сервер"), head("Город"), head("Порты игры и MatchRoute"),
							head("Пакеты ↑ / ↓"), head("Начало"), head("Состояние")})
					}),
					vspace(8),
					layout.Rigid(func(gtx C) D {
						sz := image.Pt(gtx.Constraints.Max.X, gtx.Dp(1))
						paint.FillShape(gtx.Ops, colLine, clip.Rect{Max: sz}.Op())
						return D{Size: sz}
					}),
					layout.Flexed(1, func(gtx C) D {
						return v.list(gtx, &v.flowList, len(flows), func(gtx C, i int) D {
							f := flows[i]
							stC, stS := colMuted, "завершено"
							switch {
							case f.Active && f.Frozen:
								stC, stS = colRed, "замёрзло"
							case f.Remaps > 0:
								stC, stS = colYellow, fmt.Sprintf("переведено ×%d", f.Remaps)
							case f.Active:
								stC, stS = colGreen, "идёт"
							}
							tc := colText
							if !f.Active {
								tc = colMuted
							}
							port := fmt.Sprintf("%d → …", f.GamePort)
							if f.Tunnel {
								port = fmt.Sprintf("%d → туннель", f.GamePort)
							} else if f.Port != 0 {
								port = fmt.Sprintf("%d → %d", f.GamePort, f.Port)
							}
							return layout.Inset{Top: 7, Bottom: 7}.Layout(gtx, func(gtx C) D {
								return v.tableRow(gtx, []material.LabelStyle{
									v.label(13, tc, f.Server.String()),
									v.label(12, tc, func() string {
										if r := geo.CloudOf(f.Server.Addr()); r.Provider != "" {
											return r.DisplayLabel()
										}
										return geo.CityRU(f.Server.Addr())
									}()),
									v.label(13, tc, port),
									v.label(13, tc, fmt.Sprintf("%s / %s", short(f.Out), short(f.In))),
									v.label(13, tc, f.Started.Format("15:04")),
									bold(v.label(13, stC, stS)),
								})
							})
						})
					}))
			})
		}))
}

// short: 12345 -> "12,3к"
func short(n int64) string {
	switch {
	case n >= 1_000_000:
		return strings.Replace(fmt.Sprintf("%.1fМ", float64(n)/1e6), ".", ",", 1)
	case n >= 10_000:
		return strings.Replace(fmt.Sprintf("%.1fк", float64(n)/1e3), ".", ",", 1)
	}
	return fmt.Sprint(n)
}

// ---- log

func (v *view) logTab(gtx C) D {
	lines := logLines()
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			return layout.Inset{Bottom: 16}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, bold(v.label(22, colText, "Журнал")).Layout),
					layout.Rigid(func(gtx C) D { return v.button(gtx, &v.openLog, "Открыть файл", false, true) }))
			})
		}),
		layout.Flexed(1, func(gtx C) D {
			gtx.Constraints.Min = gtx.Constraints.Max
			return v.card(gtx, func(gtx C) D {
				if len(lines) == 0 {
					return v.label(13, colMuted, "Журнал пуст.").Layout(gtx)
				}
				// stick to the newest line only once the lines fill the card; a short log starts at the top
				v.logs.ScrollToEnd = len(lines)*gtx.Dp(19) > gtx.Constraints.Max.Y
				return v.list(gtx, &v.logs, len(lines), func(gtx C, i int) D {
					l := mono(v.label(12, colText, lines[i]))
					if warnLine(lines[i]) {
						l.Color = colYellow
					}
					return layout.Inset{Bottom: 3}.Layout(gtx, l.Layout)
				})
			})
		}))
}

// warnLine: log lines worth yellow (a flow froze or moved, a warning, a failure)
func warnLine(l string) bool {
	for _, s := range []string{"замёрзло (", "переведено на порт", "переведено на локальный порт", "ВНИМАНИЕ", "не включилось", "нет сокета", "ломает", "не прочитан"} {
		if strings.Contains(l, s) {
			return true
		}
	}
	return false
}

// ---- settings

// takeDraft fills the settings page from the saved settings
func (v *view) takeDraft() {
	s := v.ctl.settings()
	v.adapters = wnet.Interfaces()
	v.foreignTunnel = networkConflictFor(v.ctl.settings().Adapter)
	v.autoAdapter = "Автоматически"
	if info, err := physical(""); err == nil {
		v.autoAdapter = fmt.Sprintf("Автоматически (сейчас «%s»)", info.Alias)
	}
	v.fakeFiles = availableFakes(fakesDir(), s.Fake)
	v.adapter.Value = s.Adapter
	v.fake.Value = s.Fake
	v.ttl = s.FakeTTL
	v.routes.SetText(strings.Join(s.Routes, "\n"))
	v.ports.SetText(strings.Join(s.GamePorts, ", "))
	v.batch.SetText(fmt.Sprint(s.ProbeBatch))
	v.rounds.SetText(fmt.Sprint(s.MaxRounds))
	v.budget.SetText(fmt.Sprint(s.ProbeBudget))
	v.passthru.Value = s.Passthrough
	v.theme.Value = s.Theme
	if v.theme.Value == "" {
		v.theme.Value = "system"
	}
}

// draft: the settings as edited on the page
func (v *view) draft() settings {
	s := v.ctl.settings()
	s.Adapter, s.Fake, s.FakeTTL, s.Passthrough, s.Theme = v.adapter.Value, v.fake.Value, v.ttl, v.passthru.Value, v.theme.Value
	s.Routes = nil
	for _, l := range strings.Split(v.routes.Text(), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			s.Routes = append(s.Routes, l)
		}
	}
	s.GamePorts = nil
	for _, p := range strings.FieldsFunc(v.ports.Text(), func(r rune) bool { return r == ',' || r == ';' || r == ' ' }) {
		s.GamePorts = append(s.GamePorts, p)
	}
	num := func(e *widget.Editor, d int) int {
		if n, err := strconv.Atoi(strings.TrimSpace(e.Text())); err == nil {
			return n
		}
		return d
	}
	s.ProbeBatch, s.MaxRounds, s.ProbeBudget = num(&v.batch, s.ProbeBatch), num(&v.rounds, s.MaxRounds), num(&v.budget, s.ProbeBudget)
	return s
}

func (v *view) settingsTab(gtx C) D {
	if v.draftFor == 0 {
		v.takeDraft()
		v.draftFor = 1
	}
	if v.ttlMinus.Clicked(gtx) && v.ttl > 1 {
		v.ttl--
	}
	if v.ttlPlus.Clicked(gtx) && v.ttl < 32 {
		v.ttl++
	}
	if v.openFakes.Clicked(gtx) && v.open != nil {
		v.open(fakesDir())
	}
	if v.licenses.Clicked(gtx) && v.open != nil {
		if p, err := writeLicenses(); err == nil {
			v.open(p)
		}
	}
	if v.reset.Clicked(gtx) {
		v.takeDraft()
		v.saveMsg = ""
	}
	if v.save.Clicked(gtx) {
		s := v.draft()
		go func() {
			if err := v.ctl.update(func(cur *settings) error {
				cur.Adapter, cur.Fake, cur.FakeTTL, cur.Passthrough, cur.Theme = s.Adapter, s.Fake, s.FakeTTL, s.Passthrough, s.Theme
				cur.Routes, cur.GamePorts = s.Routes, s.GamePorts
				cur.ProbeBatch, cur.MaxRounds, cur.ProbeBudget = s.ProbeBatch, s.MaxRounds, s.ProbeBudget
				return nil
			}); err != nil {
				v.saveMsg, v.saveErr = err.Error(), true
			} else {
				v.saveMsg, v.saveErr = "Сохранено.", false
			}
			changes.Add(1)
		}()
	}
	if v.checkDone != nil {
		select {
		case err := <-v.checkDone:
			v.checkDone = nil
			v.checkErr = err != nil
			if err != nil {
				v.checkMsg = err.Error()
			} else {
				v.checkMsg = "MatchRoute включён. Можно искать матч."
				v.draftFor = 0
				v.tab, v.tabSince = tabMain, gtx.Now
				v.animating = true
			}
		default:
		}
	}
	running, lines, res, wait := v.check.state()
	v.syncAutoSetup(gtx)
	v.updateProfileCheck(gtx, running || v.checkDone != nil || v.autoBusy())
	v.updatePresetActions(gtx)
	running, lines, res, wait = v.check.state()
	autoSnap, _ := v.check.autoState()
	if v.runCheck.Clicked(gtx) && v.lab.done == nil && !running && wait <= 0 && v.checkDone == nil && !v.profileCheck.busy() && !autoSnap.Running {
		v.foreignTunnel = networkConflictFor(v.ctl.settings().Adapter)
		v.check.start(v.ctl.settings())
		v.reportMsg, v.checkMsg = "", ""
	}
	v.supportUI.update(gtx, v, autoSnap.Result)
	if v.copyShort.Clicked(gtx) && v.reportDone == nil {
		gtx.Execute(clipboard.WriteCmd{Type: "application/text", Data: io.NopCloser(strings.NewReader(v.ctl.shortReport() + setupForChat(autoSnap.Result)))})
		v.reportMsg = "Короткий отчёт скопирован. Вставьте его в чат."
	}
	if v.copyReport.Clicked(gtx) && v.reportDone == nil {
		now := time.Now()
		report := v.ctl.copiedReportText(now, res, autoSnap.Result)
		snapshot := v.ctl.fortniteSnapshot()
		done := make(chan string, 1)
		v.reportDone, v.reportMsg = done, "Готовлю отчёт…"
		go func() {
			done <- snapshot.withFortniteAttempts(report, recentFortniteAttempts(now))
		}()
	}
	if v.openIssue.Clicked(gtx) && v.open != nil {
		v.open(issueURL)
	}
	if v.applyCheck.Clicked(gtx) && res != nil && !running && v.checkDone == nil {
		st, _ := v.ctl.state()
		if st != stateStarting {
			done := make(chan error, 1)
			v.checkDone = done
			v.checkMsg, v.checkErr = "Включаю MatchRoute…", false
			rec := res.Recommend
			go func() {
				done <- v.ctl.startFromCheck(rec)
				changes.Add(1)
			}()
		}
	}
	showManual := v.manualChecksOpen || running || v.checkDone != nil || v.profileCheck.busy() ||
		(res != nil && autoSnap.Result == nil && !autoSnap.Running)
	sections := []layout.Widget{
		func(gtx C) D {
			return v.card(gtx, func(gtx C) D {
				kids := v.sectionTitle("Помощь", "Если возникла проблема, проверьте данные и отправьте их автору. В чат достаточно прислать номер отчёта.")
				kids = append(kids, layout.Rigid(func(gtx C) D { return v.supportUI.layout(gtx, v) }))
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
			})
		},
		func(gtx C) D { return v.autoSetupCard(gtx, false, showManual) },
		v.labCard,
	}
	if showManual {
		sections = append(sections,
			func(gtx C) D { return v.checkCard(gtx, running, lines, res, wait) },
			func(gtx C) D { return v.profileCheckCard(gtx, running || v.checkDone != nil || autoSnap.Running) },
		)
	}
	sections = append(sections,
		v.startupCard,
		v.themeCard,
		v.adapterCard,
		v.fakeCard,
		v.presetShareCard,
		v.advancedCard,
		v.aboutCard,
	)
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		v.title("Настройки"),
		layout.Flexed(1, func(gtx C) D {
			// A handful of unequal cards form one page. Virtualizing them separately
			// makes Gio estimate its height from the cards currently in view, so
			// the scrollbar jumps as the large check result leaves the viewport.
			return v.list(gtx, &v.page, 1, func(gtx C, _ int) D {
				kids := make([]layout.FlexChild, 0, len(sections))
				for _, section := range sections {
					kids = append(kids, layout.Rigid(func(gtx C) D {
						return layout.Inset{Bottom: 12, Right: 10}.Layout(gtx, section)
					}))
				}
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
			})
		}),
		vspace(10),
		layout.Rigid(func(gtx C) D {
			msgC := colGreen
			if v.saveErr {
				msgC = colRed
			}
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return v.button(gtx, &v.save, "Сохранить", true, true) }),
				hspace(10),
				layout.Rigid(func(gtx C) D { return v.button(gtx, &v.reset, "Отменить изменения", false, true) }),
				hspace(14),
				layout.Flexed(1, v.label(13, msgC, v.saveMsg).Layout))
		}))
}

func (v *view) runStartupAction(action func() (bool, error)) {
	done := make(chan startupResult, 1)
	v.startupPending = done
	go func() {
		on, err := action()
		done <- startupResult{on: on, err: err}
		changes.Add(1)
	}()
}

func (v *view) startupCard(gtx C) D {
	if v.startupRead == nil && v.startupHint == "" {
		return D{}
	}
	hint := "После входа в Windows MatchRoute останется в трее и включится с сохранёнными настройками."
	if v.startupRead == nil {
		hint = v.startupHint
	} else if !v.startupLoaded && v.startupPending == nil {
		v.runStartupAction(v.startupRead)
	}
	if v.startupPending != nil {
		select {
		case v.startupState = <-v.startupPending:
			v.startupLoaded, v.startupPending = true, nil
		default:
		}
	}
	if v.startupRead != nil && v.startupPending == nil && v.startupButton.Clicked(gtx) {
		if v.startupState.err != nil {
			v.runStartupAction(v.startupRead)
		} else {
			enable := !v.startupState.on
			v.runStartupAction(func() (bool, error) {
				if err := v.startupWrite(enable); err != nil {
					return false, err
				}
				return v.startupRead()
			})
		}
	}
	return v.card(gtx, func(gtx C) D {
		children := v.sectionTitle("Автозапуск и автовключение", hint)
		if v.startupRead != nil {
			label := "Включить автозапуск"
			if v.startupPending != nil {
				label = "Проверяем автозапуск…"
			} else if v.startupState.err != nil {
				label = "Проверить снова"
				children = append(children, layout.Rigid(v.label(13, colRed, v.startupState.err.Error()).Layout), vspace(8))
			} else if v.startupState.on {
				label = "Отключить автозапуск"
			}
			children = append(children, layout.Rigid(func(gtx C) D {
				return v.button(gtx, &v.startupButton, label, !v.startupState.on, v.startupPending == nil)
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
	})
}

func (v *view) sectionTitle(s, hint string) []layout.FlexChild {
	kids := []layout.FlexChild{layout.Rigid(bold(v.label(15, colText, s)).Layout)}
	if hint != "" {
		kids = append(kids, vspace(4), layout.Rigid(v.label(12, colMuted, hint).Layout))
	}
	return append(kids, vspace(12))
}

// checkNextStep always gives a finished check a visible next action. Clean beacons do not
// establish that game servers pass too; an inconclusive check can still be tried in a match.
func checkNextStep(r *checkResult, st state) (string, string) {
	if r.Recommend != nil {
		if st == stateOn {
			return "Применить настройки", "MatchRoute уже включён. Применение рекомендации может перезапустить соединения."
		}
		return "Применить и включить MatchRoute", "Кнопка сохранит рекомендованные фейк и TTL и включит MatchRoute."
	}
	if st == stateOn {
		return "MatchRoute уже включён", "Попробуйте найти матч. Если не получится, скопируйте отчёт после попытки."
	}
	if r.Freeze == "no_reply" || r.Freeze == "unclear" || r.Freeze == "" {
		return "Включить с текущими настройками", "Проверка не дала определённого результата. Можно попробовать текущие настройки в игре."
	}
	return "Включить MatchRoute", "Проверка не предложила менять настройки. Включите MatchRoute и попробуйте найти матч."
}

func (v *view) autoBusy() bool {
	if v.lab.done != nil {
		return true
	}
	snap, _ := v.check.autoState()
	return snap.Running || v.autoActionDone != nil || v.conflictCleanupDone != nil
}

func (v *view) syncAutoSetup(gtx C) {
	if v.foreignInitDone != nil {
		select {
		case conflict := <-v.foreignInitDone:
			v.foreignInitDone = nil
			if v.foreignTunnel == "" {
				v.foreignTunnel = conflict
			}
		default:
		}
	}
	if v.conflictCleanupDone != nil {
		select {
		case res := <-v.conflictCleanupDone:
			v.conflictCleanupDone = nil
			v.foreignTunnel = res.report.Remaining
			if res.autoStart {
				v.check.refreshConflict(res.target, res.report.Remaining)
			}
			v.cleanupServices.Value, v.cleanupForce.Value = false, false
			v.proxyChanged = v.proxyChanged || res.report.ProxyChanged
			v.draftFor = 0
			if res.report.Remaining == "" {
				v.skipConflict = false
				v.autoActionErr = false
				if len(res.report.Closed) > 0 {
					v.autoActionMsg = "Закрыто: " + strings.Join(res.report.Closed, ", ") + "."
				} else {
					v.autoActionMsg = "Конфликтующие программы закрыты."
				}
				if res.autoStart && !v.check.startAutoWithOptions(v.ctl, false) {
					_, waitNow := v.check.autoState()
					if waitNow > 0 {
						v.autoActionMsg += fmt.Sprintf(" Повторная проверка будет доступна через %d с.", int(waitNow.Seconds())+1)
					}
				}
			} else {
				v.autoActionErr = true
				hint := fmt.Sprintf("Не удалось закрыть автоматически (%s). Закройте вручную или продолжите с конфликтом.", res.report.Remaining)
				if res.report.Err != nil {
					hint = fmt.Sprintf("Не удалось закрыть (%s): %s. Закройте вручную или продолжите с конфликтом.", res.report.Remaining, res.report.Err.Error())
				}
				switch {
				case res.report.Remaining != res.target:
					hint = "Сейчас активно другое подключение — " + res.report.Remaining + ". Проверьте его перед продолжением."
				case specificConflict(res.target) == "Happ":
					hint = "Туннель Happ ещё активен. Откройте Happ, отключите VPN кнопкой питания и повторите проверку."
				case specificConflict(res.target) == "Zapret":
					hint = "Zapret ещё работает. Закройте его окно или разрешите завершение процесса и повторите проверку."
				}
				v.autoActionMsg = hint
			}
		default:
		}
	}
	if v.autoActionDone != nil {
		select {
		case err := <-v.autoActionDone:
			v.autoActionDone = nil
			v.autoActionErr = err != nil
			if err != nil {
				v.autoActionMsg = err.Error()
			} else {
				v.autoActionMsg = "Настройки обновлены."
			}
			v.draftFor = 0
			v.connections.loaded = false
		default:
		}
	}
	snap, wait := v.check.autoState()
	if wait > 0 && v.ctl.manualWarpRetry(snap) {
		wait = 0
	}
	if snap.Gen != v.lastAutoGen {
		v.lastAutoGen = snap.Gen
		if !snap.Running {
			v.draftFor = 0
			v.connections.loaded = false
			v.autoActionMsg, v.autoActionErr = "", false
		}
	}
	running, _, _, _ := v.check.state()
	stLab, _ := v.ctl.state()
	v.updateLab(gtx, running || v.autoBusy() || v.profileCheck.busy() || stLab != stateOff)
	busy := v.lab.done != nil || snap.Running || running || v.checkDone != nil || v.profileCheck.busy() || v.autoActionDone != nil || v.conflictCleanupDone != nil

	if snap.Result != nil && snap.Result.Success {
		v.firstRun = false
	}
	if v.autoDetails.Clicked(gtx) {
		v.showAutoDetails = !v.showAutoDetails
	}
	if v.routeActions(gtx, snap.Result, busy) {
		return
	}
	if v.autoSetupBtn.Clicked(gtx) && !busy && (wait <= 0 || v.ctl.changedNetwork() || v.ctl.matchState().canRetry()) {
		v.showAutoDetails = false
		v.foreignTunnel = networkConflictFor(v.ctl.settings().Adapter)
		v.reportMsg, v.checkMsg, v.autoActionMsg, v.autoActionErr = "", "", "", false
		v.retry = retryCountdown{}
		v.check.startAutoWithOptions(v.ctl, v.skipConflict)
		return
	}
	if v.tab == tabMain && v.supportUI.snapshot == nil && !busy && v.foreground != nil && v.foreground() && v.mainList.Position.First == 0 && !v.skipConflict && v.foreignTunnel == "" {
		guard := v.ctl.retryCandidate(gtx.Now)
		if left := v.retry.tick(gtx.Now, guard.failed, guard.eng != nil); left >= 0 {
			if left == 0 {
				v.retry = retryCountdown{}
				v.check.startGuided(v.ctl, false, guard)
				return
			}
			gtx.Execute(op.InvalidateCmd{At: gtx.Now.Add(time.Second)})
		}
	} else {
		v.retry = retryCountdown{}
	}
	if v.restoreProxy.Clicked(gtx) && !busy && v.proxyChanged {
		if err := setSystemProxyEnabled(true); err != nil {
			v.autoActionErr = true
			v.autoActionMsg = err.Error()
		} else {
			v.proxyChanged = false
			v.autoActionErr = false
			v.autoActionMsg = "Прокси Windows снова включён."
			v.foreignTunnel = networkConflictFor(v.ctl.settings().Adapter)
		}
		return
	}
	if v.autoCloseConflictBtn.Clicked(gtx) && !busy {
		autoStart := snap.Result != nil && snap.Result.Conflict != ""
		done := make(chan conflictCleanupResult, 1)
		v.conflictCleanupDone = done
		v.autoActionErr = false
		v.autoActionMsg = "Проверяю отключение…"
		fn := v.closeConflictFn
		target := v.foreignTunnel
		if autoStart {
			target = snap.Result.Conflict
		}
		if fn == nil {
			options := cleanupOptions{adapter: v.ctl.settings().Adapter, target: target, services: v.cleanupTarget == target && (v.cleanupServices.Value || specificConflict(target) != ""), force: v.cleanupTarget == target && v.cleanupForce.Value}
			v.cleanupServices.Value, v.cleanupForce.Value = false, false
			fn = func() conflictCleanupReport { return cleanConflict(options) }
		}
		go func() {
			done <- conflictCleanupResult{target: target, autoStart: autoStart, report: fn()}
			changes.Add(1)
		}()
	}
	if v.autoSkipConflictBtn.Clicked(gtx) && !busy {
		v.skipConflict = true
		v.autoActionErr = false
		if snap.Result != nil && snap.Result.Conflict != "" {
			if wait <= 0 && v.check.startAutoWithOptions(v.ctl, true) {
				v.autoActionMsg = ""
			} else if wait > 0 {
				v.autoActionMsg = fmt.Sprintf("Конфликт пропущен. Повтор проверки будет доступен через %d с.", int(wait.Seconds())+1)
			}
		} else {
			v.autoActionMsg = "Предупреждение о конфликте пропущено."
		}
	}
	st, _ := v.ctl.state()
	if v.autoPowerBtn.Clicked(gtx) && !busy && st == stateOff {
		done := make(chan error, 1)
		v.autoActionDone = done
		v.autoActionMsg, v.autoActionErr = "Включаю MatchRoute…", false
		ctl := v.ctl
		go func() {
			ctl.start()
			s, why := ctl.state()
			var err error
			if s != stateOn {
				if why == "" {
					why = "не удалось включить MatchRoute"
				}
				err = errors.New(why)
			}
			done <- err
			changes.Add(1)
		}()
	}
	runSwitch := func(gameThroughVPN bool) {
		var fake string
		var ttl int
		if snap.Result != nil {
			fake, ttl = snap.Result.WinningFake, snap.Result.WinningTTL
		}
		done := make(chan error, 1)
		v.autoActionDone = done
		v.autoActionMsg, v.autoActionErr = "Переключаю режим маршрутизации…", false
		ctl := v.ctl
		go func() {
			done <- switchAutoSetupGameRoute(ctl, gameThroughVPN, fake, ttl)
			changes.Add(1)
		}()
	}
	if v.autoSwitchVPNBtn.Clicked(gtx) && !busy {
		runSwitch(true)
	}
	if v.autoSwitchDirectBtn.Clicked(gtx) && !busy {
		runSwitch(false)
	}
	if v.autoOpenConnBtn.Clicked(gtx) {
		v.tab, v.tabSince = tabWarp, gtx.Now
		v.connections.loaded = false
		v.animating = true
	}
	if v.autoToggleManual.Clicked(gtx) {
		v.manualChecksOpen = !v.manualChecksOpen
	}
}

func (v *view) autoSetupCard(gtx C, compact, manualExpanded bool) D {
	snap, wait := v.check.autoState()
	running, checkLines, _, _ := v.check.state()
	busy := v.lab.done != nil || snap.Running || running || v.checkDone != nil || v.profileCheck.busy() || v.autoActionDone != nil || v.conflictCleanupDone != nil
	st, _ := v.ctl.state()
	warp := v.ctl.desktopWARP()

	hint := "Сначала проверим игру напрямую. Если понадобится, подберём ВПН, в том числе для всего IPv4 с исключениями."
	match := v.ctl.matchState()
	if st == stateOn {
		hint = desktopSetupMatchHint(warp, match, compact)
	}
	newNetwork := v.ctl.changedNetwork()
	if wait > 0 && v.ctl.manualWarpRetry(snap) {
		wait = 0
	}
	if match.canRetry() || newNetwork {
		wait = 0
		if match.canRetry() {
			hint = strings.TrimSpace(hint + " " + setupRecheckNotice)
		} else {
			hint = strings.TrimSpace(hint + " Подбор может прервать соединение.")
		}
	}
	if v.firstRun && st == stateOff {
		hint = "Сначала проверим прямое подключение. Если потребуется, подберём ВПН."
	}
	if snap.Running {
		hint = "Проверка идёт автоматически. На сложной сети она может занять около 12 минут."
	}
	return v.card(gtx, func(gtx C) D {
		kids := v.sectionTitle("Автонастройка", hint)
		mainBtnLabel := "Настроить и включить"
		if st == stateOn {
			mainBtnLabel = "Настроить заново"
		}
		mainPrimary := !snap.Running && (snap.Result == nil || !snap.Result.Success)
		mainEnabled := !busy && wait <= 0 && (st == stateOff || st == stateOn)
		if v.conflictCleanupDone != nil {
			mainBtnLabel = "Закрываю конфликт…"
		} else if snap.Running {
			mainBtnLabel = "Идёт настройка…"
		} else if wait > 0 {
			mainBtnLabel = fmt.Sprintf("Кнопка доступна через %d с", int(wait.Seconds())+1)
		} else if snap.Result != nil && snap.Result.Success {
			mainBtnLabel = "Настроить заново"
		}

		if match.entered() && !snap.Running && !busy {
			mainBtnLabel = setupRecheckLabel
			mainPrimary = match.detail != ""
		}
		if match.repair && !snap.Running && !busy {
			mainBtnLabel = "Решить проблему"
			mainPrimary = true
		}
		if warp == desktopWARPUnavailable && match.phase == waitingMatch {
			mainPrimary = true
		}
		if newNetwork && !busy {
			mainBtnLabel = "Настроить для новой сети"
			mainPrimary = true
		}
		v.ctl.mu.Lock()
		eng := v.ctl.eng
		v.ctl.mu.Unlock()
		res, headCol := desktopSetupDisplay(snap.Result, st, eng != nil && eng.trial != nil, warp)
		if newNetwork {
			res = nil
		}
		if (match.phase == failedMatch || match.repair || (match.phase == confirmedMatch && match.detail != "")) && res != nil && res.Conflict == "" {
			res = nil
		}
		showConflictCTA := !snap.Running && res != nil && res.Conflict != ""
		if v.proxyChanged {
			kids = append(kids, vspace(6), layout.Rigid(func(gtx C) D {
				return v.smallButton(gtx, &v.restoreProxy, "Снова включить системный прокси", !busy)
			}))
		}
		conflict := v.foreignTunnel
		if showConflictCTA {
			conflict = res.Conflict
		}
		if conflict != v.cleanupTarget {
			v.cleanupTarget = conflict
			v.cleanupForce.Value, v.cleanupServices.Value = false, false
		}
		if (showConflictCTA || (conflict != "" && !v.skipConflict)) && !snap.Running && !strings.Contains(conflict, "прокси") {
			if name := specificConflict(conflict); name != "" {
				warning := "Кнопка остановит службу Happ и отключит VPN для всего компьютера. Можно отключить VPN вручную в Happ, затем нажать эту же кнопку для проверки."
				if name == "Zapret" {
					warning = "Кнопка остановит службу Zapret. Если Zapret запущен в отдельном окне, закройте его вручную или разрешите завершение процесса."
				}
				kids = append(kids, vspace(6), layout.Rigid(v.label(12, colYellow, warning).Layout))
				if name == "Zapret" {
					kids = append(kids, layout.Rigid(func(gtx C) D {
						return v.connectionCheck(gtx, &v.cleanupForce, "Разрешить принудительно завершить процесс Zapret")
					}))
				}
				kids = append(kids, vspace(6))
			} else {
				group := "обхода DPI"
				if strings.HasPrefix(conflict, "ВПН") {
					group = "сторонних ВПН"
				}
				warning := "Для фонового обхода DPI выберите остановку служб или завершение процессов. Можно закрыть его вручную."
				if group == "сторонних ВПН" {
					warning = "Окна сторонних ВПН получат запрос закрытия. Дополнительные действия затронут все известные ВПН."
				}
				kids = append(kids, vspace(6), layout.Rigid(v.label(12, colYellow, warning).Layout),
					layout.Rigid(func(gtx C) D {
						return v.connectionCheck(gtx, &v.cleanupServices, "Остановить известные службы "+group)
					}),
					layout.Rigid(func(gtx C) D {
						return v.connectionCheck(gtx, &v.cleanupForce, "Принудительно завершить процессы "+group)
					}), vspace(6))
			}
		}
		showPowerCTA := !snap.Running && !showConflictCTA && res != nil && res.Success && st == stateOff
		showConnCTA := !snap.Running && !showConflictCTA && res != nil && res.NeedsCustomVPN && !showPowerCTA

		kids = append(kids, layout.Rigid(func(gtx C) D {
			var btns []layout.FlexChild
			switch {
			case showConflictCTA:
				closeLabel := cleanupLabel(res.Conflict, true, v.cleanupForce.Value)
				if v.conflictCleanupDone != nil {
					closeLabel = "Закрываю…"
				}
				btns = append(btns,
					layout.Rigid(func(gtx C) D {
						return v.button(gtx, &v.autoCloseConflictBtn, closeLabel, true, !busy)
					}),
					hspace(10),
					layout.Rigid(func(gtx C) D {
						return v.button(gtx, &v.autoSkipConflictBtn, setupContinueConflictLabel, false, !busy)
					}),
				)
			case showPowerCTA:
				powerLabel := "Включить MatchRoute"
				if v.autoActionDone != nil {
					powerLabel = "Включаю…"
				}
				btns = append(btns,
					layout.Rigid(func(gtx C) D {
						return v.button(gtx, &v.autoPowerBtn, powerLabel, true, !busy)
					}),
					hspace(10),
					layout.Rigid(func(gtx C) D {
						return v.button(gtx, &v.autoSetupBtn, mainBtnLabel, mainPrimary, mainEnabled)
					}),
				)
			case showConnCTA:
				btns = append(btns,
					layout.Rigid(func(gtx C) D {
						return v.button(gtx, &v.autoOpenConnBtn, "Открыть «Подключения»", true, true)
					}),
					hspace(10),
					layout.Rigid(func(gtx C) D {
						return v.button(gtx, &v.autoSetupBtn, mainBtnLabel, mainPrimary, mainEnabled)
					}),
				)
			default:
				btns = append(btns, layout.Rigid(func(gtx C) D {
					return v.button(gtx, &v.autoSetupBtn, mainBtnLabel, mainPrimary, mainEnabled)
				}))
			}
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, btns...)
		}))

		if v.foreignTunnel != "" && !v.skipConflict && !snap.Running && !showConflictCTA {
			kids = append(kids,
				vspace(8),
				layout.Rigid(v.label(12, colYellow,
					fmt.Sprintf("Обнаружен конфликт (%s). Закройте программу перед замером; её служба может работать и после закрытия окна.", v.foreignTunnel)).Layout),
				vspace(6),
				layout.Rigid(func(gtx C) D {
					closeLabel := cleanupLabel(v.foreignTunnel, false, v.cleanupForce.Value)
					if v.conflictCleanupDone != nil {
						closeLabel = "Закрываю…"
					}
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							return v.smallButton(gtx, &v.autoCloseConflictBtn, closeLabel, !busy)
						}),
						hspace(8),
						layout.Rigid(func(gtx C) D {
							return v.smallButton(gtx, &v.autoSkipConflictBtn, "Не закрывать", !busy)
						}),
					)
				}),
			)
		}

		if !snap.Running && !newNetwork {
			for _, notice := range autoSetupVisibleNotices(snap.Result) {
				kids = append(kids, vspace(6), layout.Rigid(v.label(12, colYellow, notice).Layout))
			}
		}

		if snap.Running {
			stageLabel := snap.Stage
			if stageLabel == "" {
				stageLabel = "Подготовка"
			}
			kids = append(kids,
				vspace(10),
				layout.Rigid(bold(v.label(13, colYellow, stageLabel)).Layout),
			)
			if snap.StageText != "" {
				kids = append(kids, vspace(3), layout.Rigid(v.label(13, colText, snap.StageText).Layout))
			}
			show := snap.Lines
			if len(show) > 3 {
				show = show[len(show)-3:]
			}
			for _, l := range show {
				if l == snap.StageText {
					continue
				}
				l := l
				kids = append(kids, vspace(2), layout.Rigid(mono(v.label(12, colMuted, strings.TrimSpace(l))).Layout))
			}
			if len(checkLines) > 0 {
				sub := checkLines
				if len(sub) > 2 {
					sub = sub[len(sub)-2:]
				}
				for _, l := range sub {
					l := l
					kids = append(kids, vspace(2), layout.Rigid(mono(v.label(12, colMuted, strings.TrimSpace(l))).Layout))
				}
			}
		} else if res != nil {
			kids = append(kids, vspace(10), layout.Rigid(bold(v.label(14, headCol, res.Headline)).Layout))
			if compact && res.Success && len(res.SummaryLines) > 0 {
				label := "Показать подробности"
				if v.showAutoDetails {
					label = "Скрыть подробности"
				}
				kids = append(kids, vspace(6), layout.Rigid(func(gtx C) D { return v.smallButton(gtx, &v.autoDetails, label, true) }))
			}
			if !compact || v.showAutoDetails || !res.Success {
				for _, l := range res.SummaryLines {
					l := l
					kids = append(kids, vspace(4), layout.Rigid(v.label(13, colText, "• "+l).Layout))
				}
			}
			if res.AutoStarted && st == stateOn && warp == desktopWARPNotSelected {
				kids = append(kids, vspace(6), layout.Rigid(bold(v.label(13, colGreen, "MatchRoute включён.")).Layout))
			}
			if res.ActionHint != "" {
				hintCol := colMuted
				if !res.Success {
					hintCol = colYellow
				}
				kids = append(kids, vspace(6), layout.Rigid(v.label(12, hintCol, res.ActionHint).Layout))
			}

			curConn := v.ctl.settings().Connection
			v.ctl.mu.Lock()
			var curTrial *gameTrial
			if v.ctl.eng != nil {
				curTrial = v.ctl.eng.trial
			}
			curHealth := v.ctl.health
			v.ctl.mu.Unlock()
			if !compact && res.VPNUsed && curConn.Enabled && curConn.Protocol != "" && curConn.Protocol != "off" {
				if !curConn.AllIPv4 && res.OfferGameVPN {
					kids = append(kids, vspace(8), layout.Rigid(func(gtx C) D {
						return v.smallButton(gtx, &v.autoSwitchVPNBtn, "Не пускает в матч? Переключить игру в ВПН", !busy)
					}))
				} else if curConn.AllIPv4 && res.DirectGamePct >= 40 {
					kids = append(kids, vspace(8), layout.Rigid(func(gtx C) D {
						return v.smallButton(gtx, &v.autoSwitchDirectBtn, setupDirectSwitchLabel, !busy)
					}))
				}
			} else if compact {
				if ok, hint := offerDirectOnOverview(res, curConn, match, curHealth, curTrial); ok {
					kids = append(kids, vspace(8), layout.Rigid(v.label(12, colYellow, hint).Layout),
						vspace(4), layout.Rigid(func(gtx C) D {
							return v.smallButton(gtx, &v.autoSwitchDirectBtn, setupDirectSwitchLabel, !busy)
						}))
				}
			}
			if res.NeedsCustomVPN && showPowerCTA {
				kids = append(kids, vspace(8), layout.Rigid(func(gtx C) D {
					return v.smallButton(gtx, &v.autoOpenConnBtn, "Добавить ВПН в «Подключениях»", true)
				}))
			}
		}

		if st == stateOn {
			if line, stalled := v.ctl.liveGameStatus(gtx.Now); line != "" {
				color := colText
				if stalled {
					color = colYellow
					if !match.repair {
						line += " · повторите настройку из лобби"
					}
				}
				kids = append(kids, vspace(8), layout.Rigid(v.label(12, color, line).Layout))
			}
		}
		if !snap.Running {
			kids = v.routeButtons(kids, res, compact, busy)
		}
		if v.autoActionMsg != "" {
			c := colGreen
			if v.autoActionErr {
				c = colRed
			}
			kids = append(kids, vspace(8), layout.Rigid(v.label(13, c, v.autoActionMsg).Layout))
		}

		if !compact {
			kids = append(kids, vspace(10), layout.Rigid(func(gtx C) D {
				return v.smallButton(gtx, &v.copyShort, "Скопировать короткий отчёт для чата", v.reportDone == nil)
			}))

			manualLabel := "Ручная проверка и диагностика ▾"
			if v.manualChecksOpen {
				manualLabel = "Скрыть ручную проверку ▴"
			}
			kids = append(kids,
				vspace(12),
				layout.Rigid(v.divider),
				vspace(10),
				layout.Rigid(func(gtx C) D {
					var row []layout.FlexChild
					if !manualExpanded {
						row = append(row,
							layout.Rigid(func(gtx C) D {
								return v.smallButton(gtx, &v.copyReport, "Подробный отчёт", v.reportDone == nil)
							}),
							hspace(8),
							layout.Rigid(func(gtx C) D {
								return v.smallButton(gtx, &v.openIssue, "GitHub · публично", true)
							}),
							hspace(8),
						)
					}
					row = append(row, layout.Rigid(func(gtx C) D {
						return v.smallButton(gtx, &v.autoToggleManual, manualLabel, true)
					}))
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx, row...)
				}),
			)
			if v.reportMsg != "" && !manualExpanded {
				kids = append(kids, vspace(6), layout.Rigid(v.label(12, colGreen, v.reportMsg).Layout))
			}
		}

		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

type quickSetupApplyResult struct {
	msg     string
	err     bool
	changed bool
}

func finishQuickSetupDecision(ctl *controller, res *checkResult) quickSetupApplyResult {
	if res == nil {
		return quickSetupApplyResult{msg: "Готово: проверьте результат ниже и нажмите кнопку включения MatchRoute."}
	}
	if res.Recommend != nil {
		rec := *res.Recommend
		if err := ctl.update(func(cur *settings) error {
			cur.Fake, cur.FakeTTL = rec.Fake, rec.FakeTTL
			return nil
		}); err != nil {
			return quickSetupApplyResult{msg: "Проверка завершена, но применить фейк не удалось: " + err.Error(), err: true}
		}
		return quickSetupApplyResult{
			msg:     fmt.Sprintf("Готово: применён рабочий обход (%s, TTL %d). Можно включать MatchRoute.", fakes.Label(rec.Fake), rec.FakeTTL),
			changed: true,
		}
	}
	cur := ctl.settings()
	migrateLegacyWarp(&cur)
	if res.Freeze == "yes" && cur.Connection.Enabled && cur.Connection.Protocol != "off" && !cur.Connection.AllIPv4 {
		label := vpn.ProtocolLabel(cur.Connection.Protocol)
		if err := ctl.update(func(s *settings) error {
			migrateLegacyWarp(s)
			s.Connection.AllIPv4 = true
			s.Connection.BypassRU = true
			s.Connection.BypassGames = false
			s.Connection.BlockQUIC = true
			s.Connection.Epic = true
			s.Connection.EpicAlways = true
			return nil
		}); err != nil {
			return quickSetupApplyResult{msg: "Прямой UDP заблокирован, переключить на ВПН не удалось: " + err.Error(), err: true}
		}
		return quickSetupApplyResult{
			msg:     fmt.Sprintf("Готово: прямой UDP замораживается — включён режим «Всё в ВПН + обход РФ» через %s (российские сайты напрямую).", label),
			changed: true,
		}
	}
	return quickSetupApplyResult{msg: "Готово: проверка завершена, можно включать MatchRoute."}
}

type presetActionResult struct {
	msg      string
	err      bool
	imported bool
}

func (v *view) updatePresetActions(gtx C) {
	if v.presetDone != nil {
		select {
		case res := <-v.presetDone:
			v.presetDone = nil
			v.presetMsg, v.presetErr = res.msg, res.err
			if res.imported {
				v.draftFor = 0
				v.connections.loaded = false
			}
		default:
		}
	}
	busy := v.presetDone != nil
	if v.presetExport.Clicked(gtx) && !busy && v.savePresetFile != nil {
		v.presetMsg, v.presetErr = "Сохраняю пресет…", false
		done := make(chan presetActionResult, 1)
		v.presetDone = done
		snap := v.ctl.settings()
		save := v.savePresetFile
		go func() {
			path, err := save()
			if err != nil {
				done <- presetActionResult{msg: err.Error(), err: true}
			} else if path == "" {
				done <- presetActionResult{}
			} else if data, err := marshalPortablePreset(snap); err != nil {
				done <- presetActionResult{msg: err.Error(), err: true}
			} else if err := os.WriteFile(path, data, 0o600); err != nil {
				done <- presetActionResult{msg: "Не удалось записать файл: " + err.Error(), err: true}
			} else {
				done <- presetActionResult{msg: "Пресет сохранён (без ключей ВПН и паролей)."}
			}
			changes.Add(1)
		}()
	}
	if v.presetImport.Clicked(gtx) && !busy && v.pickPresetFile != nil {
		v.presetMsg, v.presetErr = "Открываю пресет…", false
		done := make(chan presetActionResult, 1)
		v.presetDone = done
		pick := v.pickPresetFile
		ctl := v.ctl
		go func() {
			path, err := pick()
			if err != nil {
				done <- presetActionResult{msg: err.Error(), err: true}
			} else if path == "" {
				done <- presetActionResult{}
			} else if raw, err := os.ReadFile(path); err != nil {
				done <- presetActionResult{msg: "Не удалось прочитать файл: " + err.Error(), err: true}
			} else if err := ctl.update(func(cur *settings) error {
				next, err := applyPortablePreset(*cur, raw)
				if err != nil {
					return err
				}
				*cur = next
				return nil
			}); err != nil {
				done <- presetActionResult{msg: err.Error(), err: true}
			} else {
				done <- presetActionResult{msg: "Пресет применён. Ключи ВПН и адаптер сохранены.", imported: true}
			}
			changes.Add(1)
		}()
	}
}

func (v *view) presetShareCard(gtx C) D {
	return v.card(gtx, func(gtx C) D {
		kids := v.sectionTitle("Пресет настроек", "Экспорт и импорт правил маршрутизации (игры, домены, фейк и TTL) без ключей WARP и ссылок ВПН.")
		busy := v.presetDone != nil
		kids = append(kids, layout.Rigid(func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					return v.button(gtx, &v.presetExport, "Экспорт пресета", false, !busy && v.savePresetFile != nil)
				}),
				hspace(10),
				layout.Rigid(func(gtx C) D {
					return v.button(gtx, &v.presetImport, "Импорт пресета", false, !busy && v.pickPresetFile != nil)
				}),
			)
		}))
		if v.presetMsg != "" {
			c := colGreen
			if v.presetErr {
				c = colRed
			}
			kids = append(kids, vspace(8), layout.Rigid(v.label(13, c, v.presetMsg).Layout))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

func (v *view) checkCard(gtx C, running bool, lines []string, res *checkResult, wait time.Duration) D {
	return v.card(gtx, func(gtx C) D {
		kids := v.sectionTitle("Проверка провайдера", "Сохраняет ли роутер порт, есть ли заморозка, какие фейк и TTL подходят. "+
			"Около 1–3 минут, пробы с паузами, чтобы не насторожить провайдера.")
		label := "Проверить"
		enabled := !running && wait <= 0 && !v.profileCheck.busy() && !v.autoBusy()
		if running {
			label = "Идёт проверка…"
		} else if wait > 0 {
			label = fmt.Sprintf("Снова можно через %d с", int(wait.Seconds())+1)
		}
		kids = append(kids, layout.Rigid(func(gtx C) D {
			return v.button(gtx, &v.runCheck, label, false, enabled && v.checkDone == nil)
		}))
		if v.foreignTunnel != "" {
			kids = append(kids, vspace(8), layout.Rigid(v.label(12, colYellow,
				fmt.Sprintf("Обнаружен конфликт (%s): для точной проверки выключите его.", v.foreignTunnel)).Layout))
		}
		if res != nil && !running {
			st, _ := v.ctl.state()
			action, hint := checkNextStep(res, st)
			canStart := st != stateStarting && (st != stateOn || res.Recommend != nil) && v.checkDone == nil
			if v.checkDone != nil {
				action = "Включаю MatchRoute…"
			}
			kids = append(kids, vspace(12), layout.Rigid(v.label(13, colMuted, hint).Layout), vspace(8),
				layout.Rigid(func(gtx C) D { return v.button(gtx, &v.applyCheck, action, true, canStart) }))
			if v.checkMsg != "" {
				c := colGreen
				if v.checkErr {
					c = colRed
				}
				kids = append(kids, vspace(8), layout.Rigid(v.label(13, c, v.checkMsg).Layout))
			}
		}
		if len(lines) > 0 {
			show := lines
			if len(show) > 14 {
				show = show[len(show)-14:]
			}
			kids = append(kids, vspace(12))
			for _, l := range show {
				l := l
				kids = append(kids, layout.Rigid(mono(v.label(12, colMuted, l)).Layout))
			}
		}
		if res != nil {
			kids = append(kids, vspace(10))
			for _, l := range res.Summary {
				l := l
				c := colText
				if strings.Contains(l, "МЕНЯЕТ") || strings.Contains(l, "убивает") {
					c = colYellow
				}
				kids = append(kids, layout.Rigid(func(gtx C) D {
					return layout.Inset{Bottom: 3}.Layout(gtx, v.label(13, c, "• "+l).Layout)
				}))
			}
		}
		kids = append(kids, vspace(12), layout.Rigid(func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					return v.button(gtx, &v.copyReport, "Скопировать отчёт", false, v.reportDone == nil)
				}),
				hspace(10),
				layout.Rigid(func(gtx C) D { return v.button(gtx, &v.openIssue, "GitHub · публично", false, true) }),
				hspace(12),
				layout.Flexed(1, v.label(13, colGreen, v.reportMsg).Layout))
		}), vspace(6), layout.Rigid(v.label(12, colMuted, "Копируйте сразу после ошибки. Запускать проверку не нужно. MatchRoute проверит до двух попыток за полчаса в FortniteGame.log и покажет доступные сведения о маршрутах и портах. IP скрыты. Укажите режим и код острова.").Layout))
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

func (v *view) themeCard(gtx C) D {
	return v.card(gtx, func(gtx C) D {
		kids := v.sectionTitle("Оформление", "")
		kids = append(kids, layout.Rigid(func(gtx C) D {
			return layout.Flex{}.Layout(gtx,
				v.radio("system", "Как в Windows", &v.theme), hspace(18),
				v.radio("dark", "Тёмная", &v.theme), hspace(18),
				v.radio("light", "Светлая", &v.theme))
		}))
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

func (v *view) radio(key, text string, group *widget.Enum) layout.FlexChild {
	return layout.Rigid(func(gtx C) D {
		rb := material.RadioButton(v.th, group, key, text)
		rb.Color, rb.IconColor, rb.Size = colText, colGreen, unit.Dp(20)
		return rb.Layout(gtx)
	})
}

func (v *view) adapterCard(gtx C) D {
	auto := v.autoAdapter
	if auto == "" {
		auto = "Автоматически"
	}
	return v.card(gtx, func(gtx C) D {
		kids := v.sectionTitle("Сетевой адаптер", "Автовыбор предпочитает обычное подключение. Трафик MatchRoute может идти вне стороннего ВПН. Чтобы использовать конкретный адаптер, выберите его ниже.")
		kids = append(kids, v.radio("", auto, &v.adapter))
		for _, a := range v.adapters {
			s := a.Alias
			if a.Desc != "" {
				s += " — " + a.Desc
			}
			if a.Tunnel {
				s += " (похоже на ВПН)"
			}
			kids = append(kids, v.radio(a.Alias, s, &v.adapter))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

func (v *view) fakeCard(gtx C) D {
	return v.card(gtx, func(gtx C) D {
		kids := v.sectionTitle("Фейк", "Пользовательские файлы берутся из папки fakes. Если выбранного штатного файла нет, MatchRoute использует встроенную копию.")
		kids = append(kids, v.radio("", "Без фейка", &v.fake))
		for _, f := range v.fakeFiles {
			kids = append(kids, v.radio(f.Name, fmt.Sprintf("%s   (%s)", fakes.Label(f.Name), f.Name), &v.fake))
		}
		kids = append(kids, vspace(12), layout.Rigid(func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(v.label(14, colText, "TTL фейка").Layout),
				hspace(14),
				layout.Rigid(func(gtx C) D { return v.button(gtx, &v.ttlMinus, "−", false, v.ttl > 1) }),
				layout.Rigid(func(gtx C) D {
					return layout.Inset{Left: 14, Right: 14}.Layout(gtx, bold(v.label(16, colText, fmt.Sprint(v.ttl))).Layout)
				}),
				layout.Rigid(func(gtx C) D { return v.button(gtx, &v.ttlPlus, "+", false, v.ttl < 32) }),
				layout.Flexed(1, func(gtx C) D { return D{Size: image.Pt(gtx.Constraints.Min.X, 0)} }),
				layout.Rigid(func(gtx C) D { return v.button(gtx, &v.openFakes, "Открыть папку", false, true) }))
		}))
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

// aboutCard: the version and the license texts of what is built into the program
func (v *view) aboutCard(gtx C) D {
	return v.card(gtx, func(gtx C) D {
		kids := v.sectionTitle("О программе", "MatchRoute "+version+" — Windows-приложение на основе открытого проекта YUNGSLXRD (MIT). "+
			"Внутри Wintun, gVisor, Gio, шрифт Inter и другие библиотеки с открытыми лицензиями.")
		kids = append(kids, layout.Rigid(func(gtx C) D { return v.button(gtx, &v.licenses, "Лицензии", false, true) }))
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

// field: an editor on a dark rounded background
func (v *view) field(gtx C, e *widget.Editor, hint string, minLines int) D {
	return layout.Background{}.Layout(gtx,
		func(gtx C) D {
			r := gtx.Dp(12)
			d := fill(gtx, colField, r)
			rr := clip.UniformRRect(image.Rectangle{Max: d.Size}, r)
			paint.FillShape(gtx.Ops, colLine, clip.Stroke{Path: rr.Path(gtx.Ops), Width: 1}.Op())
			return d
		},
		func(gtx C) D {
			return layout.UniformInset(unit.Dp(10)).Layout(gtx, func(gtx C) D {
				ed := material.Editor(v.th, e, hint)
				ed.Color, ed.HintColor, ed.SelectionColor = colText, colGray, color.NRGBA{colGreen.R, colGreen.G, colGreen.B, 0x55}
				ed.TextSize = unit.Sp(13)
				ed.Font.Typeface = fonts.Mono
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				gtx.Constraints.Min.Y = gtx.Dp(unit.Dp(18 * minLines))
				return ed.Layout(gtx)
			})
		})
}

func (v *view) advancedCard(gtx C) D {
	labeled := func(name string, w layout.Widget) layout.FlexChild {
		return layout.Rigid(func(gtx C) D {
			return layout.Inset{Bottom: 12}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(v.label(13, colMuted, name).Layout),
					vspace(6),
					layout.Rigid(w))
			})
		})
	}
	small := func(name string, e *widget.Editor) layout.FlexChild {
		return layout.Flexed(1, func(gtx C) D {
			return layout.Inset{Right: 10}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(v.label(13, colMuted, name).Layout),
					vspace(6),
					layout.Rigid(func(gtx C) D { return v.field(gtx, e, "", 1) }))
			})
		})
	}
	return v.card(gtx, func(gtx C) D {
		kids := v.sectionTitle("Дополнительно", "Менять, только если понимаете зачем. «Отменить изменения» вернёт сохранённое.")
		kids = append(kids,
			labeled("Сети, которые идут через MatchRoute (по одной в строке)", func(gtx C) D { return v.field(gtx, &v.routes, "3.0.0.0/8", 6) }),
			labeled("Порты игровых серверов", func(gtx C) D { return v.field(gtx, &v.ports, "9000-9999, 15000-15999", 1) }),
			layout.Rigid(func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					small("Портов за раунд", &v.batch),
					small("Раундов на соединение", &v.rounds),
					small("Проверок в минуту", &v.budget))
			}),
			vspace(12),
			layout.Rigid(func(gtx C) D {
				cb := material.CheckBox(v.th, &v.passthru, "Только пропуск через адаптер, без проверок и фейка (обработка выполняется на роутере)")
				cb.Color, cb.IconColor, cb.Size = colText, colGreen, unit.Dp(20)
				return cb.Layout(gtx)
			}))
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

func pushOffset(gtx C, x, y int) op.TransformStack {
	return op.Offset(image.Pt(x, y)).Push(gtx.Ops)
}

// ---- smooth scrolling: a wheel notch moves a list by 120 px at once; here it glides

type smoothScroll struct {
	remain float32 // pixels still to scroll
}

func (v *view) scrollOf(l *widget.List) *smoothScroll {
	if v.scrolls == nil {
		v.scrolls = map[*widget.List]*smoothScroll{}
	}
	ss := v.scrolls[l]
	if ss == nil {
		ss = &smoothScroll{}
		v.scrolls[l] = ss
	}
	return ss
}

// list lays out a scrollable list whose mouse wheel glides over a few frames
func (v *view) list(gtx C, l *widget.List, n int, el layout.ListElement) D {
	ss := v.scrollOf(l)
	lo, hi := -1<<20, 1<<20
	if l.Position.First == 0 {
		lo = min(0, -l.Position.Offset)
	}
	if l.Position.First+l.Position.Count >= n {
		hi = max(0, -l.Position.OffsetLast)
	}
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: ss, Kinds: pointer.Scroll, ScrollY: pointer.ScrollRange{Min: lo, Max: hi}})
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok {
			ss.remain += e.Scroll.Y
		}
	}
	if ss.remain != 0 {
		step := ss.remain / 3
		if math.Abs(float64(step)) < 1 {
			step = ss.remain
		}
		px := int(math.Round(float64(step)))
		if px == 0 {
			px = int(math.Copysign(1, float64(ss.remain)))
		}
		l.Position.Offset += px
		ss.remain -= float32(px)
		if math.Abs(float64(ss.remain)) < 0.5 {
			ss.remain = 0
		}
		l.Position.BeforeEnd = true
		v.animating = true
		gtx.Execute(op.InvalidateCmd{})
	}
	return material.List(v.th, l).Layout(gtx, n, func(gtx C, i int) D {
		// Register before content: a nested list's wheel handler is above its parent.
		// The old full-viewport overlay was registered after children and stole events.
		rec := op.Record(gtx.Ops)
		d := el(gtx, i)
		call := rec.Stop()
		area := clip.Rect{Max: d.Size}.Push(gtx.Ops)
		pass := pointer.PassOp{}.Push(gtx.Ops)
		event.Op(gtx.Ops, ss)
		pass.Pop()
		call.Add(gtx.Ops)
		area.Pop()
		return d
	})
}
