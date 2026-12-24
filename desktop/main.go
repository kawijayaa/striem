// Command striem-desktop shows the investigation workspace in a window.
package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing/fstest"

	// Queries name time zones, and not every desktop has the data installed.
	_ "time/tzdata"

	"github.com/kawijayaa/striem/internal/worker"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

func main() {
	// The query workers are this executable; they must never start the GUI.
	if len(os.Args) == 2 && os.Args[1] == "worker" {
		if err := worker.Serve(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "striem-desktop:", err)
		os.Exit(1)
	}
}

// run shows the window, offering to open the files named by paths.
func run(paths []string) error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	dataDir, err := defaultDataDir()
	if err != nil {
		return err
	}
	w, err := newWorkspace(dataDir, logger)
	if err != nil {
		return err
	}
	defer w.Close()
	config, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	recent, err := openRecent(filepath.Join(config, "striem-desktop", "recent.json"))
	if err != nil {
		return err
	}
	d := &desktop{workspace: w, recent: recent}
	if err := d.Add(paths); err != nil {
		return err
	}
	app := newApp(d.Handler(), logger)
	newWindow(app, d, "")
	return app.Run()
}

// newApp serves handler to the window over Wails' own URL scheme, so
// nothing listens on the network.
func newApp(handler application.Middleware, logger *slog.Logger) *application.App {
	return application.New(application.Options{
		Name:        "Striem",
		Description: "Query log files with KQL",
		Logger:      logger,
		LogLevel:    slog.LevelWarn,
		Assets:      application.AssetOptions{Handler: application.BundledAssetFileServer(fstest.MapFS{}), Middleware: handler, DisableLogging: true},
		Linux:       application.LinuxOptions{ApplicationID: "io.github.kawijayaa.Striem"},
	})
}

// newWindow shows the window and connects it to d. js runs in the page.
func newWindow(app *application.App, d *desktop, js string) *application.WebviewWindow {
	window := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name: "main", Title: "Striem", JS: js,
		Width: 1440, Height: 900, MinWidth: 800, MinHeight: 500,
		EnableFileDrop: true,
	})
	d.arrived = func() { window.ExecJS(`window.dispatchEvent(new Event("striem:files"))`) }
	d.pick = func() ([]string, error) {
		return app.Dialog.OpenFile().SetTitle("Open log files").CanChooseFiles(true).AttachToWindow(window).PromptForMultipleSelection()
	}
	window.OnWindowEvent(events.Common.WindowFilesDropped, func(event *application.WindowEvent) {
		if err := d.Add(event.Context().DroppedFiles()); err != nil {
			app.Dialog.Error().SetTitle("Striem").SetMessage(err.Error()).AttachToWindow(window).Show()
		}
		d.arrived()
	})
	return window
}
