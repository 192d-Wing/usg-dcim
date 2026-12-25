-- name: ListCollectors :many
SELECT id, site_id, name, version, mtls_fingerprint,
       status::text AS status, capabilities AS capabilities,
       last_seen_at, last_ingest_at, buffered_samples, enabled,
       config_overrides, created_at, updated_at
FROM collectors
WHERE (sqlc.narg(site_id)::uuid IS NULL OR site_id = sqlc.narg(site_id))
  AND (sqlc.narg(status)::text  IS NULL OR status::text = sqlc.narg(status))
  AND (sqlc.narg(scope_site_ids)::uuid[] IS NULL OR site_id = ANY(sqlc.narg(scope_site_ids)::uuid[]))
ORDER BY created_at DESC
LIMIT $1 OFFSET $2;

-- name: CountCollectors :one
SELECT count(*)::bigint FROM collectors
WHERE (sqlc.narg(site_id)::uuid IS NULL OR site_id = sqlc.narg(site_id))
  AND (sqlc.narg(status)::text  IS NULL OR status::text = sqlc.narg(status))
  AND (sqlc.narg(scope_site_ids)::uuid[] IS NULL OR site_id = ANY(sqlc.narg(scope_site_ids)::uuid[]));

-- name: GetCollector :one
SELECT id, site_id, name, version, mtls_fingerprint,
       status::text AS status, capabilities AS capabilities,
       last_seen_at, last_ingest_at, buffered_samples, enabled,
       config_overrides, created_at, updated_at
FROM collectors
WHERE id = $1;

-- name: GetCollectorByEnrollmentToken :one
-- Resolves an enroll_ token to its collector. Disabled and decommissioned
-- collectors do not match, nor does a token that was not used within an
-- hour of enrollment. heron runs the same query; keep them in step.
SELECT id, site_id, (enrollment_activated_at IS NOT NULL)::bool AS activated
FROM collectors
WHERE enrollment_token_hash = sqlc.arg(token_hash)::text
  AND enabled
  AND status <> 'decommissioned'
  AND (enrollment_activated_at IS NOT NULL OR created_at > NOW() - INTERVAL '1 hour');

-- name: ActivateCollectorToken :exec
UPDATE collectors SET enrollment_activated_at = NOW()
WHERE id = $1 AND enrollment_activated_at IS NULL;

-- name: ListAssetIDsInSite :many
SELECT id FROM assets
WHERE site_id = sqlc.arg(site_id) AND id = ANY(sqlc.arg(asset_ids)::uuid[]);
