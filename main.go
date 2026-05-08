package main

import (
	"embed"
	"os"
	"runtime/debug"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"

	"subtitles-editor/internal/crashlog"
)

//go:embed all:frontend/dist
var assets embed.FS

var osExit = os.Exit

func main() {
	dataDir := resolveDataDir()
	crashlog.Init(dataDir)
	if err := crashlog.RedirectStderr(); err != nil {
		// Non-fatal: stderr stays attached to whatever it was. We can still
		// produce a crash.log via WriteFatal.
		crashlog.WriteFatal("RedirectStderr", err, nil)
	}

	defer func() {
		if r := recover(); r != nil {
			crashlog.WriteFatal("main", r, debug.Stack())
			crashlog.ShowFatalMessage(
				"Subtitle Editor crashed",
				"The application crashed unexpectedly.\n\nDetails:\n"+crashlog.Path(),
			)
			osExit(2)
		}
	}()

	app := newAppWithDataDir(dataDir)

	err := wails.Run(&options.App{
		Title:  "Subtitle Style Editor",
		Width:  1280,
		Height: 800,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup: app.startup,
		Bind: []interface{}{
			app,
		},
	})
	if err != nil {
		crashlog.WriteFatal("wails.Run", err, nil)
		crashlog.ShowFatalMessage(
			"Subtitle Editor failed to start",
			"The UI did not start.\n\nDetails:\n"+crashlog.Path(),
		)
		osExit(1)
	}
}
