package main

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gioui.org/font"
	"gioui.org/font/gofont"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"github.com/pkg/browser"
	"golang.org/x/image/draw"
)

type (
	C = layout.Context
	D = layout.Dimensions
)

var (
	bgColor     = rgb(0x14161a)
	cardColor   = rgb(0x1d2026)
	lineColor   = rgb(0x3a3f4a)
	textColor   = rgb(0xe8e9ec)
	dimColor    = rgb(0x9aa0aa)
	accentColor = rgb(0x4a68e0)
	okColor     = rgb(0x3ecf8e)
	badColor    = rgb(0xc93a3a)
	warnColor   = rgb(0xf5b84a)
)

var platforms = []string{"Saweria", "Trakteer", "Tako"}

var pluginLinks = map[string]string{
	"Source Clone":  "https://obsproject.com/forum/resources/source-clone.1632/",
	"Dynamic Delay": "https://obsproject.com/forum/resources/dynamic-delay.1035/",
}

const maxClips = 50 // clips kept in the list; every one is also saved in blocked/

// ui draws the window. Only the window goroutine touches it; other goroutines hand it work with post.
type ui struct {
	app    *App
	th     *material.Theme
	redraw func()

	mu      sync.Mutex // guards pending
	pending []func()

	s        Settings
	src      OBSSources
	obsErr   error
	checked  bool // OBS has been asked at least once
	busy     bool // a setup, removal, start or stop is under way
	running  bool
	state    string // "running", "error" or "stopped"
	stateMsg string

	toast      string
	toastOK    bool
	toastUntil time.Time

	list                                    widget.List
	toggle, check, setup, advanced, addFeed widget.Clickable
	plugins                                 map[string]*widget.Clickable
	platform, sens                          widget.Enum
	url, host, port, password               widget.Editor
	scene                                   string
	scenePick                               picker
	showAdvanced                            bool
	feeds                                   []*feedUI
	clips                                   []*clipUI
}

type feedUI struct {
	remove, yes, no widget.Clickable
	asking          bool
	picks           [5]picker
}

type clipUI struct {
	Blocked
	sharp, blurred paint.ImageOp
	pic, show      widget.Clickable
	shown          bool
}

func newUI(a *App, redraw func()) *ui {
	u := &ui{app: a, th: material.NewTheme(), redraw: redraw, state: "stopped", plugins: map[string]*widget.Clickable{}}
	// Bundled font, so there is always text; system fonts still fill in other scripts.
	u.th.Shaper = text.NewShaper(text.WithCollection(gofont.Collection()))
	u.th.Palette = material.Palette{Bg: bgColor, Fg: textColor, ContrastBg: accentColor, ContrastFg: rgb(0xffffff)}
	u.list.Axis = layout.Vertical
	for _, e := range []*widget.Editor{&u.url, &u.host, &u.port, &u.password} {
		e.SingleLine = true
	}
	u.url.Submit = true
	u.url.Mask, u.password.Mask = '•', '•' // both are secrets
	u.port.Filter = "0123456789"
	for p := range pluginLinks {
		u.plugins[p] = new(widget.Clickable)
	}
	a.onStatus = func(state, msg string) { u.post(func() { u.setState(state, msg) }) }
	a.onBlocked = func(b Blocked) { u.post(func() { u.addClip(b) }) }

	u.load()
	u.host.SetText(u.s.OBSHost)
	u.port.SetText(strconv.Itoa(u.s.OBSPort))
	u.password.SetText(u.s.OBSPassword)
	u.sens.Value = "0.6"
	for _, v := range []string{"0.75", "0.45"} {
		if f, _ := strconv.ParseFloat(v, 32); float32(f) == u.s.Threshold {
			u.sens.Value = v
		}
	}
	u.platform.Value = platforms[0]
	for _, p := range slices.Backward(platforms) {
		if u.s.Links[p] != "" {
			u.platform.Value = p
		}
	}
	u.fillLink()
	return u
}

