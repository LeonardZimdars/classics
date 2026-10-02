// classics — a book club working through Penguin's 100 must-read classics.
//
// Each member builds a personal ranking of the hundred by pairwise comparison;
// those rankings aggregate into the club's own canon. Notes on a book stay
// sealed until the last member finishes it, and marginal notes surface only as
// each reader reaches the point they were written at, so nothing here can spoil
// a book for somebody who is behind.
package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	// The runtime image has no /usr/share/zoneinfo, so the database must
	// travel inside the binary or LoadLocation fails for every name but UTC.
	_ "time/tzdata"
)

//go:embed schema.sql
var schemaSQL string

//go:embed books.json
var booksJSON []byte

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	var (
		addr    = env("CLASSICS_ADDR", ":8082")
		dbPath  = env("CLASSICS_DB", "classics.db")
		secret  = os.Getenv("CLASSICS_SECRET")
		invite  = os.Getenv("CLASSICS_INVITE")
		tz      = env("CLASSICS_TZ", "Europe/Berlin")
		secure  = env("CLASSICS_SECURE_COOKIES", "1") != "0"
		sendCSP = env("CLASSICS_CSP", "1") != "0"
	)

	// Refuse to boot rather than start up insecure. A missing secret would
	// otherwise mean cookies signed with an empty key, which anybody can forge
	// — and forging a cookie here means reading other people's sealed notes.
	if secret == "" {
		return errors.New("CLASSICS_SECRET is required (openssl rand -hex 32)")
	}
	// Without this the sign-up page is open to the internet, and anybody who
	// found the URL could create an account. That is worse here than the usual
	// nuisance: the vault opens only when EVERY member is done with a book, so
	// one stranger who never reads anything would block every discussion the
	// club ever has again.
	if invite == "" {
		return errors.New("CLASSICS_INVITE is required (the code your friends type to join)")
	}

	loc, err := time.LoadLocation(tz)
	if err != nil {
		return fmt.Errorf("CLASSICS_TZ %q: %w", tz, err)
	}

	ctx := context.Background()
	store, err := Open(ctx, dbPath, schemaSQL, booksJSON)
	if err != nil {
		return err
	}
	defer store.Close()

	srv, err := NewServer(store, NewAuth(secret, invite, secure), log, loc, sendCSP)
	if err != nil {
		return err
	}

	httpSrv := &http.Server{
		Addr:    addr,
		Handler: srv,
		// Generous relative to a typical API: the note editor posts long
		// prose, and somebody typing up their verdict on Middlemarch should
		// not lose it to a timeout.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	shutdownCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", addr, "db", dbPath, "tz", tz)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()

	select {
	case err := <-errc:
		return err
	case <-shutdownCtx.Done():
		log.Info("shutting down")
		graceCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return httpSrv.Shutdown(graceCtx)
	}
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// atoi64 is the one place path and form integers are parsed. Returns 0 on
// anything unparseable, which every caller treats as "not found".
func atoi64(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0
	}
	return n
}
