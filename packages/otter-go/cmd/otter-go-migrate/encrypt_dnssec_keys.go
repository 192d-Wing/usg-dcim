package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

const (
	encryptKeysCmd   = "encrypt-dnssec-keys"
	encryptKeysActor = "otter-go-migrate:encrypt-dnssec-keys"
)

type storedKey struct {
	ID  uuid.UUID
	Pem string
}

// runEncryptDnssecKeys encrypts every DNSSEC private key under the first
// key in secret: plaintext rows, and rows encrypted under one of the
// other listed keys (secret rotation).
//
// Everything happens in one transaction with an audit row. A key that
// can't be read stops the run with nothing changed; a repeat run is a
// no-op.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: SC-28(1) (Protection of Information at Rest) — converts stored private keys to ciphertext
// - NIST 800-53: SC-12 (Cryptographic Key Management) — re-encrypts under a new secret
// - NIST 800-53: AU-2 (Event Logging) — the conversion is recorded in audit_log
func runEncryptDnssecKeys(ctx context.Context, dsn, secret string, log *slog.Logger) error {
	secrets, err := auth.ParseFernetKey(secret)
	if err != nil {
		return fmt.Errorf("DCIM_DNS_DNSSEC_SECRET: %w", err)
	}
	if len(secrets.Keys) == 0 {
		return errors.New("DCIM_DNS_DNSSEC_SECRET is not set")
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	rows, err := tx.Query(ctx, `SELECT id, private_pem FROM dns_keys ORDER BY id FOR UPDATE`)
	if err != nil {
		return fmt.Errorf("read keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedKey])
	if err != nil {
		return fmt.Errorf("read keys: %w", err)
	}
	converted := 0
	for _, k := range keys {
		if secrets.Current(k.Pem) {
			continue
		}
		plain, err := secrets.Decrypt(k.Pem)
		if err != nil {
			return fmt.Errorf("key %s: %w", k.ID, err)
		}
		sealed, err := secrets.Encrypt(plain)
		if err != nil {
			return fmt.Errorf("key %s: %w", k.ID, err)
		}
		if _, err := tx.Exec(ctx, `UPDATE dns_keys SET private_pem = $2 WHERE id = $1`, k.ID, sealed); err != nil {
			return fmt.Errorf("key %s: %w", k.ID, err)
		}
		converted++
	}
	if converted > 0 {
		meta, err := json.Marshal(map[string]int{"converted": converted, "total": len(keys)})
		if err != nil {
			return err
		}
		actor, target := encryptKeysActor, "dns_key"
		if err := dbq.New(tx).InsertAuditLog(ctx, dbq.InsertAuditLogParams{
			ActorLabel: &actor, Action: "dns_key.encrypt_at_rest", TargetType: &target,
			Success: true, MetadataJson: meta,
		}); err != nil {
			return fmt.Errorf("audit: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	log.Info("encrypt_dnssec_keys_complete", "converted", converted, "total", len(keys))
	return nil
}