// post runs f on the window goroutine before the next frame.
func (u *ui) post(f func()) {
	u.mu.Lock()
	u.pending = append(u.pending, f)
	u.mu.Unlock()
	u.redraw()
}

// load copies the app's settings, with its own feed list, so editing here never races with the app.
func (u *ui) load() {
	u.s = u.app.GetSettings()
	u.s.Feeds = slices.Clone(u.s.Feeds)
	u.feeds = nil
	for range u.s.Feeds {
		u.feeds = append(u.feeds, new(feedUI))
	}
}

func (u *ui) save() error {
	u.s.OBSHost = strings.TrimSpace(u.host.Text())
	u.s.OBSPort, _ = strconv.Atoi(u.port.Text())
	u.s.OBSPassword = u.password.Text()
	t, _ := strconv.ParseFloat(u.sens.Value, 32)
	u.s.Threshold = float32(t)
	s := u.s
	s.Feeds = slices.Clone(s.Feeds)
	return u.app.SaveSettings(s)
}

func (u *ui) trySave() {
	if err := u.save(); err != nil {
		u.fail(err)
	}
}

func (u *ui) fillLink() { u.url.SetText(u.s.Links[u.platform.Value]) }

func (u *ui) say(msg string, ok bool) {
	u.toast, u.toastOK, u.toastUntil = msg, ok, time.Now().Add(10*time.Second)
}

func (u *ui) fail(err error) { u.say(err.Error(), false) }

func (u *ui) setState(state, msg string) {
	u.state, u.stateMsg, u.running = state, msg, state != "stopped"
}

func (u *ui) addClip(b Blocked) {
	c := &clipUI{Blocked: b}
	if img, err := png.Decode(bytes.NewReader(b.PNG)); err == nil {
		tiny := image.NewNRGBA(image.Rect(0, 0, 8, 5))
		draw.CatmullRom.Scale(tiny, tiny.Bounds(), img, img.Bounds(), draw.Src, nil)
		c.sharp, c.blurred = paint.NewImageOp(img), paint.NewImageOp(tiny)
	}
	u.clips = slices.Insert(u.clips, 0, c)
	u.clips = u.clips[:min(len(u.clips), maxClips)]
}

// checkOBS asks OBS for its scenes and sources in the background.
func (u *ui) checkOBS() {
	s := u.s
	u.do(func() (func(), error) { return u.query(s), nil })
}

// query blocks; the returned func shows the answer.
func (u *ui) query(s Settings) func() {
	src, err := u.app.ListOBSSources(s)
	return func() {
		u.obsErr, u.checked = err, true
		if err == nil {
			u.src = src
			if u.scene == "" {
				u.scene = src.Current
			}
		}
	}
}

// do runs slow work off the window goroutine, then shows its result or its error.
func (u *ui) do(work func() (func(), error)) {
	u.busy = true
	go func() {
		show, err := work()
		u.post(func() {
			u.busy = false
			if show != nil {
				show()
			}
			if err != nil {
				u.fail(err)
			}
		})
	}()
}

// gone: only trust the list once OBS has answered.
func gone(src OBSSources, f FeedConfig) bool {
	return src.Current != "" && !(slices.Contains(src.Inputs, f.RawSource) && slices.Contains(src.Inputs, f.DelayedSource))
}

func (u *ui) setUp() {
	if err := u.save(); err != nil {
		u.fail(err)
		return
	}
	platform, scene, url := u.platform.Value, u.scene, u.url.Text()
	u.do(func() (func(), error) {
		name, err := u.app.SetupOverlay(platform, scene, url)
		show := u.query(u.app.GetSettings())
		return func() {
			show()
			if err == nil {
				u.load()
				u.fillLink()
				u.say(fmt.Sprintf("%s is ready. In OBS, drag “%s Media DELAYED” to where you want it, then click Start protection.", name, name), true)
			}
		}, err
	})
}

