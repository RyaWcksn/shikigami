package main

import (
	"image"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

// Clicks through the real window code without a screen or OBS.
func TestWindowSavesStrictnessAndLocksWhileRunning(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	u := newUI(NewApp(), func() {})
	var r input.Router
	var ops op.Ops
	frame := func() {
		ops.Reset()
		u.layout(layout.Context{Ops: &ops, Now: time.Now(), Source: r.Source(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(image.Pt(980, 2000))})
		r.Frame(&ops)
	}
	click := func(label string) {
		t.Helper()
		frame()
		frame() // a radio button is clickable from its second frame
		for _, n := range r.AppendSemantics(nil) {
			if n.Desc.Label != label {
				continue
			}
			at := f32.Pt(float32(n.Desc.Bounds.Min.X+4), float32(n.Desc.Bounds.Min.Y+4))
			r.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: at},
				pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: at})
			frame()
			frame()
			return
		}
		t.Fatalf("no %q on screen", label)
	}
	const strict, relaxed = "Strict: catches more, may blur safe clips", "Relaxed: fewest mistakes, may miss more"

	click(strict)
	if got := loadSettings().Threshold; got != 0.45 {
		t.Fatalf("saved threshold %v, want 0.45", got)
	}
	click("Start protection") // no overlay yet
	if u.running || u.busy || u.toast == "" {
		t.Fatalf("started without an overlay (running %v, busy %v, message %q)", u.running, u.busy, u.toast)
	}
	u.app.onStatus("running", "")
	click(relaxed)
	if got := loadSettings().Threshold; got != 0.45 {
		t.Fatalf("settings changed to %v while protection was on", got)
	}
}
