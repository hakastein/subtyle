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
		// Best-effort: stderr capture is degraded but the app can still run.
		// Surface a popup because stderr/crash.log writes may also be failing
		// (same dataDir), and on a Windows GUI build there is no visible stderr.
		crashlog.WriteFatal("RedirectStderr", err, nil)
		crashlog.ShowFatalMessage(
			"Subtitle Editor: diagnostics degraded",
			"Could not redirect stderr to a log file.\nThe app will continue, but runtime fatals may not be captured.\n\nReason: "+err.Error(),
		)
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
		// osExit skips deferred funcs — we already wrote the dump and showed the popup.
		osExit(1)
	}
}