func (u *ui) removeFeed(name string) {
	u.do(func() (func(), error) {
		err := u.app.RemoveOverlay(name)
		show := u.query(u.app.GetSettings())
		return func() { show(); u.load(); u.fillLink() }, err
	})
}

func (u *ui) startStop() {
	if u.running {
		u.do(func() (func(), error) { u.app.Stop(); return nil, nil })
		return
	}
	if err := u.save(); err != nil {
		u.fail(err)
		return
	}
	s := u.app.GetSettings()
	if len(s.Feeds) == 0 {
		u.fail(errors.New("Add your media share in step 2 first."))
		return
	}
	u.do(func() (func(), error) {
		src, err := u.app.ListOBSSources(s)
		show := func() {
			u.obsErr, u.checked = err, true
			if err == nil {
				u.src = src
			}
		}
		if err != nil {
			return show, err
		}
		for _, f := range s.Feeds {
			if f.Scene == "" || f.RawSource == "" || f.DelayedSource == "" {
				return show, fmt.Errorf("Open Advanced settings and fill in every box for %s.", f.Name)
			}
			if gone(src, f) {
				return show, fmt.Errorf("%s is missing in OBS. Remove it in step 2, then set it up again.", f.Name)
			}
		}
		if err := u.app.Start(); err != nil {
			return show, err
		}
		return func() {
			show()
			if !u.running { // the first status may already have arrived
				u.setState("running", "")
			}
		}, nil
	})
}

func (u *ui) layout(gtx C) D {
	u.mu.Lock()
	todo := u.pending
	u.pending = nil
	u.mu.Unlock()
	for _, f := range todo {
		f()
	}

	paint.Fill(gtx.Ops, bgColor)
	return layout.Stack{Alignment: layout.S}.Layout(gtx,
		layout.Expanded(func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(u.header),
				layout.Rigid(func(gtx C) D {
					if u.state != "error" {
						return D{}
					}
					return u.banner(gtx, badColor, "Clips are not being checked right now. "+u.stateMsg)
				}),
				layout.Flexed(1, u.body))
		}),
		layout.Stacked(func(gtx C) D {
			if !gtx.Now.Before(u.toastUntil) {
				return D{}
			}
			gtx.Execute(op.InvalidateCmd{At: u.toastUntil})
			c := badColor
			if u.toastOK {
				c = rgb(0x1f7a53)
			}
			return layout.UniformInset(16).Layout(gtx, func(gtx C) D { return u.banner(gtx, c, u.toast) })
		}))
}

func (u *ui) header(gtx C) D {
	if u.toggle.Clicked(gtx) {
		u.startStop()
	}
	label, c := "Start protection", accentColor
	if u.running {
		label, c = "Stop protection", badColor
	}
	pill, pc := "Protection is off", dimColor
	switch u.state {
	case "running":
		pill, pc = "Protection is on", okColor
	case "error":
		pill, pc = "Not protected", warnColor
	}
	return layout.Inset{Top: 16, Bottom: 16, Left: 24, Right: 24}.Layout(gtx, func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, u.bold(18, textColor, "Shikigami")),
			layout.Rigid(u.bold(13, pc, pill)),
			layout.Rigid(layout.Spacer{Width: 16}.Layout),
			layout.Rigid(func(gtx C) D {
				if u.busy {
					gtx = gtx.Disabled()
				}
				return u.button(&u.toggle, label, c)(gtx)
			}))
	})
}

func (u *ui) body(gtx C) D {
	locked := func(w layout.Widget) layout.Widget { // settings can't change while protection is on
		return func(gtx C) D {
			if u.running || u.busy {
				gtx = gtx.Disabled()
			}
			return w(gtx)
		}
	}
	sections := []layout.Widget{locked(u.stepOBS), locked(u.stepMedia), locked(u.stepStrict), locked(u.stepAdvanced), u.clipList}
	return material.List(u.th, &u.list).Layout(gtx, len(sections), func(gtx C, i int) D {
		return layout.Inset{Bottom: 16, Left: 24, Right: 24}.Layout(gtx, func(gtx C) D {
			return box(gtx, cardColor, 16, sections[i])
		})
	})
}

