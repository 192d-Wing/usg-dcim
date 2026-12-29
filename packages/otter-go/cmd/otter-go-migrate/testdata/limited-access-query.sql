WITH needed(code, is_pool, is_view, is_org_change) AS (VALUES
    ('lir:pools:create', true, false, false),
    ('lir:pools:update', true, false, false),
    ('lir:pools:delete', true, false, false),
    ('inventory:organizations:create', false, false, true),
    ('inventory:organizations:update', false, true, true),
    ('inventory:organizations:delete', false, false, true),
    ('inventory:organizations:read', false, true, false),
    ('lir:requests:create', false, true, false),
    ('lir:requests:read', false, true, false),
    ('lir:allocations:read', false, true, false),
    ('nicreg:requests:create', false, true, false),
    ('nicreg:requests:read', false, true, false),
    ('routing:asns:read', false, true, false),
    ('admin:users:update', false, true, false)
),
scopes AS (
    SELECT s.assignment_id,
           bool_or(s.scope_type::text = 'global') AS is_global,
           bool_or(s.scope_type::text <> 'global' AND COALESCE(s.target_id, '') = '') AS no_target,
           array_agg(o.name::text) FILTER (WHERE o.id IS NOT NULL) AS own
    FROM role_scopes s
    LEFT JOIN organizations o ON s.scope_type::text = 'organization' AND o.id =
        CASE WHEN s.target_id ~* '^([0-9a-f]{32}|(urn:uuid:)?[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|\{[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\})$'
             THEN replace(lower(s.target_id), 'urn:uuid:', '')::uuid END
    GROUP BY s.assignment_id
),
grants(who, role_id, unlimited, no_target, own) AS (
    SELECT 'user ' || u.email, ur.role_id, COALESCE(s.is_global, true), COALESCE(s.no_target, false), s.own
    FROM user_roles ur
    JOIN users u ON u.id = ur.user_id AND u.is_active
    LEFT JOIN scopes s ON s.assignment_id = ur.id
    UNION ALL
    SELECT 'identity provider role ' || m.idp_role, m.dcim_role_id,
           COALESCE(m.scope_dimension::text = 'global', COALESCE(m.scope_target, '') = ''), false,
           ARRAY(SELECT min(o.name)::text FROM organizations o
                 WHERE m.scope_dimension::text = 'organization'
                   AND (o.name = m.scope_target OR o.id::text = lower(m.scope_target))
                 HAVING count(*) = 1)
    FROM oidc_role_mappings m
),
role_codes AS (
    SELECT DISTINCT r.id AS role_id, n.*
    FROM roles r
    CROSS JOIN LATERAL jsonb_array_elements_text(r.permission_codes::jsonb) c(pattern)
    CROSS JOIN LATERAL string_to_array(c.pattern, ':') p(part)
    JOIN needed n ON c.pattern = '*'
        OR (cardinality(p.part) = 3 AND p.part[1] IN ('*', split_part(n.code, ':', 1))
            AND p.part[2] IN ('*', split_part(n.code, ':', 2)) AND p.part[3] IN ('*', split_part(n.code, ':', 3)))
    WHERE r.id IN (SELECT role_id FROM grants)
),
held AS (
    SELECT g.who, c.code, c.is_pool, c.is_view, c.is_org_change,
           bool_or(g.unlimited OR g.no_target) AS unlimited,
           NOT bool_or(g.unlimited) AND bool_or(g.no_target) AS by_mistake
    FROM grants g JOIN role_codes c USING (role_id)
    GROUP BY g.who, c.code, c.is_pool, c.is_view, c.is_org_change
),
summary AS (
    SELECT who,
           string_agg(code, ', ' ORDER BY code) FILTER (WHERE is_pool AND NOT unlimited) AS pools_lost,
           string_agg(code, ', ' ORDER BY code) FILTER (WHERE is_org_change AND NOT unlimited) AS org_changes_limited,
           bool_or(is_view AND unlimited) AS sees_all,
           bool_or(by_mistake) AS by_mistake
    FROM held GROUP BY who
),
visible AS (
    SELECT g.who, 'only: ' || string_agg(DISTINCT o.name, ', ') AS names
    FROM grants g CROSS JOIN LATERAL unnest(g.own) o(name)
    WHERE g.role_id IN (SELECT role_id FROM role_codes WHERE is_view)
    GROUP BY g.who
),
result AS (
    SELECT w.who, s.pools_lost AS pool_changes_lost, s.org_changes_limited AS organization_changes_limited,
           CASE WHEN s.sees_all THEN 'all' ELSE COALESCE(v.names, 'NONE') END
             || CASE WHEN s.by_mistake THEN '; UNLIMITED by a scope without a target' ELSE '' END AS organizations_seen
    FROM (SELECT DISTINCT who FROM grants) w
    LEFT JOIN summary s USING (who)
    LEFT JOIN visible v USING (who)
)
SELECT * FROM result
WHERE pool_changes_lost IS NOT NULL OR organization_changes_limited IS NOT NULL OR organizations_seen <> 'all'
ORDER BY who;
