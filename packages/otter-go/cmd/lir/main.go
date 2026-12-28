// Command lir serves /api/v1/lir, the Local Internet Registry API, on
// the database otter-go uses.
//
// It only verifies credentials: sign-in, refresh and logout stay in
// otter-go. It never runs migrations (cmd/otter-go-migrate) or talks to
// ARIN (cmd/lir-worker).
//
// Configuration:
//
//	DCIM_POSTGRES_DSN_RAW    same database otter-go uses; db/roles/lir-role.sql
//	                         creates a restricted role for it
//	LIR_ADDR                 bind address (default :8000)
//	DCIM_OIDC_ISSUER         same value as otter-go; used only to check
//	                         OTTER_CONSOLE_UPSTREAM_ISSUER in console modes
//
// internal/authwire lists the authentication variables. The console tool
// id defaults to "lir".
package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgxpool"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/authwire"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
	"github.com/usg-dcim/packages/otter-go/internal/lir"
	"github.com/usg-dcim/packages/shared-go/env"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	pgDSN := env.String("DCIM_POSTGRES_DSN_RAW", "postgres://dcim:dcim@postgres:5432/dcim")
	addr := env.String("LIR_ADDR", ":8000")

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	handler, closeDB, err := newService(ctx, log, pgDSN)
	if err != nil {
		os.Exit(1) // newService logged why
	}
	defer closeDB()
	srv := newServer(addr, handler)

	go func() {
		log.Info("lir_listen", "addr", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("listen_failed", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	log.Info("shutdown_initiated")
	shCtx, shCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shCancel()
	if err := srv.Shutdown(shCtx); err != nil {
		log.Error("shutdown_error", "err", err)
	}
}

const (
	requestTimeout = 30 * time.Second // as in otter-go
	maxBodyBytes   = 1 << 20          // as in wren's nginx
)

// newServer bounds how long a client can hold a connection.
//
// ReadTimeout must stay above requestTimeout plus ReadHeaderTimeout:
// when it passes, net/http also cancels a request that is still being
// handled.
func newServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       40 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// newService opens the database pools and returns the API handler. The
// caller closes the pools with the returned function.
func newService(ctx context.Context, log *slog.Logger, dsn string) (http.Handler, func(), error) {
	pgCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(pgCtx, dsn)
	if err != nil {
		log.Error("pg_connect_failed", "err", err)
		return nil, nil, err
	}
	probe, err := newProbePool(pgCtx, dsn)
	if err != nil {
		pool.Close()
		log.Error("pg_connect_failed", "err", err)
		return nil, nil, err
	}
	closeDB := func() { probe.Close(); pool.Close() }
	q := dbq.New(pool)
	authMW, err := buildAuth(log, q)
	if err != nil {
		closeDB()
		return nil, nil, err // buildAuth logged why
	}
	return newRouter(probe.Ping, authMW, &lir.Handler{Q: q, Audit: q}), closeDB, nil
}

// newProbePool returns a one-connection pool for /readyz. Return and
// retry calls wait for the row cmd/lir-worker locks during an ARIN call
// and can hold every request connection. /readyz must not wait behind
// them: that would take a pod out of service while the database is fine.
func newProbePool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns, cfg.MinConns, cfg.MinIdleConns = 1, 0, 0
	return pgxpool.NewWithConfig(ctx, cfg)
}

// buildAuth returns the authentication middleware, set up as in
// cmd/otter-go but for this tool's own console audience.
func buildAuth(log *slog.Logger, q authwire.Store) (func(http.Handler) http.Handler, error) {
	issuer := env.String("DCIM_OIDC_ISSUER", "")
	authn, err := authwire.Build(log, q, authwire.Options{
		DefaultToolID: "lir",
		OIDCIssuer:    issuer,
	})
	if err != nil {
		return nil, err
	}
	// Not an error: an install with only console sign-in has no value to set.
	if authn.Mode != auth.ModeStandalone && strings.Trim(issuer, " /") == "" {
		log.Warn("console_issuer_unchecked", "msg",
			"DCIM_OIDC_ISSUER is empty, so OTTER_CONSOLE_UPSTREAM_ISSUER is not checked against it; "+
				"if otter-go has DCIM_OIDC_ISSUER set, set the same value here")
	}
	return authn.Middleware, nil
}

// newRouter mirrors cmd/otter-go: same middleware in the same order,
// same timeout and same health endpoints. The body limit is extra.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-3 (Access Enforcement) — every /api/v1 route is behind authMW; lir.Handler checks the capability on every route, and organization scope on requests and allocations; pools are registry-wide
// - NIST 800-53: CM-7 (Least Functionality) — serves the LIR API and health checks only
func newRouter(ping func(context.Context) error, authMW func(http.Handler) http.Handler, h *lir.Handler) chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(requestTimeout))

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Get("/readyz", func(w http.ResponseWriter, req *http.Request) {
		pingCtx, cancel := context.WithTimeout(req.Context(), 2*time.Second)
		defer cancel()
		if err := ping(pingCtx); err != nil {
			httpx.Error(w, http.StatusServiceUnavailable, "db unavailable")
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(authMW)
		r.Use(limitBody)
		h.Mount(r)
	})
	return r
}

// limitBody reads the body before the handler runs and answers 413 when
// it is over maxBodyBytes. The handlers cannot: they report every body
// error as a 400. It runs after authentication, so only signed-in
// callers get a body buffered.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: SC-5 (Denial-of-Service Protection) — request bodies limited to 1 MiB
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge):
			httpx.Error(w, http.StatusRequestEntityTooLarge, "request body is larger than 1 MiB")
			return
		case err != nil:
			httpx.Error(w, http.StatusBadRequest, "bad request body")
			return
		}
		// ContentLength stays as sent: handlers use it to tell whether
		// an optional body is there.
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	})
}