func (u *ui) stepOBS(gtx C) D {
	if u.check.Clicked(gtx) {
		u.trySave()
		u.checkOBS()
	}
	missing := u.src.Missing
	state, c := "OBS is ready.", okColor
	rows := []layout.Widget{u.bold(15, textColor, "1. Open OBS")}
	var help []layout.Widget
	switch {
	case !u.checked:
		state, c = "Looking for OBS…", dimColor
	case u.obsErr != nil:
		state, c = "Can't find OBS yet.", warnColor
		help = append(help,
			u.text(14, textColor, "1. Open OBS on this computer."),
			u.text(14, textColor, "2. In OBS, click Tools, then WebSocket Server Settings."),
			u.text(14, textColor, "3. Tick Enable WebSocket server and click OK."))
	case len(missing) > 0:
		state, c = "OBS is open, but needs an add-on.", warnColor
		help = append(help, u.text(14, textColor, "OBS needs these free add-ons. Install each one, restart OBS, then click Check again."))
		for _, p := range missing {
			b := u.plugins[p]
			if b.Clicked(gtx) {
				if err := browser.OpenURL(pluginLinks[p]); err != nil {
					u.fail(fmt.Errorf("Couldn't open your browser. Go to %s", pluginLinks[p]))
				}
			}
			help = append(help, u.button(b, "Get "+p, lineColor))
		}
	}
	rows = append(rows, u.bold(14, c, state))
	rows = append(rows, help...)
	return column(gtx, append(rows, u.button(&u.check, "Check again", lineColor))...)
}

func (u *ui) stepMedia(gtx C) D {
	if u.platform.Update(gtx) {
		u.fillLink()
	}
	ready := u.checked && u.obsErr == nil && len(u.src.Missing) == 0
	submit := u.setup.Clicked(gtx)
	for {
		ev, ok := u.url.Update(gtx)
		if !ok {
			break
		}
		switch ev.(type) {
		case widget.SubmitEvent:
			submit = true
		case widget.ChangeEvent: // pick the platform the link belongs to
			for _, p := range platforms {
				if strings.Contains(strings.ToLower(u.url.Text()), strings.ToLower(p)+".") {
					u.platform.Value = p
				}
			}
		}
	}
	if submit && ready {
		u.setUp()
	}

	rows := []layout.Widget{
		u.bold(15, textColor, "2. Add your media share"),
		u.text(13, dimColor, "Shikigami sets up OBS for you. Copy the overlay link from your Trakteer, Saweria or Tako dashboard: the same link you would put in an OBS browser source. It is secret, so it shows as dots. Shikigami remembers the last link for each platform. More than one link? Add them one at a time."),
	}
	for i := range u.s.Feeds {
		rows = append(rows, func(gtx C) D { return u.feedRow(gtx, i) })
	}
	rows = append(rows,
		func(gtx C) D {
			var kids []layout.FlexChild
			for _, p := range platforms {
				kids = append(kids, layout.Rigid(u.radio(&u.platform, p, p)),
					layout.Rigid(layout.Spacer{Width: 12}.Layout))
			}
			return layout.Flex{}.Layout(gtx, kids...)
		},
		u.field("Overlay link", &u.url, "https://…"),
		func(gtx C) D {
			return u.scenePick.layout(gtx, u, "Scene your viewers see", &u.scene, u.src.Scenes, "", func() {})
		},
		func(gtx C) D {
			if !ready {
				gtx = gtx.Disabled()
			}
			return u.button(&u.setup, "Set it up for me", accentColor)(gtx)
		})
	return column(gtx, rows...)
}

