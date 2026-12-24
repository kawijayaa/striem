// Command striem-desktop shows the investigation workspace in a window.
package main

import (
	_ "embed"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing/fstest"

	// Queries name time zones, and not every desktop has the data installed.
	_ "time/tzdata"

	"github.com/kawijayaa/striem/internal/api"
	"github.com/kawijayaa/striem/internal/worker"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

// appID names the application to the desktop, as do the files in linux/.
const appID = "io.github.kawijayaa.Striem"

// version is set by release builds with -ldflags "-X main.version=...".
var version = "dev"

//go:embed icon.png
var icon []byte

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
	api.Version = version
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	// If the application is open already, newApp gives it these arguments and
	// ends this process. That comes before anything only one may hold.
	d := &desktop{}
	var app *application.App
	var window *application.WebviewWindow
	ready := make(chan struct{})
	app = newApp(func(next http.Handler) http.Handler {
		// The workspace exists by the time the window asks for anything.
		handler := sync.OnceValue(func() http.Handler { return d.Handler()(next) })
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler().ServeHTTP(w, r) })
	}, logger, &application.SingleInstanceOptions{
		UniqueID: appID,
		OnSecondInstanceLaunch: func(second application.SecondInstanceData) {
			<-ready
			if paths := argumentPaths(second); len(paths) > 0 {
				receive(app, window, d, paths)
			}
			window.UnMinimise()
			window.Focus()
		},
	})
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
	saved, err := openLibrary(filepath.Join(config, "striem-desktop", "workspaces.json"))
	if err != nil {
		return err
	}
	d.workspace, d.library = w, saved
	if err := d.Add(paths); err != nil {
		return err
	}
	window = newWindow(app, d, "")
	close(ready)
	return app.Run()
}

// newApp serves handler to the window over Wails' own URL scheme, so
// nothing listens on the network. If single is set and the application runs
// already, it hands over to that and ends the process.
func newApp(handler application.Middleware, logger *slog.Logger, single *application.SingleInstanceOptions) *application.App {
	return application.New(application.Options{
		Name:        "Striem",
		Description: "Query log files with KQL",
		Logger:      logger,
		LogLevel:    slog.LevelWarn,
		Assets:      application.AssetOptions{Handler: application.BundledAssetFileServer(fstest.MapFS{}), Middleware: handler, DisableLogging: true},
		Linux:       application.LinuxOptions{ApplicationID: appID},
		Icon:        icon,

		SingleInstance: single,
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
	d.save = func(name string) (string, error) {
		return app.Dialog.SaveFile().SetFilename(name).SetButtonText("Export").CanCreateDirectories(true).AttachToWindow(window).PromptForSingleSelection()
	}
	window.OnWindowEvent(events.Common.WindowFilesDropped, func(event *application.WindowEvent) {
		receive(app, window, d, event.Context().DroppedFiles())
	})
	return window
}

// receive offers to open files given to a window that is already showing.
func receive(app *application.App, window *application.WebviewWindow, d *desktop, paths []string) {
	if err := d.Add(paths); err != nil {
		app.Dialog.Error().SetTitle("Striem").SetMessage(err.Error()).AttachToWindow(window).Show()
	}
	d.arrived()
}

// argumentPaths are the files another start of the application was given.
func argumentPaths(second application.SecondInstanceData) []string {
	var paths []string
	for i, path := range second.Args {
		if i == 0 {
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(second.WorkingDir, path)
		}
		paths = append(paths, path)
	}
	return paths
}
