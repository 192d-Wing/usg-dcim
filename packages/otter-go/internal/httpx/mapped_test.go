package httpx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &logs
}

func TestMapped(t *testing.T) {
	const (
		tooLong = "a value is longer than allowed"
		badChar = "a value contains a character that cannot be stored"
		exists  = "a record with these values already exists"
		related = "a related record is missing, or other records still refer to this one"
		refused = "a value is not allowed here"
	)
	pg := func(code string) error {
		return fmt.Errorf("insert: %w", &pgconn.PgError{
			Severity: "ERROR", Code: code, Message: "original message", Detail: "Key (name)=(row-value)",
			TableName: "some_table", ColumnName: "some_column", ConstraintName: "some_constraint",
		})
	}
	for _, tc := range []struct {
		name   string
		err    error
		status int
		msg    string
		level  string // "" when nothing is logged
	}{
		{"22001", pg("22001"), 422, tooLong, "WARN"},
		{"22021", pg("22021"), 422, badChar, "WARN"},
		{"22P05", pg("22P05"), 422, badChar, "WARN"},
		{"23505", pg("23505"), 409, exists, "WARN"},
		{"23503", pg("23503"), 409, related, "WARN"},
		{"unique sentinel", ErrUniqueViolation, 409, exists, "WARN"},
		{"foreign key sentinel", ErrFKViolation, 409, related, "WARN"},
		{"23514", pg("23514"), 422, refused, "WARN"},
		{"invalid text for a type", pg("22P02"), 500, "internal error", "ERROR"},
		{"raised by a trigger", pg("P0001"), 500, "internal error", "ERROR"},
		{"permission", pg("42501"), 500, "internal error", "ERROR"},
		{"not from the database", errors.New("original message"), 500, "internal error", "ERROR"},
		{"deadline", fmt.Errorf("original message: %w", context.DeadlineExceeded), 500, "internal error", "ERROR"},
		{"client went away", fmt.Errorf("query: %w", context.Canceled), 500, "internal error", ""},
		{"no rows", pgx.ErrNoRows, 404, "not found", ""},
		{"scope", ErrOutsideScope, 403, "resource is outside your scope", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLog(t)
			if status, msg := Mapped(tc.err); status != tc.status || msg != tc.msg {
				t.Errorf("%d %q, want %d %q", status, msg, tc.status, tc.msg)
			}
			got := logs.String()
			if tc.level == "" {
				if got != "" {
					t.Errorf("logged %s", got)
				}
				return
			}
			want := []string{`"level":"` + tc.level + `"`}
			var pgErr *pgconn.PgError
			if errors.As(tc.err, &pgErr) {
				want = append(want, `"sqlstate":"`+pgErr.Code+`"`, "some_table", "some_column", "some_constraint")
				// These two classes can quote a value in the message.
				quotes := strings.HasPrefix(pgErr.Code, "22") || strings.HasPrefix(pgErr.Code, "P0")
				if strings.Contains(got, "original message") == quotes {
					t.Errorf("message logged = %v: %s", !quotes, got)
				}
			}
			for _, w := range want {
				if !strings.Contains(got, w) {
					t.Errorf("log lacks %s: %s", w, got)
				}
			}
			if strings.Contains(got, "row-value") {
				t.Errorf("row value logged: %s", got)
			}
		})
	}
}

// pgx quotes values it cannot convert.
func TestMapped_PgxValuesNotLogged(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"argument": {fmt.Errorf("failed to encode args[0]: unable to encode %q", "row-value"), "cannot encode a query argument"},
		"column":   {pgx.ScanArgError{FieldName: "prefix", Err: errors.New("cannot parse row-value")}, "cannot read column prefix"},
	} {
		logs := captureLog(t)
		Mapped(tc.err)
		if got := logs.String(); strings.Contains(got, "row-value") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// failingDB fails every call.
type failingDB struct {
	pgx.Tx
	err error
}

func (f failingDB) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) { return f, nil }
func (f failingDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, f.err
}
func (f failingDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return failingRows{err: f.err}, nil
}
func (f failingDB) QueryRow(context.Context, string, ...any) pgx.Row { return failingRows{err: f.err} }
func (f failingDB) Commit(context.Context) error                     { return f.err }

type failingRows struct {
	pgx.Rows
	err error
}

func (f failingRows) Err() error        { return f.err }
func (f failingRows) Scan(...any) error { return f.err }

// Whichever call fails, the line names the request, by route pattern.
func TestNameRequests(t *testing.T) {
	pgErr := &pgconn.PgError{Code: "23505"}
	calls := map[string]func(context.Context, Database) error{
		"Exec":     func(ctx context.Context, db Database) error { _, err := db.Exec(ctx, ""); return err },
		"QueryRow": func(ctx context.Context, db Database) error { return db.QueryRow(ctx, "").Scan() },
		"Err":      func(ctx context.Context, db Database) error { r, _ := db.Query(ctx, ""); return r.Err() },
		"Scan":     func(ctx context.Context, db Database) error { r, _ := db.Query(ctx, ""); return r.Scan() },
	}
	inTx := map[string]func(context.Context, pgx.Tx) error{
		"Commit":      func(ctx context.Context, tx pgx.Tx) error { return tx.Commit(ctx) },
		"tx Exec":     func(ctx context.Context, tx pgx.Tx) error { _, err := tx.Exec(ctx, ""); return err },
		"tx QueryRow": func(ctx context.Context, tx pgx.Tx) error { return tx.QueryRow(ctx, "").Scan() },
		"tx Err":      func(ctx context.Context, tx pgx.Tx) error { r, _ := tx.Query(ctx, ""); return r.Err() },
	}
	for name, call := range inTx {
		calls[name] = func(ctx context.Context, db Database) error {
			tx, err := db.BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				return err
			}
			return call(ctx, tx)
		}
	}
	for name, call := range calls {
		logs := captureLog(t)
		r := chi.NewRouter()
		r.Use(middleware.RequestID)
		r.Route("/things", func(r chi.Router) {
			r.Patch("/{id}", func(w http.ResponseWriter, r *http.Request) {
				err := call(r.Context(), NameRequests(failingDB{err: pgErr}))
				if err.Error() != pgErr.Error() {
					t.Errorf("%s: text changed to %q", name, err)
				}
				WriteMapped(w, err)
			})
		})
		req := httptest.NewRequest("PATCH", "/things/row-value?token=query-value", nil)
		req.Header.Set("X-Request-Id", "req-1"+strings.Repeat("x", 5000))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		got := logs.String()
		if rec.Code != 409 || !strings.Contains(got, `"request_id":"req-1x`) || !strings.Contains(got, `"method":"PATCH","route":"/things/{id}"`) {
			t.Errorf("%s: %d, %s", name, rec.Code, got)
		}
		if strings.Contains(got, "-value") || len(got) > 600 {
			t.Errorf("%s: %d bytes: %s", name, len(got), got)
		}
	}

	db := NameRequests(failingDB{err: pgx.ErrNoRows})
	if err := db.QueryRow(context.Background(), "").Scan(); err != pgx.ErrNoRows {
		t.Errorf("no rows became %v", err)
	}
	if err := NameRequests(failingDB{err: pgErr}).QueryRow(context.Background(), "").Scan(); err != error(pgErr) {
		t.Errorf("outside a request: %v", err)
	}
}
