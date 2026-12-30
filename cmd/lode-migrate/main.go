package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/sunstoneinstitute/worklode/internal/buildinfo"
	"github.com/sunstoneinstitute/worklode/internal/migrateapp"
	"github.com/sunstoneinstitute/worklode/internal/restorecheck"
)

func main() { os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr)) }

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("lode-migrate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dsn := fs.String("dsn", os.Getenv("LODE_DSN"), "Postgres DSN (postgres://...); defaults to $LODE_DSN")
	path := fs.String("migrations-path", "", "path to the directory containing *.up.sql/*.down.sql migration files")
	syncPrices := fs.String("sync-prices", "", "instead of migrating, file rates for models missing from model_prices, read from this LiteLLM price-list URL (\"default\" for upstream)")
	restoreCheck := fs.String("restore-check", "", "instead of migrating, restore the newest backup of this CNPG cluster into a temporary cluster and compare it with the live database (docs/backups.md)")
	restoreCleanup := fs.String("restore-check-cleanup", "", "instead of migrating, delete the temporary cluster a killed restore check of this CNPG cluster left behind")
	version := fs.Bool("version", false, "print version")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *version {
		fmt.Fprintln(stdout, buildinfo.Version)
		return 0
	}
	if *syncPrices != "" {
		url := *syncPrices
		if url == "default" {
			url = migrateapp.DefaultPricesURL
		}
		if err := migrateapp.SyncPrices(ctx, *dsn, url, stdout); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if *restoreCheck != "" || *restoreCleanup != "" {
		// Kubernetes stops a pod with SIGTERM; the temporary cluster is removed
		// in the grace period that follows.
		ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, os.Interrupt)
		defer stop()
		var err error
		if *restoreCleanup != "" {
			err = restorecheck.Cleanup(ctx, restorecheck.Config{Cluster: *restoreCleanup}, stdout)
		} else {
			err = restorecheck.Run(ctx, restorecheck.Config{Cluster: *restoreCheck, DSN: *dsn}, stdout)
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if *path == "" {
		fmt.Fprintln(stderr, `required flag(s) "migrations-path" not set`)
		return 1
	}
	if err := migrateapp.Run(ctx, *dsn, *path, stdout); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
