// Command otter-go is the Go port of the Python otter API. See
// packages/otter-go/README.md for status and the phased migration plan
// in docs/dev/otter-go-migration.md.
package main

import (
	"context"
	"errors"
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
	"github.com/usg-dcim/packages/otter-go/internal/admin"
	"github.com/usg-dcim/packages/otter-go/internal/alerts"
	"github.com/usg-dcim/packages/otter-go/internal/assets"
	"github.com/usg-dcim/packages/otter-go/internal/audit"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/bgp"
	"github.com/usg-dcim/packages/otter-go/internal/cables"
	"github.com/usg-dcim/packages/otter-go/internal/collectors"
	"github.com/usg-dcim/packages/otter-go/internal/dashboards"
	"github.com/usg-dcim/packages/otter-go/internal/dns"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
	"github.com/usg-dcim/packages/otter-go/internal/ingest"
	"github.com/usg-dcim/packages/otter-go/internal/ipam"
	"github.com/usg-dcim/packages/otter-go/internal/lir"
	"github.com/usg-dcim/packages/otter-go/internal/locations"
	"github.com/usg-dcim/packages/otter-go/internal/nicreg"
	"github.com/usg-dcim/packages/otter-go/internal/notifications"
	"github.com/usg-dcim/packages/otter-go/internal/organization"
	"github.com/usg-dcim/packages/otter-go/internal/power"
	"github.com/usg-dcim/packages/otter-go/internal/racks"
	"github.com/usg-dcim/packages/otter-go/internal/regions"
	"github.com/usg-dcim/packages/otter-go/internal/search"
	"github.com/usg-dcim/packages/otter-go/internal/sites"
	"github.com/usg-dcim/packages/otter-go/internal/stencils"
	"github.com/usg-dcim/packages/otter-go/internal/telemetry"
	"github.com/usg-dcim/packages/shared-go/env"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	pgDSN := env.String("DCIM_POSTGRES_DSN_RAW", "postgres://dcim:dcim@postgres:5432/dcim")
	addr := env.String("OTTER_GO_ADDR", ":8000")

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	pgCtx, pgCancel := context.WithTimeout(ctx, 30*time.Second)
	pool, err := pgxpool.New(pgCtx, pgDSN)
	pgCancel()
	if err != nil {
		log.Error("pg_connect_failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	q := dbq.New(pool)
	sh := &sites.Handler{Q: q, Audit: q}
	rh := &regions.Handler{Q: q, Audit: q}
	lh := &locations.Handler{Q: q, Audit: q}
	rkh := &racks.Handler{Q: q, Audit: q}
	ah := &assets.Handler{Q: q, Audit: q, Pool: pool}
	ch := &cables.Handler{Q: q, Audit: q}
	ih := &ipam.Handler{Q: q, Audit: q}
	lih := &lir.Handler{Q: q, Audit: q}
	ph := &power.Handler{Q: q, Audit: q}
	// Pool is wired so rotateTcpAoKeyChain wraps its insert loop in a
	// single pgx.Tx (PR #206): partial failure rolls back atomically
	// instead of leaving 5-of-12 freshly-rotated keys stranded.
	bh := &bgp.Handler{Q: q, Audit: q, Pool: pool}
	dh := &dns.Handler{Q: q, Audit: q}
	auh := &audit.Handler{Q: q}
	alh := &alerts.Handler{Q: q, Audit: q}
	nh := &notifications.Handler{Q: q, Audit: q}
	coh := &collectors.Handler{Q: q, Audit: q}
	oh := &organization.Handler{Q: q, Audit: q}
	// Pool is wired so the registration create path inserts the header
	// + typed detail row in one pgx.Tx.
	nrh := nicreg.NewHandler(q, pool, q)
	sth := &stencils.Handler{}
	th := &telemetry.Handler{Q: q}
	// JSON telemetry-ingest fallback. heron is the canonical mTLS
	// path; this handler covers operator tools + collectors without
	// a heron-shaped client. DCIM_TELEMETRY_WRITE_HYPERTABLE=false
	// matches Python's settings.telemetry_write_hypertable opt-out
	// for stock-Postgres deployments lacking TimescaleDB.
	igh := &ingest.Handler{Q: q, WriteHypertable: env.Bool("DCIM_TELEMETRY_WRITE_HYPERTABLE", true)}
	// Default DNS recursive_upstreams — same shape Python's
	// settings.dns_recursive_upstreams handles (comma-separated env
	// override, hard-coded {1.1.1.1, 8.8.8.8} fallback). Surfaced
	// by GET /admin/system/dns-settings as `default_recursive_upstreams`
	// so the UI can render the reset-to-default affordance.
	dnsDefault := []string{"1.1.1.1", "8.8.8.8"}
	if csv := env.String("DCIM_DNS_RECURSIVE_UPSTREAMS", ""); csv != "" {
		dnsDefault = dnsDefault[:0]
		for _, v := range strings.Split(csv, ",") {
			if v = strings.TrimSpace(v); v != "" {
				dnsDefault = append(dnsDefault, v)
			}
		}
	}
	adh := &admin.Handler{Q: q, Audit: q, DefaultDnsRecursiveUpstreams: dnsDefault}
	srh := &search.Handler{Q: q}
	dah := &dashboards.Handler{
		Q: q,
		// Same default Python's settings.collector_stale_seconds carries
		// (600). Operators override via DCIM_COLLECTOR_STALE_SECONDS.
		CollectorStaleSeconds: env.Int("DCIM_COLLECTOR_STALE_SECONDS", 600),
	}
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(30 * time.Second))

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Get("/readyz", func(w http.ResponseWriter, req *http.Request) {
		pingCtx, cancel := context.WithTimeout(req.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(pingCtx); err != nil {
			httpx.Error(w, http.StatusServiceUnavailable, "db unavailable")
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})

	// Auth: prefer the real JWT-verifying middleware when DCIM_JWT_SECRET
	// is set. Operators who haven't wired Keycloak yet can fall back to
	// the loud-panicking stub by setting OTTER_GO_INSECURE_AUTH_STUB=true
	// (sealed dev environments only).
	jwtSecret := env.String("DCIM_JWT_SECRET", "")
	jwtTTL := env.Int("DCIM_JWT_TTL_SECONDS", 900)
	oidcCfg := auth.OIDCConfig{
		Issuer:        env.String("DCIM_OIDC_ISSUER", ""),
		ClientID:      env.String("DCIM_OIDC_CLIENT_ID", ""),
		ClientSecret:  env.String("DCIM_OIDC_CLIENT_SECRET", ""),
		RedirectURI:   env.String("DCIM_OIDC_REDIRECT_URI", ""),
		PublicURL:     env.String("DCIM_OIDC_PUBLIC_URL", ""),
		GroupsAsRoles: env.Bool("DCIM_OIDC_GROUPS_AS_ROLES", false),
	}
	if csv := env.String("DCIM_MFA_AMR_VALUES", "mfa,otp,hwk"); csv != "" {
		for _, v := range strings.Split(csv, ",") {
			if v = strings.TrimSpace(v); v != "" {
				oidcCfg.MFAAMRValues = append(oidcCfg.MFAAMRValues, v)
			}
		}
	}
	oidcCtx, oidcCancel := context.WithTimeout(ctx, 10*time.Second)
	oidcProvider, err := auth.NewOIDC(oidcCtx, oidcCfg)
	oidcCancel()
	if err != nil {
		log.Error("oidc_init_failed", "err", err)
		os.Exit(1)
	}
	// Fernet for DNSSEC private keys and IdP refresh tokens at rest.
	// Empty key set disables encryption (plaintext fallback, logged).
	fernetCfg, err := auth.ParseFernetKey(env.String("DCIM_DNS_DNSSEC_SECRET", ""))
	if err != nil {
		log.Error("fernet_init_failed", "err", err)
		os.Exit(1)
	}
	if len(fernetCfg.Keys) == 0 {
		log.Warn("secrets_plaintext", "msg", "DCIM_DNS_DNSSEC_SECRET unset; DNSSEC private keys and IdP refresh tokens are stored in plaintext")
	}
	dh.Secrets = fernetCfg
	authHandler := &auth.Handler{
		Q:                  q,
		OIDC:               oidcProvider,
		Mint:               auth.MintConfig{Secret: []byte(jwtSecret), TTLSecond: jwtTTL},
		Fernet:             fernetCfg,
		Audit:              q,
		LocalLoginDisabled: env.Bool("DCIM_LOCAL_LOGIN_DISABLED", false),
	}
	if authHandler.LocalLoginDisabled && oidcProvider == nil {
		log.Warn("no_standalone_login", "msg", "DCIM_LOCAL_LOGIN_DISABLED is set and OIDC is not configured")
	}
	var authMW func(http.Handler) http.Handler
	if jwtSecret != "" {
		// jwt_old_secrets is a CSV of base64-or-plain old keys, matching
		// the Python settings.jwt_old_secrets dict (values only — kid
		// matching ships with PR 36 alongside OIDC).
		var oldSecrets [][]byte
		if csv := env.String("DCIM_JWT_OLD_SECRETS", ""); csv != "" {
			for _, s := range strings.Split(csv, ",") {
				if s = strings.TrimSpace(s); s != "" {
					oldSecrets = append(oldSecrets, []byte(s))
				}
			}
		}
		authMW = auth.Verifying(log, q, auth.VerifierConfig{
			PrimarySecret: []byte(jwtSecret),
			OldSecrets:    oldSecrets,
		})
		log.Info("auth_jwt_enabled", "old_secrets", len(oldSecrets))
	} else if m, _ := auth.ParseAuthMode(env.String("OTTER_AUTH_MODE", "")); m == auth.ModeConsole {
		authMW = nil // replaced below by the console dispatcher
	} else {
		authMW = auth.MustStub(log)
	}
	// OTTER_AUTH_MODE: standalone (default, unchanged) | console | both.
	authMode, err := auth.ParseAuthMode(env.String("OTTER_AUTH_MODE", ""))
	if err != nil {
		log.Error("auth_mode_invalid", "err", err)
		os.Exit(1)
	}
	authHandler.Mode = authMode
	if authMode == auth.ModeBoth && jwtSecret == "" {
		// both keeps the standalone bearer path; never on the stub.
		log.Error("auth_mode_invalid", "err", "OTTER_AUTH_MODE=both requires DCIM_JWT_SECRET")
		os.Exit(1)
	}
	if authMode != auth.ModeStandalone {
		bearerMW := authMW // both: existing bearer path
		if authMode == auth.ModeConsole {
			bearerMW = auth.APITokenOnly(q) // automation tokens only
		}
		consoleAuth, err := buildConsoleAuth(log, q, oidcCfg.Issuer)
		if err != nil {
			log.Error("console_auth_init_failed", "err", err)
			os.Exit(1)
		}
		authMW = auth.Dispatch(authMode, consoleAuth, bearerMW)
		log.Info("auth_mode", "mode", string(authMode))
	}
	r.Route("/api/v1", func(r chi.Router) {
		// /api/v1/auth/{login,logout,refresh,oidc/*} must remain
		// reachable to unauthenticated browsers — the SPA hits these
		// BEFORE it holds a session. authHandler.Mount(r, authMW)
		// keeps the login flow public and wraps only the protected
		// half (/me, /tokens CRUD) in Verifying. Done first so the
		// public routes register without the middleware that the
		// other subhandlers register below inside r.Group.
		authHandler.Mount(r, authMW)
		// Everything else under /api/v1 requires a verified session.
		r.Group(func(r chi.Router) {
			r.Use(authMW)
			// Inventory cutover — finch hits /api/v1/inventory/sites
			// etc. via the Refine data-provider. Each handler still
			// declares its routes at /sites, /racks, etc. so the
			// chi.Route below adds the /inventory prefix that finch
			// expects. Cables PATCH ports brings ch into this group;
			// the longer-prefix /api/v1/inventory/cables ingress rule
			// is now gone — one `/api/v1/inventory → otter-go` covers
			// the whole module.
			r.Route("/inventory", func(r chi.Router) {
				sh.Mount(r)
				rh.Mount(r)
				lh.Mount(r)
				rkh.Mount(r)
				ah.Mount(r)
				ch.Mount(r)
			})
			ih.Mount(r)
			lih.Mount(r)
			ph.Mount(r)
			bh.Mount(r)
			dh.Mount(r)
			auh.Mount(r)
			alh.Mount(r)
			nh.Mount(r)
			coh.Mount(r)
			igh.Mount(r)
			oh.Mount(r)
			nrh.Mount(r)
			sth.Mount(r)
			th.Mount(r)
			adh.Mount(r)
			srh.Mount(r)
			dah.Mount(r)
		})
	})

	srv := &http.Server{
		Addr:              addr,
		Handler:           r,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		log.Info("otter_go_listen", "addr", addr)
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

// buildConsoleAuth reads the OTTER_CONSOLE_* env keys.
func buildConsoleAuth(log *slog.Logger, q *dbq.Queries, standaloneIssuer string) (*auth.ConsoleAuth, error) {
	upstream := env.String("OTTER_CONSOLE_UPSTREAM_ISSUER", "")
	if err := auth.CheckUpstreamIssuer(upstream, standaloneIssuer); err != nil {
		return nil, err
	}
	jwks, err := auth.NewJWKSCache(env.String("OTTER_CONSOLE_JWKS_URL", ""), env.Bool("OTTER_CONSOLE_JWKS_ALLOW_HTTP", false))
	if err != nil {
		return nil, err
	}
	if d := env.Int("OTTER_CONSOLE_JWKS_REFRESH_SECS", 300); d > 0 {
		jwks.Refresh = time.Duration(d) * time.Second
		if jwks.MaxAge < 2*jwks.Refresh {
			jwks.MaxAge = 2 * jwks.Refresh
		}
	}
	var acrs []string
	for _, v := range strings.Split(env.String("OTTER_CONSOLE_REQUIRED_ACR", ""), ",") {
		if v = strings.TrimSpace(v); v != "" {
			acrs = append(acrs, v)
		}
	}
	v, err := auth.NewConsoleVerifier(auth.ConsoleConfig{
		Issuer:       env.String("OTTER_CONSOLE_ISSUER", ""),
		Audience:     env.String("OTTER_CONSOLE_TOOL_ID", "dcim"),
		RequiredACRs: acrs,
		Leeway:       time.Duration(env.Int("OTTER_CONSOLE_LEEWAY_SECS", 30)) * time.Second,
		JWKS:         jwks,
		AllowDevACR:  env.Bool("OTTER_CONSOLE_DEV_ACR_ALLOWED", false),
	})
	if err != nil {
		return nil, err
	}
	return &auth.ConsoleAuth{Log: log, Q: q, Verifier: v, Audit: q, UpstreamIssuer: upstream}, nil
}
