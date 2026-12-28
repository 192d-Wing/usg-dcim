// Package httpx is small JSON + error-mapping glue. Keeping it thin
// so handlers stay readable.
package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// JSON writes the value as JSON with the given status. Sets the
// Content-Type header even on empty bodies so curl doesn't sniff.
func JSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body == nil {
		return
	}
	_ = json.NewEncoder(w).Encode(body)
}

// Error writes a {"detail": "..."} body matching the FastAPI shape so
// finch can keep using the same error parser during the migration.
func Error(w http.ResponseWriter, status int, msg string) {
	JSON(w, status, map[string]string{"detail": msg})
}

// DecodeJSON decodes the request body into dst. On failure it writes
// 400 {"detail": "invalid request body: <decode error>"} and returns
// false so handlers can short-circuit:
//
//	var req createReq
//	if !httpx.DecodeJSON(w, r, &req) { return }
//
// The decode error's own text is surfaced because it names the actual
// problem (e.g. `json: cannot unmarshal number into Go struct field
// createReq.length_m of type string`). The old pattern — folding the
// decode error into the handler's field-validation branch — produced
// misleading 400s: a wire-type mismatch on length_m surfaced as
// "a_asset_id and b_asset_id required". encoding/json error strings
// are short and carry no request payload, so echoing them is bounded
// and safe. Field-presence validation stays in the handler, after
// this returns true.
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		Error(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return false
	}
	return true
}

// ErrOutsideScope is the ABAC denial sentinel. Lives in httpx so
// Mapped can errors.Is-match it without importing internal/auth
// (auth → httpx is the existing direction; reversing it would cycle).
// internal/auth re-exports this as auth.ErrOutsideScope so existing
// callers keep working.
var ErrOutsideScope = errors.New("resource is outside your scope")

// ErrFKViolation is the FK-violation sentinel for DELETE handlers
// rejecting rows that still have children (e.g. a building with rooms).
// Maps to 409 Conflict so finch can distinguish "you can't delete this
// because it's referenced" from generic 5xx.
var ErrFKViolation = errors.New("resource has dependent rows")

// ErrUniqueViolation is the unique-constraint sentinel for INSERT
// handlers rejecting duplicates (e.g. a second notification channel
// with the same name). Python's mutation handlers pre-fetched by
// name and returned 409 with a hand-rolled message; Go relies on
// the DB unique constraint and surfaces this sentinel via
// httpx.Mapped's SQLSTATE 23505 path so the response is 409 instead
// of the default 500.
var ErrUniqueViolation = errors.New("resource already exists")

// SQLSTATEs Mapped has an answer for.
const (
	pgTooLong            = "22001" // string_data_right_truncation
	pgNotInRepertoire    = "22021" // character_not_in_repertoire: NUL or invalid UTF-8
	pgUntranslatable     = "22P05" // untranslatable_character: NUL inside jsonb
	pgForeignKeyViolated = "23503"
	pgUniqueViolated     = "23505"
	pgCheckViolated      = "23514"
)

// Mapped converts a query error to an HTTP status and a message for the
// client. Use it to short-circuit a handler:
//
//	if err != nil { status, msg := httpx.Mapped(err); httpx.Error(w, status, msg); return }
//
// The messages are fixed, so no table, constraint or value reaches the
// client. What the database said is logged instead. Postgres does not
// tell reliably whether an insert or a delete broke a foreign key, hence
// one text for both.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: SI-11 (Error Handling) — database details go to the log, not to the client
func Mapped(err error) (int, string) {
	code := ""
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		code = pgErr.Code
	}
	status, msg := http.StatusInternalServerError, "internal error"
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return http.StatusNotFound, "not found"
	case errors.Is(err, ErrOutsideScope):
		return http.StatusForbidden, err.Error()
	case errors.Is(err, ErrFKViolation), code == pgForeignKeyViolated:
		status, msg = http.StatusConflict, "a related record is missing, or other records still refer to this one"
	case errors.Is(err, ErrUniqueViolation), code == pgUniqueViolated:
		status, msg = http.StatusConflict, "a record with these values already exists"
	case code == pgTooLong:
		status, msg = http.StatusUnprocessableEntity, "a value is longer than allowed"
	case code == pgNotInRepertoire, code == pgUntranslatable:
		status, msg = http.StatusUnprocessableEntity, "a value contains a character that cannot be stored"
	case code == pgCheckViolated:
		status, msg = http.StatusUnprocessableEntity, "a value is not allowed here"
	}
	logMapped(status, err, pgErr)
	return status, msg
}

// logMapped records the error behind a fixed answer, with the request if
// the error came through NameRequests. A client that went away is not
// worth a line.
func logMapped(status int, err error, pgErr *pgconn.PgError) {
	if errors.Is(err, context.Canceled) {
		return
	}
	level := slog.LevelWarn
	if status >= http.StatusInternalServerError {
		level = slog.LevelError
	}
	attrs := []slog.Attr{slog.Int("status", status), slog.String("err", loggable(err, pgErr))}
	if pgErr != nil {
		attrs = append(attrs, slog.String("sqlstate", pgErr.Code), slog.String("table", pgErr.TableName),
			slog.String("column", pgErr.ColumnName), slog.String("constraint", pgErr.ConstraintName))
	}
	var req *requestError
	if errors.As(err, &req) {
		attrs = append(attrs, slog.String("request_id", req.id), slog.String("method", req.method), slog.String("route", req.route))
	}
	slog.LogAttrs(context.Background(), level, "request_failed", attrs...)
}

// loggable returns the error text without submitted or stored values.
// Postgres puts them into Detail, and into Message for data exceptions
// (class 22) and what triggers raise (class P0); pgx into its texts about
// arguments and columns it cannot convert.
func loggable(err error, pgErr *pgconn.PgError) string {
	var scan pgx.ScanArgError
	switch {
	case pgErr != nil && (strings.HasPrefix(pgErr.Code, "22") || strings.HasPrefix(pgErr.Code, "P0")):
		return "database refused a value"
	case pgErr != nil:
		return pgErr.Message
	case errors.As(err, &scan):
		return "cannot read column " + scan.FieldName
	case strings.Contains(err.Error(), "failed to encode args["):
		return "cannot encode a query argument"
	}
	return err.Error()
}

// WriteMapped translates err through Mapped and writes it — the
// shorthand several handler packages had grown locally (assets,
// racks, locations).
func WriteMapped(w http.ResponseWriter, err error) {
	status, msg := Mapped(err)
	Error(w, status, msg)
}

// IDParam pulls the {id} chi route param, writing a 400 when it
// isn't a uuid. ok=false means the response has already been
// written.
func IDParam(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		Error(w, http.StatusBadRequest, "id is not a uuid")
		return uuid.Nil, false
	}
	return id, true
}
