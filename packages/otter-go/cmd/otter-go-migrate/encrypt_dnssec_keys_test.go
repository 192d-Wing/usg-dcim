package main

import (
	"bytes"
	"context"
	"log/slog"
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

func TestEncryptDnssecKeys_Live(t *testing.T) {
	ctx := context.Background()
	dsn := emptyDatabase(t)
	migrateUp(t, dsn)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	run := func(secret string) error {
		return runEncryptDnssecKeys(ctx, dsn, secret, slog.New(slog.NewJSONHandler(&logs, nil)))
	}
	pems := func() []string {
		t.Helper()
		var out []string
		if err := pool.QueryRow(ctx, `SELECT array_agg(private_pem ORDER BY key_tag) FROM dns_keys`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	audits := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'dns_key.encrypt_at_rest'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	oldSecret, secret := newSecret(t), newSecret(t)
	oldCfg, err := auth.ParseFernetKey(oldSecret)
	if err != nil {
		t.Fatal(err)
	}
	underOld, err := oldCfg.Encrypt("PEM-2")
	if err != nil {
		t.Fatal(err)
	}
	// Only the key rows matter here, so skip building a fabric and zones.
	exec(`ALTER TABLE dns_keys DROP CONSTRAINT IF EXISTS dns_keys_zone_id_fkey`)
	for tag, pem := range map[int]string{1: "PEM-1", 2: underOld} {
		exec(`INSERT INTO dns_keys (id, zone_id, role, algorithm, private_pem, public_key_b64, key_tag, active_from, created_at, updated_at)
			VALUES (gen_random_uuid(), gen_random_uuid(), 'zsk', 'ed25519', $1, 'AAAA', $2, now(), now(), now())`, pem, tag)
	}

	// Without the old secret one row can't be read: nothing may change.
	if err := run(secret); err == nil {
		t.Fatal("unreadable key accepted")
	}
	if got := pems(); got[0] != "PEM-1" || got[1] != underOld || audits() != 0 {
		t.Fatalf("failed run changed rows: %v", got)
	}

	if err := run(secret + "," + oldSecret); err != nil {
		t.Fatal(err)
	}
	cfg, err := auth.ParseFernetKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	after := pems()
	for i, want := range []string{"PEM-1", "PEM-2"} {
		if got, err := cfg.Decrypt(after[i]); err != nil || got != want || strings.Contains(after[i], "PEM-") {
			t.Errorf("row %d: stored %q, decrypts to %q, %v", i, after[i], got, err)
		}
	}
	if audits() != 1 {
		t.Errorf("audit rows = %d, want 1", audits())
	}

	if err := run(secret); err != nil {
		t.Fatal(err)
	}
	if got := pems(); got[0] != after[0] || got[1] != after[1] || audits() != 1 {
		t.Error("second run changed something")
	}
	if strings.Contains(logs.String(), "PEM-") || strings.Contains(logs.String(), secret) {
		t.Errorf("logs contain key material: %s", logs.String())
	}
}
