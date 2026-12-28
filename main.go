// Shikigami (a guardian spirit): blurs media share overlays (Trakteer, Saweria, Tako) in OBS when a
// clip shows porn or hentai. Viewers see a delayed copy of each overlay; we screenshot the
// undelayed "raw" source and blur the delayed copy before a flagged frame airs.
package main

import (
	"log"
	"os"
	"os/signal"
	"syscall"

	"gioui.org/app"
	"gioui.org/op"
)

func main() {
	go func() {
		w := new(app.Window)
		w.Option(app.Title("Shikigami"), app.Size(980, 760), app.MinSize(420, 400))
		a := NewApp()
		// Clean up on Ctrl+C too, so no overlay stays blurred in OBS.
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		go func() { <-sig; a.Stop(); os.Exit(0) }()

		u := newUI(a, w.Invalidate)
		u.checkOBS()
		var ops op.Ops
		for {
			switch e := w.Event().(type) {
			case app.DestroyEvent:
				a.Stop()
				if e.Err != nil {
					log.Fatal(e.Err)
				}
				os.Exit(0)
			case app.FrameEvent:
				gtx := app.NewContext(&ops, e)
				u.layout(gtx)
				e.Frame(gtx.Ops)
			}
		}
	}()
	app.Main()
}
