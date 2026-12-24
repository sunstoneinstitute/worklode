// Command lode-eventbus is the local event bus (WL-REQ-1922): it shares one
// event stream per OS user and server among local clients. It takes no
// arguments; a client starts it.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/buildinfo"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/localbus"
)

const (
	defaultWindow = 24 * time.Hour
	idleTimeout   = 5 * time.Minute
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(buildinfo.Version)
		return
	}
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "lode-eventbus takes no arguments")
		return 2
	}
	window := defaultWindow
	if v := os.Getenv("LODE_EVENTBUS_WINDOW"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			fmt.Fprintf(stderr, "LODE_EVENTBUS_WINDOW=%q: want a positive duration such as 24h\n", v)
			return 2
		}
		window = d
	}
	cfg, err := cli.LoadConfig()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if cfg.ServerURL == "" || cfg.Token == "" {
		fmt.Fprintln(stderr, "lode-eventbus: no server or token configured; run lode login")
		return 1
	}
	sock, err := cli.EventBusSocket(cfg.ServerURL)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err = localbus.Run(ctx, localbus.Config{
		Client:  cli.NewClient(cfg),
		Socket:  sock,
		Window:  window,
		Idle:    idleTimeout,
		Release: buildinfo.Version,
		Log:     slog.New(slog.NewTextHandler(stderr, nil)),
	})
	if err != nil && !errors.Is(err, localbus.ErrLocked) {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
