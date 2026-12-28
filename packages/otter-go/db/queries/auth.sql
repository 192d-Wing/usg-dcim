-- name: GetUser :one
SELECT *
FROM users
WHERE id = $1;

-- name: GetUserByEmail :one
SELECT *
FROM users
WHERE email = $1;

-- name: GetUserCapabilities :many
-- Permission codes granted to a user by their assigned roles. The
-- ABAC scope_dimension on role_scopes is intentionally ignored here
-- (treated as global for PR 35); PR 36 will refine this to a per-
-- capability scope set.
SELECT DISTINCT jsonb_array_elements_text(r.permission_codes::jsonb) AS code
FROM user_roles ur
JOIN roles r ON r.id = ur.role_id
WHERE ur.user_id = $1;

-- name: GetIdpRoleScopedCapabilities :many
-- One row per (mapping, capability code) for the role names an identity
-- provider asserted, with the mapping's scope resolved to the form
-- role_scopes uses: a UUID, or a literal enclave or classification.
--
-- An empty scope_type, or 'global', means no limit. Any other scope_type
-- with an empty target_id could not be resolved and must match nothing.
-- That covers a target that names no row, or more than one (site codes
-- are unique only within a region), and a target without a dimension.
--
-- CountScopeTargetMatches (admin.sql) checks targets when a mapping is
-- saved. Keep the two in step.
WITH mappings AS MATERIALIZED (
    SELECT m.dcim_role_id,
           CASE WHEN m.scope_dimension IS NULL AND m.scope_target <> '' THEN 'invalid'
                ELSE COALESCE(m.scope_dimension::text, '') END AS scope_type,
           COALESCE(CASE m.scope_dimension::text
               WHEN 'region' THEN (SELECT min(x.id::text) FROM regions x
                   WHERE x.code = m.scope_target OR x.id::text = lower(m.scope_target) HAVING count(*) = 1)
               WHEN 'site' THEN (SELECT min(x.id::text) FROM sites x
                   WHERE x.code = m.scope_target OR x.id::text = lower(m.scope_target) HAVING count(*) = 1)
               WHEN 'site_group' THEN (SELECT min(x.id::text) FROM site_groups x
                   WHERE x.name = m.scope_target OR x.id::text = lower(m.scope_target) HAVING count(*) = 1)
               WHEN 'organization' THEN (SELECT min(x.id::text) FROM organizations x
                   WHERE x.name = m.scope_target OR x.id::text = lower(m.scope_target) HAVING count(*) = 1)
               WHEN 'fabric' THEN (SELECT min(x.id::text) FROM fabrics x
                   WHERE x.slug = m.scope_target OR x.id::text = lower(m.scope_target) HAVING count(*) = 1)
               WHEN 'enclave' THEN m.scope_target
               WHEN 'classification' THEN m.scope_target
           END, '') AS target_id
    FROM oidc_role_mappings m
    WHERE m.idp_role = ANY(sqlc.arg(idp_roles)::text[])
)
SELECT jsonb_array_elements_text(r.permission_codes::jsonb) AS code,
       mappings.scope_type::text AS scope_type,
       mappings.target_id::text AS target_id
FROM mappings
JOIN roles r ON r.id = mappings.dcim_role_id;

-- name: IsJtiRevoked :one
-- Returns true if the JTI has been revoked (and not yet pruned past
-- expires_at). Used on every authenticated request.
SELECT EXISTS (
    SELECT 1 FROM revoked_jtis
    WHERE jti = $1
      AND expires_at > NOW()
)::bool AS revoked;
