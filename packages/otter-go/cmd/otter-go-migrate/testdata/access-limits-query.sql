WITH needed(code, kind) AS (VALUES
    ('lir:requests:approve', 'decision'),
    ('lir:requests:reject', 'decision'),
    ('lir:allocations:return-confirm', 'decision'),
    ('lir:allocations:arin-retry', 'decision'),
    ('nicreg:requests:approve', 'decision'),
    ('nicreg:requests:reject', 'decision'),
    ('inventory:organizations:update', 'change'),
    ('inventory:sites:update', 'change'),
    -- Here a limited role for exactly this capability comes before a wider one.
    ('inventory:sites:create', 'exact first'),
    ('lir:requests:create', 'exact first')
),
scopes AS (
    SELECT assignment_id,
           bool_or(scope_type::text = 'global') AS is_global,
           bool_or(scope_type::text <> 'global' AND COALESCE(target_id, '') = '') AS no_target,
           bool_or(CASE WHEN scope_type::text IN ('organization', 'enclave', 'classification') THEN COALESCE(target_id, '') <> ''
                        ELSE COALESCE(target_id, '') ~* '^([0-9a-f]{32}|(urn:uuid:)?[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|\{[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\})$' END) AS counts
    FROM role_scopes GROUP BY assignment_id
),
grants(who, user_id, role_id, unlimited, counts, broken) AS (
    SELECT 'user ' || u.email, u.id, ur.role_id, COALESCE(s.is_global, true), COALESCE(s.is_global OR s.counts, true),
           CASE WHEN s.no_target AND NOT s.is_global THEN
                r.name || CASE WHEN s.counts THEN ': only its other limits' ELSE ': nothing left' END END
    FROM user_roles ur
    JOIN users u ON u.id = ur.user_id AND u.is_active
    JOIN roles r ON r.id = ur.role_id
    LEFT JOIN scopes s ON s.assignment_id = ur.id
    UNION ALL
    SELECT 'identity provider role ' || m.idp_role, NULL, m.dcim_role_id,
           COALESCE(m.scope_dimension::text = 'global', COALESCE(m.scope_target, '') = ''), true, NULL
    FROM oidc_role_mappings m
),
role_codes AS (
    SELECT DISTINCT r.id AS role_id, n.*, CASE c.pattern WHEN n.code THEN 1 WHEN '*' THEN 2 ELSE 3 END AS place
    FROM roles r
    CROSS JOIN LATERAL jsonb_array_elements_text(r.permission_codes::jsonb) c(pattern)
    CROSS JOIN LATERAL string_to_array(c.pattern, ':') p(part)
    JOIN needed n ON c.pattern = '*'
        OR (cardinality(p.part) = 3 AND p.part[1] IN ('*', split_part(n.code, ':', 1))
            AND p.part[2] IN ('*', split_part(n.code, ':', 2)) AND p.part[3] IN ('*', split_part(n.code, ':', 3)))
),
ranked AS (
    SELECT g.who, c.code, c.kind, g.unlimited, x.place, min(x.place) OVER (PARTITION BY g.who, c.code) AS first_place
    FROM grants g JOIN role_codes c USING (role_id)
    CROSS JOIN LATERAL (SELECT CASE WHEN c.kind <> 'exact first' OR g.user_id IS NULL THEN 0
                                    WHEN g.counts THEN c.place ELSE 9 END) x(place)
),
limited AS (
    SELECT who, code, kind FROM ranked
    WHERE place = first_place
    GROUP BY who, code, kind
    HAVING NOT bool_or(unlimited)
),
result AS (
    SELECT w.who, w.roles_without_target,
           (SELECT string_agg(code, ', ' ORDER BY code) FROM limited l WHERE l.who = w.who AND kind = 'decision') AS decisions_lost,
           (SELECT string_agg(code, ', ' ORDER BY code) FROM limited l WHERE l.who = w.who AND kind <> 'decision') AS changes_limited,
           (SELECT string_agg(t.name, ', ' ORDER BY t.name) FROM api_tokens t
            WHERE t.owner_user_id = w.user_id AND NOT t.revoked
              AND (t.expires_at IS NULL OR t.expires_at > now())) AS api_tokens
    FROM (SELECT who, user_id, string_agg(broken, ', ' ORDER BY broken) AS roles_without_target
          FROM grants GROUP BY who, user_id) w
)
SELECT * FROM result
WHERE roles_without_target IS NOT NULL OR decisions_lost IS NOT NULL OR changes_limited IS NOT NULL
ORDER BY who;
