-- LIR (Local Internet Registry) queries — pools + pool↔supernet
-- linkage. Request submission / allocation engine queries land in a
-- separate file as those slices ship.
--
-- Schema is owned by Alembic migration 20260528_0065 in
-- packages/otter/src/dcim/migrations/. Keep this file aligned by
-- column list, types, and CHECK semantics whenever that migration
-- chain advances.

-- ===== Pools =====

-- name: ListLirPools :many
SELECT id, name, slug, description, ip_family, fabric_id,
       classification, min_prefix_length, max_prefix_length,
       default_supernet_purpose, arin_parent_net_handle,
       enabled, created_at, updated_at
FROM lir_pools
ORDER BY name
LIMIT $1 OFFSET $2;

-- name: CountLirPools :one
SELECT count(*)::bigint FROM lir_pools;

-- name: GetLirPool :one
SELECT id, name, slug, description, ip_family, fabric_id,
       classification, min_prefix_length, max_prefix_length,
       default_supernet_purpose, arin_parent_net_handle,
       enabled, created_at, updated_at
FROM lir_pools
WHERE id = $1;

-- name: CreateLirPool :one
INSERT INTO lir_pools (
    id, name, slug, description, ip_family, fabric_id,
    classification, min_prefix_length, max_prefix_length,
    default_supernet_purpose, arin_parent_net_handle,
    enabled, created_at, updated_at
)
VALUES (
    gen_random_uuid(), sqlc.arg(name), sqlc.arg(slug), sqlc.narg(description),
    sqlc.arg(ip_family)::smallint, sqlc.narg(fabric_id),
    sqlc.narg(classification), sqlc.arg(min_prefix_length)::smallint,
    sqlc.arg(max_prefix_length)::smallint,
    sqlc.narg(default_supernet_purpose), sqlc.narg(arin_parent_net_handle),
    COALESCE(sqlc.narg(enabled)::bool, TRUE), NOW(), NOW()
)
RETURNING id, name, slug, description, ip_family, fabric_id,
          classification, min_prefix_length, max_prefix_length,
          default_supernet_purpose, arin_parent_net_handle,
          enabled, created_at, updated_at;

-- name: UpdateLirPool :one
-- Partial update. The migration's CHECK ck_lir_pool_prefix_bounds
-- enforces min <= max and family-vs-prefix cap; the handler still
-- pre-validates so a bad PATCH gets a 422 instead of a 500.
-- ip_family is intentionally immutable — changing it would orphan
-- every allocation under the pool.
UPDATE lir_pools
SET name                     = COALESCE(sqlc.narg(name)::text, name),
    slug                     = COALESCE(sqlc.narg(slug)::text, slug),
    description              = CASE WHEN sqlc.arg(description_set)::bool
                                    THEN sqlc.narg(description)::text
                                    ELSE description END,
    fabric_id                = CASE WHEN sqlc.arg(fabric_set)::bool
                                    THEN sqlc.narg(fabric_id)::uuid
                                    ELSE fabric_id END,
    classification           = CASE WHEN sqlc.arg(classification_set)::bool
                                    THEN sqlc.narg(classification)::text
                                    ELSE classification END,
    min_prefix_length        = COALESCE(sqlc.narg(min_prefix_length)::smallint,
                                        min_prefix_length),
    max_prefix_length        = COALESCE(sqlc.narg(max_prefix_length)::smallint,
                                        max_prefix_length),
    default_supernet_purpose = CASE WHEN sqlc.arg(purpose_set)::bool
                                    THEN sqlc.narg(default_supernet_purpose)::text
                                    ELSE default_supernet_purpose END,
    arin_parent_net_handle   = CASE WHEN sqlc.arg(arin_set)::bool
                                    THEN sqlc.narg(arin_parent_net_handle)::text
                                    ELSE arin_parent_net_handle END,
    enabled                  = COALESCE(sqlc.narg(enabled)::bool, enabled),
    updated_at               = NOW()
WHERE id = $1
RETURNING id, name, slug, description, ip_family, fabric_id,
          classification, min_prefix_length, max_prefix_length,
          default_supernet_purpose, arin_parent_net_handle,
          enabled, created_at, updated_at;

-- name: LockLirPoolForDelete :one
-- First step of a pool delete, in its transaction. It waits for requests,
-- approvals and attaches that name the pool, and holds back new ones, so
-- the checks and the delete after it see them all.
SELECT name, slug FROM lir_pools WHERE id = $1 FOR UPDATE;

-- name: DeleteLirPool :one
-- Detaches the pool's source supernets, deletes the pool and returns the
-- number of pools deleted (0 or 1) and the ids of the supernets for the
-- audit row (ON DELETE SET NULL would not report them).
WITH detached AS (
    UPDATE supernets
    SET lir_pool_id = NULL, updated_at = NOW()
    WHERE lir_pool_id = sqlc.arg(pool_id)::uuid
    RETURNING id
),
deleted AS (
    DELETE FROM lir_pools WHERE id = sqlc.arg(pool_id)::uuid
    RETURNING id
)
SELECT (SELECT count(*) FROM deleted)::bigint AS deleted,
    ARRAY(SELECT id FROM detached ORDER BY id)::uuid[] AS detached_supernet_ids;

-- ===== Pool ↔ supernet linkage =====

-- name: CountAllocationsForPool :one
-- Refuses pool delete when allocations still reference it.
SELECT count(*)::bigint FROM lir_allocations WHERE pool_id = $1;