func (u *ui) feedRow(gtx C, i int) D {
	f, w := u.s.Feeds[i], u.feeds[i]
	if w.remove.Clicked(gtx) {
		w.asking = true
	}
	if w.no.Clicked(gtx) {
		w.asking = false
	}
	if w.yes.Clicked(gtx) {
		w.asking = false
		u.removeFeed(f.Name)
	}
	return box(gtx, bgColor, 12, func(gtx C) D {
		rows := []layout.Widget{func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Flexed(1, u.text(14, textColor, fmt.Sprintf("%s in scene “%s”", f.Name, f.Scene))),
				layout.Rigid(func(gtx C) D {
					if w.asking {
						return D{}
					}
					return u.button(&w.remove, "Remove", lineColor)(gtx)
				}))
		}}
		if gone(u.src, f) {
			rows = append(rows, u.bold(13, warnColor, "Missing in OBS. Remove it here, then set it up again."))
		}
		if w.asking {
			rows = append(rows,
				u.text(13, warnColor, fmt.Sprintf("Remove %s? Its clips will stop showing on your stream. If you made its OBS sources yourself, delete them in OBS too.", f.Name)),
				func(gtx C) D {
					return layout.Flex{}.Layout(gtx, layout.Rigid(u.button(&w.yes, "Yes, remove it", badColor)),
						layout.Rigid(layout.Spacer{Width: 8}.Layout), layout.Rigid(u.button(&w.no, "Keep it", lineColor)))
				})
		}
		return column(gtx, rows...)
	})
}

func (u *ui) stepStrict(gtx C) D {
	if u.sens.Update(gtx) {
		u.trySave()
	}
	return column(gtx, u.bold(15, textColor, "3. How strict should it be?"),
		u.radio(&u.sens, "0.75", "Relaxed: fewest mistakes, may miss more"),
		u.radio(&u.sens, "0.6", "Balanced: best for most streamers"),
		u.radio(&u.sens, "0.45", "Strict: catches more, may blur safe clips"))
}

func (u *ui) stepAdvanced(gtx C) D {
	if u.advanced.Clicked(gtx) {
		u.showAdvanced = !u.showAdvanced
	}
	if !u.showAdvanced {
		return column(gtx, u.button(&u.advanced, "Show advanced settings", lineColor))
	}
	for _, e := range []*widget.Editor{&u.host, &u.port, &u.password} {
		for {
			ev, ok := e.Update(gtx)
			if !ok {
				break
			}
			if _, ok := ev.(widget.ChangeEvent); ok {
				u.trySave()
			}
		}
	}
	if u.addFeed.Clicked(gtx) {
		name := platforms[0]
		for _, p := range slices.Backward(platforms) {
			if !slices.ContainsFunc(u.s.Feeds, func(f FeedConfig) bool { return f.Name == p }) {
				name = p
			}
		}
		u.s.Feeds = append(u.s.Feeds, FeedConfig{Name: name, Scene: u.scene})
		u.feeds = append(u.feeds, new(feedUI))
		u.trySave()
	}
	rows := []layout.Widget{
		u.button(&u.advanced, "Hide advanced settings", lineColor),
		u.text(13, dimColor, "You only need these if OBS runs on another computer or you made the OBS sources yourself."),
		u.field("OBS computer", &u.host, ""),
		u.field("Port", &u.port, ""),
		u.field("Password", &u.password, ""),
		u.text(13, dimColor, "“Unchecked source” stays out of your live scene. “Viewer copy” is its Source Clone in your live scene, with a Dynamic Delay filter."),
	}
	for i := range u.s.Feeds {
		f, w := &u.s.Feeds[i], u.feeds[i]
		rows = append(rows, func(gtx C) D {
			return box(gtx, bgColor, 12, func(gtx C) D {
				pick := func(n int, label string, v *string, list []string, blank string) layout.Widget {
					return func(gtx C) D { return w.picks[n].layout(gtx, u, label, v, list, blank, u.trySave) }
				}
				return column(gtx,
					pick(0, "Platform", &f.Name, platforms, ""),
					pick(1, "Scene viewers see", &f.Scene, u.src.Scenes, ""),
					pick(2, "Unchecked source", &f.RawSource, u.src.Inputs, ""),
					pick(3, "Viewer copy", &f.DelayedSource, u.src.Inputs, ""),
					pick(4, "Extra “Blocked” card", &f.BlockedCard, u.src.Inputs, "None"))
			})
		})
	}
	return column(gtx, append(rows, u.button(&u.addFeed, "+ Add by hand", lineColor))...)
}

