-- LIR allocation engine + approval / rejection + allocation reads.
--
-- Approval flow: the handler reads pool source supernets + existing
-- allocations, runs the Go carver to pick a free prefix, then calls
-- ApproveLirRequest — a single CTE-based statement that atomically
-- (a) inserts the tenant Supernet in the landing fabric, (b) inserts
-- the LirAllocation row linking pool → tenant, and (c) flips the
-- request to 'approved'. The whole statement rolls back as a unit if
-- any CHECK / FK fails — no separate transaction infrastructure
-- needed for the writes.
--
-- Concurrency note: no constraint stops two allocations from
-- overlapping, so approvals run one at a time. The handler does all of
-- the above in one transaction that starts with LockLirApprovals.

-- name: GetLandingFabric :one
-- Looks up the system-managed fabric where new tenant allocations
-- land. Migration 0065 seeded a row with slug 'lir-unassigned' + its
-- default VRF; the approval handler reads both IDs in one round-trip
-- so it can stamp them on the new tenant Supernet.
SELECT f.id AS fabric_id, v.id AS default_vrf_id
FROM fabrics f
JOIN vrfs v ON v.fabric_id = f.id AND v.is_default = TRUE
WHERE f.slug = sqlc.arg(slug)::text;

-- name: LockLirApprovals :exec
-- First step of an approval, in its transaction; held until that ends.
-- One lock for all pools, because the sources of two pools can overlap.
-- The transaction must be READ COMMITTED: the reads after the lock then
-- see what the approval before it committed.
SELECT pg_advisory_xact_lock(hashtextextended('lir.approve', 0));

-- name: ListPoolSupernetsForCarve :many
-- Source supernets the carver iterates over, ordered by network
-- address so first-fit picks the lowest-numbered free range. Only
-- supernets actually attached to the pool are returned.
SELECT id, (host(prefix) || '/' || masklen(prefix))::text AS prefix
FROM supernets
WHERE lir_pool_id = sqlc.arg(pool_id)::uuid
ORDER BY prefix;

-- name: ListAllocatedPrefixesInPool :many
-- Prefixes the carver must avoid, for each source supernet of the pool.
-- A range is taken while its allocation is not returned or the tenant's
-- supernet still exists (returned before migration 00072 and not deleted
-- since). Compared by range within the fabric and VRF, not by pool: a
-- source can move to another pool, and sources can overlap.
--
-- POAM: a public range entered as a source in two VRFs can be given out
-- twice. Private ranges may repeat there, and nothing tells the two apart.
-- POAM: subnets and supernets made in IPAM under a source, without an
-- allocation, do not count as taken.
SELECT src.id AS pool_supernet_id,
       (host(a.prefix) || '/' || masklen(a.prefix))::text AS prefix
FROM supernets src
JOIN supernets origin ON origin.fabric_id = src.fabric_id AND origin.vrf_id = src.vrf_id
                     AND origin.prefix && src.prefix
JOIN lir_allocations a ON a.pool_supernet_id = origin.id AND a.prefix && src.prefix
WHERE src.lir_pool_id = sqlc.arg(pool_id)::uuid
  AND (a.status <> 'returned'
       OR EXISTS (SELECT 1 FROM supernets t WHERE t.id = a.tenant_supernet_id));