-- name: CountRequestsForPool :one
-- Refuses pool delete when requests still reference it, whatever their
-- status: decided and cancelled requests keep their pool.
SELECT count(*)::bigint
FROM lir_requests
WHERE pool_id = sqlc.arg(pool_id)::uuid OR approved_pool_id = sqlc.arg(pool_id)::uuid;

-- name: ListPoolSourceSupernets :many
-- Returns supernets attached to a pool. The CIDR is normalized via
-- host/masklen so the wire type stays a plain string (the existing
-- IPAM queries use the same pattern).
SELECT id, fabric_id, vrf_id, site_id,
       (host(prefix) || '/' || masklen(prefix))::text AS prefix,
       name, description, purpose,
       lir_pool_id, owner_organization_id,
       created_at, updated_at
FROM supernets
WHERE lir_pool_id = sqlc.arg(pool_id)::uuid
ORDER BY prefix, id
LIMIT sqlc.arg(result_limit) OFFSET sqlc.arg(result_offset);

-- name: CountPoolSourceSupernets :one
SELECT count(*)::bigint FROM supernets WHERE lir_pool_id = sqlc.arg(pool_id)::uuid;

-- name: ListAttachableSupernets :many
-- The supernets that can become a source of a pool with this family and
-- max_prefix_length: no pool, no owner, not in the landing fabric, and
-- large enough to give something out. Keep it in step with
-- validateAttachCandidate. scope_fabric_ids is as in ListSupernets: NULL =
-- no scope filter. strpos, unlike LIKE, has no wildcards to escape.
SELECT s.id,
       (host(s.prefix) || '/' || masklen(s.prefix))::text AS prefix,
       s.name, s.fabric_id, f.name AS fabric_name, v.name AS vrf_name
FROM supernets s
JOIN fabrics f ON f.id = s.fabric_id
JOIN vrfs v ON v.id = s.vrf_id
WHERE s.lir_pool_id IS NULL
  AND s.owner_organization_id IS NULL
  AND family(s.prefix) = sqlc.arg(ip_family)::smallint
  AND masklen(s.prefix) <= sqlc.arg(max_prefix_length)::smallint
  AND f.slug <> sqlc.arg(landing_fabric_slug)::text
  AND (sqlc.narg(scope_fabric_ids)::uuid[] IS NULL OR s.fabric_id = ANY(sqlc.narg(scope_fabric_ids)::uuid[]))
  AND (sqlc.arg(search)::text = ''
    OR strpos(host(s.prefix) || '/' || masklen(s.prefix), lower(sqlc.arg(search)::text)) > 0
    OR strpos(lower(s.name), lower(sqlc.arg(search)::text)) > 0
    OR strpos(lower(f.name), lower(sqlc.arg(search)::text)) > 0)
ORDER BY s.prefix, f.name, s.id
LIMIT sqlc.arg(result_limit) OFFSET sqlc.arg(result_offset);

-- name: CountAttachableSupernets :one
-- The filter of ListAttachableSupernets.
SELECT count(*)::bigint
FROM supernets s
JOIN fabrics f ON f.id = s.fabric_id
WHERE s.lir_pool_id IS NULL
  AND s.owner_organization_id IS NULL
  AND family(s.prefix) = sqlc.arg(ip_family)::smallint
  AND masklen(s.prefix) <= sqlc.arg(max_prefix_length)::smallint
  AND f.slug <> sqlc.arg(landing_fabric_slug)::text
  AND (sqlc.narg(scope_fabric_ids)::uuid[] IS NULL OR s.fabric_id = ANY(sqlc.narg(scope_fabric_ids)::uuid[]))
  AND (sqlc.arg(search)::text = ''
    OR strpos(host(s.prefix) || '/' || masklen(s.prefix), lower(sqlc.arg(search)::text)) > 0
    OR strpos(lower(s.name), lower(sqlc.arg(search)::text)) > 0
    OR strpos(lower(f.name), lower(sqlc.arg(search)::text)) > 0);

-- name: GetSupernetForLirAttach :one
-- Compact projection used by the attach handler: current pool, owner
-- (for the tenant-exclusion check), and prefix (for the family-match
-- check, derived from ":" in the host form).
SELECT id, lir_pool_id, owner_organization_id,
       (host(prefix) || '/' || masklen(prefix))::text AS prefix
FROM supernets
WHERE id = $1;

-- name: AttachSupernetToPool :exec
-- The migration's ck_supernet_lir_xor_owner CHECK rejects setting
-- lir_pool_id when owner_organization_id is non-null; the handler
-- pre-checks via GetSupernetForLirAttach so the user gets a 409 with
-- a clear message instead of an opaque constraint-violation 500.
UPDATE supernets
SET lir_pool_id = sqlc.arg(pool_id)::uuid, updated_at = NOW()
WHERE id = sqlc.arg(id);

-- name: DetachSupernetFromPool :exec
UPDATE supernets
SET lir_pool_id = NULL, updated_at = NOW()
WHERE id = sqlc.arg(id) AND lir_pool_id = sqlc.arg(pool_id)::uuid;

-- name: CountAllocationsForPoolSupernet :one
-- Refuses detach while LIVE allocations still trace back to this
-- pool supernet. Returned allocations are excluded: counting them
-- would permanently trap the supernet after any tenant has ever
-- returned. Where the block of a returned allocation is still there
-- (returned before migration 00072), ListAllocatedPrefixesInPool keeps
-- its range taken, also after the source moves to another pool.
SELECT count(*)::bigint
FROM lir_allocations
WHERE pool_supernet_id = $1 AND status != 'returned';
