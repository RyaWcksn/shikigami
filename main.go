// Shikigami (a guardian spirit): blurs media share overlays (Trakteer, Saweria, Tako) in OBS when a
// clip shows porn or hentai. Viewers see a delayed copy of each overlay; we screenshot the
// undelayed "raw" source and blur the delayed copy before a flagged frame airs.
package main

import (
	"embed"
	"log"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	app := NewApp()
	err := wails.Run(&options.App{
		Title:       "Shikigami",
		Width:       980,
		Height:      760,
		AssetServer: &assetserver.Options{Assets: assets},
		OnStartup:   app.startup,
		OnShutdown:  app.shutdown,
		Bind:        []any{app},
	})
	if err != nil {
		log.Fatal(err)
	}
}