func (u *ui) clipList(gtx C) D {
	rows := []layout.Widget{
		u.bold(15, textColor, "Blurred clips"),
		u.text(13, dimColor, "Viewers see these clips heavily blurred and without sound. Blurred by mistake? Click “Show this clip”. Point at a picture to see it clearly."),
	}
	if len(u.clips) == 0 {
		rows = append(rows, u.text(13, dimColor, "Nothing yet. Clips appear here when Shikigami blurs them."))
	}
	cols := max(1, gtx.Constraints.Max.X/gtx.Dp(230))
	for start := 0; start < len(u.clips); start += cols {
		rows = append(rows, func(gtx C) D {
			var kids []layout.FlexChild
			for i := start; i < start+cols; i++ {
				kids = append(kids, layout.Flexed(1, func(gtx C) D {
					if i >= len(u.clips) {
						return D{Size: image.Pt(gtx.Constraints.Min.X, 0)}
					}
					return layout.Inset{Right: 10}.Layout(gtx, func(gtx C) D { return u.clipCard(gtx, u.clips[i]) })
				}))
			}
			return layout.Flex{}.Layout(gtx, kids...)
		})
	}
	return column(gtx, rows...)
}

func (u *ui) clipCard(gtx C, c *clipUI) D {
	if c.show.Clicked(gtx) {
		u.do(func() (func(), error) {
			if err := u.app.Restore(c.Feed); err != nil {
				return nil, err
			}
			return func() { c.shown = true }, nil
		})
	}
	var labels []string
	for _, l := range slices.Sorted(maps.Keys(c.Labels)) {
		labels = append(labels, fmt.Sprintf("%s %.0f%%", l, c.Labels[l]*100))
	}
	return box(gtx, bgColor, 10, func(gtx C) D {
		return column(gtx,
			func(gtx C) D {
				gtx.Constraints = layout.Exact(image.Pt(gtx.Constraints.Max.X, gtx.Constraints.Max.X*9/16))
				return c.pic.Layout(gtx, func(gtx C) D {
					if c.pic.Hovered() {
						return widget.Image{Src: c.sharp, Fit: widget.Contain, Position: layout.Center}.Layout(gtx)
					}
					return widget.Image{Src: c.blurred, Fit: widget.Fill}.Layout(gtx)
				})
			},
			u.bold(13, textColor, c.Feed+" · "+c.Time),
			u.text(12, dimColor, strings.Join(labels, ", ")),
			func(gtx C) D {
				label := "Show this clip"
				if c.shown {
					label = "Shown"
				}
				if c.shown || u.busy {
					gtx = gtx.Disabled()
				}
				return u.button(&c.show, label, lineColor)(gtx)
			})
	})
}

// picker is a dropdown that opens in place. Gio has none built in.
type picker struct {
	btn  widget.Clickable
	open bool
	opts []widget.Clickable
}

