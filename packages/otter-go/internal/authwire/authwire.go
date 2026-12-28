// Package authwire builds the request authentication middleware from
// the environment, so every otter-go binary that serves the API checks
// credentials the same way.
//
// It only verifies credentials. Sign-in, refresh and logout are
// auth.Handler's, which only cmd/otter-go mounts.
//
// Variables read:
//
//	DCIM_JWT_SECRET, DCIM_JWT_OLD_SECRETS   session JWTs
//	OTTER_GO_INSECURE_AUTH_STUB             see auth.MustStub
//	OTTER_AUTH_MODE                         standalone (default), console or both
//	OTTER_CONSOLE_*                         console and both modes only
package authwire

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/shared-go/env"
)

// Store is the database access authentication needs. *dbq.Queries
// implements it.
type Store interface {
	auth.Querier
	auth.AuditRecorder
}

// Options is what differs between binaries.
type Options struct {
	// DefaultToolID is the console audience when OTTER_CONSOLE_TOOL_ID
	// is unset.
	DefaultToolID string
	// OIDCIssuer is DCIM_OIDC_ISSUER. Console modes refuse to start if
	// OTTER_CONSOLE_UPSTREAM_ISSUER differs from it. Pass it even from a
	// binary that has no OIDC sign-in: when it is empty the check is
	// skipped (see auth.CheckUpstreamIssuer).
	OIDCIssuer string
	// AllowLIRTool reads OTTER_CONSOLE_LIR_TOOL_ID, a second audience
	// accepted only on the endpoints listed in internal/auth. Only
	// cmd/otter-go sets this.
	AllowLIRTool bool
}

// Auth is the result of Build.
type Auth struct {
	// Middleware authenticates a request and injects its auth.Principal.
	// Use this one value for every protected route: it holds the replay
	// cache.
	Middleware func(http.Handler) http.Handler
	Mode       auth.AuthMode
}

// Build reads the environment and returns the authentication
// middleware. It logs the reason before returning an error, and the
// caller must then exit. Like auth.MustStub, it panics when there is no
// JWT secret, the mode needs one and the insecure stub is not enabled.
func Build(log *slog.Logger, q Store, opts Options) (*Auth, error) {
	// Prefer the real JWT-verifying middleware when DCIM_JWT_SECRET is
	// set. Operators who haven't wired Keycloak yet can fall back to the
	// loud-panicking stub by setting OTTER_GO_INSECURE_AUTH_STUB=true
	// (sealed dev environments only).
	jwtSecret := env.String("DCIM_JWT_SECRET", "")
	var authMW func(http.Handler) http.Handler
	if jwtSecret != "" {
		// jwt_old_secrets is a CSV of base64-or-plain old keys, matching
		// the Python settings.jwt_old_secrets dict (values only — kid
		// matching ships with PR 36 alongside OIDC).
		var oldSecrets [][]byte
		for _, s := range splitCSV(env.String("DCIM_JWT_OLD_SECRETS", "")) {
			oldSecrets = append(oldSecrets, []byte(s))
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
	mode, err := auth.ParseAuthMode(env.String("OTTER_AUTH_MODE", ""))
	if err != nil {
		log.Error("auth_mode_invalid", "err", err)
		return nil, err
	}
	if mode == auth.ModeBoth && jwtSecret == "" {
		// both keeps the standalone bearer path; never on the stub.
		err := errors.New("OTTER_AUTH_MODE=both requires DCIM_JWT_SECRET")
		log.Error("auth_mode_invalid", "err", err)
		return nil, err
	}
	if mode != auth.ModeStandalone {
		bearerMW := authMW // both: existing bearer path
		if mode == auth.ModeConsole {
			bearerMW = auth.APITokenOnly(q) // automation tokens only
		}
		consoleAuth, err := buildConsoleAuth(log, q, opts)
		if err != nil {
			log.Error("console_auth_init_failed", "err", err)
			return nil, err
		}
		authMW = auth.Dispatch(mode, consoleAuth, bearerMW)
		log.Info("auth_mode", "mode", string(mode))
	}
	return &Auth{Middleware: authMW, Mode: mode}, nil
}

// buildConsoleAuth reads the OTTER_CONSOLE_* env keys.
func buildConsoleAuth(log *slog.Logger, q Store, opts Options) (*auth.ConsoleAuth, error) {
	upstream := env.String("OTTER_CONSOLE_UPSTREAM_ISSUER", "")
	if err := auth.CheckUpstreamIssuer(upstream, opts.OIDCIssuer); err != nil {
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
	var lirToolID string
	if opts.AllowLIRTool {
		lirToolID = strings.TrimSpace(env.String("OTTER_CONSOLE_LIR_TOOL_ID", ""))
	}
	v, err := auth.NewConsoleVerifier(auth.ConsoleConfig{
		Issuer:       env.String("OTTER_CONSOLE_ISSUER", ""),
		Audience:     env.String("OTTER_CONSOLE_TOOL_ID", opts.DefaultToolID),
		LIRAudience:  lirToolID,
		RequiredACRs: splitCSV(env.String("OTTER_CONSOLE_REQUIRED_ACR", "")),
		Leeway:       time.Duration(env.Int("OTTER_CONSOLE_LEEWAY_SECS", 30)) * time.Second,
		JWKS:         jwks,
		AllowDevACR:  env.Bool("OTTER_CONSOLE_DEV_ACR_ALLOWED", false),
	})
	if err != nil {
		return nil, err
	}
	if lirToolID != "" {
		log.Info("console_lir_audience_enabled", "tool_id", lirToolID)
	}
	return &auth.ConsoleAuth{Log: log, Q: q, Verifier: v, Audit: q, UpstreamIssuer: upstream}, nil
}

// splitCSV returns the trimmed, non-empty items of a comma-separated list.
func splitCSV(csv string) []string {
	var out []string
	for _, v := range strings.Split(csv, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
