package httpx

import (
	"context"
	"errors"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Database is what the handlers need of a *pgxpool.Pool: the queries and
// their own transactions.
type Database interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

// NameRequests returns db with every error marked with the request it
// happened in, so that Mapped, which only gets the error, can log it.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AU-3 (Content of Audit Records) — a logged database error names its request
func NameRequests(db Database) Database { return database{db} }

// requestError adds the request to an error and leaves its text alone.
type requestError struct {
	error
	id, method, route string
}

func (e *requestError) Unwrap() error { return e.error }

// maxRequestID bounds the logged request id: a client can send its own.
const maxRequestID = 128

// ofRequest marks err with the request ctx belongs to. The route is the
// pattern, so neither ids nor the query string are in it.
func ofRequest(ctx context.Context, err error) error {
	if err == nil {
		return nil // nearly every call, once per row read
	}
	route := chi.RouteContext(ctx)
	if route == nil || errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	id := middleware.GetReqID(ctx)
	return &requestError{err, id[:min(len(id), maxRequestID)], route.RouteMethod, route.RoutePattern()}
}

type database struct{ Database }

func (d database) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := d.Database.Exec(ctx, sql, args...)
	return tag, ofRequest(ctx, err)
}

func (d database) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r, err := d.Database.Query(ctx, sql, args...)
	return rows{r, ctx}, ofRequest(ctx, err)
}

func (d database) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return row{d.Database.QueryRow(ctx, sql, args...), ctx}
}

func (d database) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	t, err := d.Database.BeginTx(ctx, opts)
	if err != nil {
		return nil, ofRequest(ctx, err)
	}
	return tx{t}, nil
}

type tx struct{ pgx.Tx }

func (t tx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := t.Tx.Exec(ctx, sql, args...)
	return tag, ofRequest(ctx, err)
}

func (t tx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r, err := t.Tx.Query(ctx, sql, args...)
	return rows{r, ctx}, ofRequest(ctx, err)
}

func (t tx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return row{t.Tx.QueryRow(ctx, sql, args...), ctx}
}

func (t tx) Commit(ctx context.Context) error { return ofRequest(ctx, t.Tx.Commit(ctx)) }

type row struct {
	pgx.Row
	ctx context.Context
}

func (r row) Scan(dest ...any) error { return ofRequest(r.ctx, r.Row.Scan(dest...)) }

type rows struct {
	pgx.Rows
	ctx context.Context
}

func (r rows) Scan(dest ...any) error { return ofRequest(r.ctx, r.Rows.Scan(dest...)) }
func (r rows) Err() error             { return ofRequest(r.ctx, r.Rows.Err()) }
