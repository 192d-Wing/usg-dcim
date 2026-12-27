package main

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/fernet/fernet-go"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

func newSecret(t *testing.T) string {
	t.Helper()
	var k fernet.Key
	if err := k.Generate(); err != nil {
		t.Fatal(err)
	}
	return k.Encode()
}

func TestEncryptDnssecKeysNeedsASecret(t *testing.T) {
	for _, secret := range []string{"", "not-a-key"} {
		// The DSN is unusable, so the error must come before connecting.
		err := runEncryptDnssecKeys(context.Background(), "postgres://127.0.0.1:1/none", secret, slog.New(slog.DiscardHandler))
		if err == nil || !strings.Contains(err.Error(), "DCIM_DNS_DNSSEC_SECRET") {
			t.Errorf("secret %q: err = %v", secret, err)
		}
	}
}

func secretConfig(t *testing.T, secret string) auth.FernetConfig {
	t.Helper()
	cfg, err := auth.ParseFernetKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// storedPems returns every stored key in key_tag order, and how many
// conversions were audited.
func storedPems(t *testing.T, pool *pgxpool.Pool) (pems []string, audits int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `SELECT
		(SELECT array_agg(private_pem ORDER BY key_tag) FROM dns_keys),
		(SELECT count(*) FROM audit_log WHERE action = 'dns_key.encrypt_at_rest')`).Scan(&pems, &audits); err != nil {
		t.Fatal(err)
	}
	return pems, audits
}

// insertKeys stores one key per PEM. Only the key rows matter to the
// command, so it skips building a fabric and zones.
func insertKeys(t *testing.T, pool *pgxpool.Pool, pems ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `ALTER TABLE dns_keys DROP CONSTRAINT IF EXISTS dns_keys_zone_id_fkey`); err != nil {
		t.Fatal(err)
	}
	for tag, pem := range pems {
		if _, err := pool.Exec(ctx, `INSERT INTO dns_keys (id, zone_id, role, algorithm, private_pem, public_key_b64, key_tag, active_from, created_at, updated_at)
			VALUES (gen_random_uuid(), gen_random_uuid(), 'zsk', 'ed25519', $1, 'AAAA', $2, now(), now(), now())`, pem, tag); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEncryptDnssecKeys_Live(t *testing.T) {
	ctx := context.Background()
	dsn := emptyDatabase(t)
	migrateUp(t, dsn)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var logs bytes.Buffer
	run := func(secret string) error {
		return runEncryptDnssecKeys(ctx, dsn, secret, slog.New(slog.NewJSONHandler(&logs, nil)))
	}
	// check compares the stored rows and the number of audited runs.
	check := func(step string, want []string, wantAudits int) {
		t.Helper()
		if got, audits := storedPems(t, pool); !slices.Equal(got, want) || audits != wantAudits {
			t.Fatalf("%s: rows %v, %d audits; want %v, %d", step, got, audits, want, wantAudits)
		}
	}

	oldSecret, secret := newSecret(t), newSecret(t)
	underOld, err := secretConfig(t, oldSecret).Encrypt("PEM-2")
	if err != nil {
		t.Fatal(err)
	}
	insertKeys(t, pool, "PEM-1", underOld)

	// Without the old secret one row can't be read: nothing may change.
	if err := run(secret); err == nil {
		t.Fatal("unreadable key accepted")
	}
	check("failed run", []string{"PEM-1", underOld}, 0)

	if err := run(secret + "," + oldSecret); err != nil {
		t.Fatal(err)
	}
	after, _ := storedPems(t, pool)
	cfg := secretConfig(t, secret)
	for i, want := range []string{"PEM-1", "PEM-2"} {
		if got, err := cfg.Decrypt(after[i]); err != nil || got != want || !cfg.Current(after[i]) {
			t.Errorf("row %d: stored %q, decrypts to %q, %v", i, after[i], got, err)
		}
	}
	check("converted", after, 1)

	if err := run(secret); err != nil {
		t.Fatal(err)
	}
	check("second run", after, 1)
	if strings.Contains(logs.String(), "PEM-") || strings.Contains(logs.String(), secret) {
		t.Errorf("logs contain key material: %s", logs.String())
	}
}