-- name: ApproveLirRequest :one
-- The atomic CTE: insert tenant Supernet → insert LirAllocation →
-- flip request to approved. Single statement = atomic by Postgres
-- semantics; partial state cannot escape the network round-trip.
--
-- Named args (sqlc.arg / sqlc.narg):
--   request_id            (request being approved)
--   decided_by_user_id    (NIC operator's principal subject)
--   decision_notes        (optional, nullable)
--   approved_pool_id      (the pool the NIC approved into; may
--                          differ from request.pool_id)
--   pool_supernet_id      (the pool source supernet that gets carved)
--   organization_id       (tenant — denormalized off the request)
--   prefix                (the carved CIDR, as text — cast to cidr)
--   landing_fabric_id     (where the new tenant Supernet lives)
--   landing_vrf_id        (default VRF on the landing fabric)
--   supernet_purpose      (nullable — from pool default or request)
--   arin_initial_status   ('none' when pool has no ARIN handle,
--                          'pending' when it does — handler decides)
--
-- IMPORTANT: PostgreSQL data-modifying CTEs in WITH always execute
-- regardless of whether their RETURNING is consumed downstream. To
-- prevent leaking an orphan Supernet + LirAllocation when the request
-- raced out of pending, the INSERTs MUST be chained off
-- `updated_request` so they yield zero rows when the UPDATE missed.
-- That's why new_supernet uses `INSERT ... SELECT ... FROM
-- updated_request` instead of `INSERT ... VALUES (...)`.
WITH updated_request AS (
    UPDATE lir_requests
    SET status = 'approved',
        decided_at = NOW(),
        decided_by_user_id = sqlc.arg(decided_by_user_id)::uuid,
        decision_notes = sqlc.narg(decision_notes)::text,
        approved_pool_id = sqlc.arg(approved_pool_id)::uuid,
        updated_at = NOW()
    WHERE id = sqlc.arg(request_id)::uuid AND status = 'pending_approval'
    RETURNING id, organization_id, requester_user_id, pool_id, site_id,
              ip_family, prefix_length, purpose, classification, justification,
              status, submitted_at, decided_at, decided_by_user_id,
              decision_notes, approved_pool_id, created_at, updated_at
),
new_supernet AS (
    INSERT INTO supernets (
        id, fabric_id, vrf_id, prefix,
        owner_organization_id, purpose,
        created_at, updated_at
    )
    SELECT
        gen_random_uuid(),
        sqlc.arg(landing_fabric_id)::uuid, sqlc.arg(landing_vrf_id)::uuid,
        sqlc.arg(prefix)::cidr,
        sqlc.arg(organization_id)::uuid, sqlc.narg(supernet_purpose)::text,
        NOW(), NOW()
    FROM updated_request
    RETURNING id, (host(prefix) || '/' || masklen(prefix))::text AS prefix
),
new_allocation AS (
    INSERT INTO lir_allocations (
        id, request_id, organization_id, pool_id, pool_supernet_id,
        tenant_supernet_id, prefix, allocated_at, allocated_by_user_id,
        status, arin_status, arin_attempts, created_at, updated_at
    )
    SELECT
        gen_random_uuid(), sqlc.arg(request_id)::uuid,
        sqlc.arg(organization_id)::uuid, sqlc.arg(approved_pool_id)::uuid,
        sqlc.arg(pool_supernet_id)::uuid,
        new_supernet.id, sqlc.arg(prefix)::cidr, NOW(),
        sqlc.arg(decided_by_user_id)::uuid,
        'active', sqlc.arg(arin_initial_status)::text, 0, NOW(), NOW()
    FROM new_supernet
    RETURNING id, request_id, organization_id, pool_id, pool_supernet_id,
              tenant_supernet_id,
              (host(prefix) || '/' || masklen(prefix))::text AS prefix,
              allocated_at, allocated_by_user_id, status,
              return_requested_at, return_requested_by_user_id, return_reason,
              returned_at, returned_by_user_id,
              arin_status, arin_net_handle, arin_last_attempt_at,
              arin_last_error, arin_attempts,
              created_at, updated_at
)
SELECT
    -- LirRequest columns (18) from updated_request
    ur.id, ur.organization_id, ur.requester_user_id, ur.pool_id, ur.site_id,
    ur.ip_family, ur.prefix_length, ur.purpose, ur.classification, ur.justification,
    ur.status, ur.submitted_at, ur.decided_at, ur.decided_by_user_id,
    ur.decision_notes, ur.approved_pool_id, ur.created_at, ur.updated_at,
    -- LirAllocation columns (22) from new_allocation
    na.id, na.request_id, na.organization_id, na.pool_id, na.pool_supernet_id,
    na.tenant_supernet_id, na.prefix,
    na.allocated_at, na.allocated_by_user_id, na.status,
    na.return_requested_at, na.return_requested_by_user_id, na.return_reason,
    na.returned_at, na.returned_by_user_id,
    na.arin_status, na.arin_net_handle, na.arin_last_attempt_at,
    na.arin_last_error, na.arin_attempts,
    na.created_at, na.updated_at
FROM updated_request ur, new_allocation na;

-- name: RejectLirRequest :one
-- Atomic check-and-flip same shape as cancel — only matches pending.
UPDATE lir_requests
SET status = 'rejected',
    decided_at = NOW(),
    decided_by_user_id = sqlc.arg(decided_by_user_id)::uuid,
    decision_notes = sqlc.arg(reason)::text,
    updated_at = NOW()
WHERE id = sqlc.arg(id) AND status = 'pending_approval'
RETURNING id, organization_id, requester_user_id, pool_id, site_id,
          ip_family, prefix_length, purpose, classification, justification,
          status, submitted_at, decided_at, decided_by_user_id,
          decision_notes, approved_pool_id, created_at, updated_at;

-- name: GetLirAllocation :one
SELECT id, request_id, organization_id, pool_id, pool_supernet_id,
       tenant_supernet_id,
       (host(prefix) || '/' || masklen(prefix))::text AS prefix,
       allocated_at, allocated_by_user_id, status,
       return_requested_at, return_requested_by_user_id, return_reason,
       returned_at, returned_by_user_id,
       arin_status, arin_net_handle, arin_last_attempt_at,
       arin_last_error, arin_attempts,
       created_at, updated_at
FROM lir_allocations
WHERE id = $1;

-- name: ListLirAllocations :many
-- Org-scope filter mirrors the request listing pattern.
SELECT id, request_id, organization_id, pool_id, pool_supernet_id,
       tenant_supernet_id,
       (host(prefix) || '/' || masklen(prefix))::text AS prefix,
       allocated_at, allocated_by_user_id, status,
       return_requested_at, return_requested_by_user_id, return_reason,
       returned_at, returned_by_user_id,
       arin_status, arin_net_handle, arin_last_attempt_at,
       arin_last_error, arin_attempts,
       created_at, updated_at
FROM lir_allocations
WHERE (sqlc.narg(scope_org_ids)::uuid[] IS NULL
       OR organization_id = ANY(sqlc.narg(scope_org_ids)::uuid[]))
  AND (sqlc.narg(status_filter)::text IS NULL OR status = sqlc.narg(status_filter)::text)
ORDER BY allocated_at DESC, id DESC
LIMIT $1 OFFSET $2;

-- name: CountLirAllocations :one
SELECT count(*)::bigint
FROM lir_allocations
WHERE (sqlc.narg(scope_org_ids)::uuid[] IS NULL
       OR organization_id = ANY(sqlc.narg(scope_org_ids)::uuid[]))
  AND (sqlc.narg(status_filter)::text IS NULL OR status = sqlc.narg(status_filter)::text);
