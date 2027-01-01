//go:build js && wasm && trypage

// Command trypage is lode-server for one web page: the real internal/api
// handler over the real internal/store, compiled to WebAssembly, with a
// PGlite database in the same Web Worker. web/trypage builds the page.
//
// Nothing shipped builds it: it needs the "trypage" build tag as well as
// js/wasm, and internal/disttest fails when a shipped executable imports it.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"syscall/js"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// options is what the worker passes to trypageStart.
type options struct {
	// Origin is the page's stand-in for LODE_PUBLIC_URL. No request leaves
	// the page: the bridge hands every request for it to this handler.
	Origin        string    `json:"origin"`
	IntakeProject string    `json:"intake_project"`
	Personas      []persona `json:"personas"`
	Background    bool      `json:"background"`
}

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	js.Global().Set("trypageStart", js.FuncOf(func(_ js.Value, args []js.Value) any {
		raw := args[0].String()
		return promise(func() (any, error) { return start(raw) })
	}))
	select {}
}

// start boots the server and returns the JS request function.
func start(raw string) (any, error) {
	var opts options
	if err := json.Unmarshal([]byte(raw), &opts); err != nil {
		return nil, fmt.Errorf("options: %w", err)
	}

	iss, err := newIssuer(opts.Personas, opts.Origin)
	if err != nil {
		return nil, err
	}
	// The server's own outbound calls: OIDC discovery, keys and the code
	// exchange reach the in-page issuer; every other host is refused.
	http.DefaultTransport = iss

	// The credentials are placeholders; pageConn answers the login itself.
	pgcfg, err := pgx.ParseConfig("postgres://postgres:page@page/postgres?sslmode=disable&default_query_exec_mode=cache_describe")
	if err != nil {
		return nil, err
	}
	backend := newBackend(js.Global().Get("trypageDB"))
	pgcfg.DialFunc = backend.dial
	pgcfg.LookupFunc = func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil }

	st, err := store.Open(stdlib.RegisterConnConfig(pgcfg))
	if err != nil {
		return nil, err
	}
	cfg := api.Config{
		Metrics:              prometheus.NewRegistry(),
		InstanceEnv:          "dev",
		PublicURL:            opts.Origin,
		OIDCIssuer:           issuerURL,
		OIDCClientID:         issuerClientID,
		SessionSecret:        randomHex(32),
		IntakeProject:        opts.IntakeProject,
		DisableSkillMatching: true,
	}
	if opts.Background {
		cfg.BackgroundCtx = context.Background()
	}
	handler, _, err := api.NewServer(st, cfg)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle(issuerHost+"/", iss.handler())
	mux.Handle("/", handler)
	return serveFunc(mux), nil
}