func (p *picker) layout(gtx C, u *ui, label string, value *string, list []string, blank string, changed func()) D {
	if p.btn.Clicked(gtx) {
		p.open = !p.open
	}
	if blank != "" {
		list = append([]string{""}, list...)
	}
	if len(p.opts) < len(list) {
		p.opts = make([]widget.Clickable, len(list))
	}
	for i, v := range list {
		if p.opts[i].Clicked(gtx) {
			*value, p.open = v, false
			changed()
		}
	}
	name := func(v string) string {
		switch {
		case v != "":
			return v
		case blank != "":
			return blank
		}
		return "Click to pick"
	}
	current := name(*value)
	if *value != "" || blank != "" {
		current += " (change)"
	}
	rows := []layout.Widget{u.text(12, dimColor, label), u.button(&p.btn, current, lineColor)}
	if p.open {
		for i, v := range list {
			c := bgColor
			if v == *value {
				c = accentColor
			}
			rows = append(rows, func(gtx C) D {
				return layout.Inset{Left: 16}.Layout(gtx, u.button(&p.opts[i], name(v), c))
			})
		}
	}
	return column(gtx, rows...)
}

func (u *ui) text(size unit.Sp, c color.NRGBA, s string) layout.Widget {
	l := material.Label(u.th, size, s)
	l.Color = c
	return l.Layout
}

func (u *ui) bold(size unit.Sp, c color.NRGBA, s string) layout.Widget {
	l := material.Label(u.th, size, s)
	l.Color, l.Font.Weight = c, font.Bold
	return l.Layout
}

func (u *ui) button(b *widget.Clickable, label string, c color.NRGBA) layout.Widget {
	s := material.Button(u.th, b, label)
	s.Background, s.Color, s.CornerRadius = c, textColor, 6
	return func(gtx C) D {
		gtx.Constraints.Min.X = 0 // as wide as its label
		return s.Layout(gtx)
	}
}

func (u *ui) radio(e *widget.Enum, key, label string) layout.Widget {
	return func(gtx C) D {
		r := material.RadioButton(u.th, e, key, label)
		if !gtx.Enabled() { // Gio dims the accent colour until it vanishes on this background
			r.IconColor = textColor
		}
		return r.Layout(gtx)
	}
}

func (u *ui) field(label string, e *widget.Editor, hint string) layout.Widget {
	return func(gtx C) D {
		return column(gtx, u.text(12, dimColor, label), func(gtx C) D {
			c := lineColor
			if gtx.Focused(e) {
				c = accentColor
			}
			return widget.Border{Color: c, CornerRadius: 6, Width: 1}.Layout(gtx, func(gtx C) D {
				return layout.UniformInset(9).Layout(gtx, material.Editor(u.th, e, hint).Layout)
			})
		})
	}
}

func (u *ui) banner(gtx C, c color.NRGBA, msg string) D {
	return box(gtx, c, 12, u.text(14, rgb(0xffffff), msg))
}

// box draws w on a rounded, full-width background.
func box(gtx C, c color.NRGBA, pad unit.Dp, w layout.Widget) D {
	gtx.Constraints.Min.X = gtx.Constraints.Max.X
	return layout.Background{}.Layout(gtx, func(gtx C) D {
		defer clip.UniformRRect(image.Rectangle{Max: gtx.Constraints.Min}, gtx.Dp(8)).Push(gtx.Ops).Pop()
		paint.Fill(gtx.Ops, c)
		return D{Size: gtx.Constraints.Min}
	}, func(gtx C) D { return layout.UniformInset(pad).Layout(gtx, w) })
}

// column stacks widgets with a small gap.
func column(gtx C, ws ...layout.Widget) D {
	kids := make([]layout.FlexChild, len(ws))
	for i, w := range ws {
		kids[i] = layout.Rigid(func(gtx C) D {
			if i > 0 {
				return layout.Inset{Top: 8}.Layout(gtx, w)
			}
			return w(gtx)
		})
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

func rgb(c uint32) color.NRGBA {
	return color.NRGBA{R: uint8(c >> 16), G: uint8(c >> 8), B: uint8(c), A: 255}
}
