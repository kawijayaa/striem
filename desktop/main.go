// Command striem-desktop shows the investigation workspace in a window.
package main

import (
	"fmt"
	"log/slog"
	"os"

	// Queries name time zones, and not every desktop has the data installed.
	_ "time/tzdata"

	"github.com/kawijayaa/striem/internal/worker"
	"github.com/wailsapp/wails/v3/pkg/application"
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
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "striem-desktop:", err)
		os.Exit(1)
	}
}

func run() error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	dataDir, err := defaultDataDir()
	if err != nil {
		return err
	}
	w, err := openSample(dataDir, logger)
	if err != nil {
		return err
	}
	defer w.Close()
	app := newApp(w.Handler(), logger)
	app.Window.NewWithOptions(windowOptions())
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
		Assets:      application.AssetOptions{Middleware: handler, DisableLogging: true},
		Linux:       application.LinuxOptions{ApplicationID: "io.github.kawijayaa.Striem"},
	})
}

func windowOptions() application.WebviewWindowOptions {
	return application.WebviewWindowOptions{
		Name: "main", Title: "Striem",
		Width: 1440, Height: 900, MinWidth: 800, MinHeight: 500,
	}
}
