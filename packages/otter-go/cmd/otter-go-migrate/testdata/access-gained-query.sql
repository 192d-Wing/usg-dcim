WITH decisions(code) AS (VALUES
    ('lir:requests:approve'), ('lir:requests:reject'),
    ('lir:allocations:return-confirm'), ('lir:allocations:arin-retry'),
    ('nicreg:requests:approve'), ('nicreg:requests:reject')
),
scopes AS (
    SELECT assignment_id,
           bool_or(scope_type::text = 'global') AS is_global,
           bool_or(scope_type::text <> 'global' AND COALESCE(target_id, '') = '') AS no_target,
           bool_or(CASE WHEN scope_type::text IN ('organization', 'enclave', 'classification') THEN COALESCE(target_id, '') <> ''
                        ELSE COALESCE(target_id, '') ~* '^([0-9a-f]{32}|(urn:uuid:)?[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|\{[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\})$' END) AS counts
    FROM role_scopes GROUP BY assignment_id
),
held AS (
    SELECT ur.user_id, c.pattern, string_to_array(c.pattern, ':') AS parts,
           bool_or(COALESCE(s.is_global OR s.no_target, true)) AS was_unlimited,
           bool_or(COALESCE(s.is_global, true)) AS unlimited,
           bool_or(COALESCE(s.is_global OR s.counts, true)) AS counts,
           string_agg(DISTINCT r.name, ', ') AS roles
    FROM user_roles ur
    JOIN roles r ON r.id = ur.role_id
    CROSS JOIN LATERAL jsonb_array_elements_text(r.permission_codes::jsonb) c(pattern)
    LEFT JOIN scopes s ON s.assignment_id = ur.id
    GROUP BY ur.user_id, c.pattern
),
gained AS (
    -- A limit without a valid target hid every wider role.
    SELECT n.user_id, CASE n.pattern WHEN '*' THEN w.pattern ELSE n.pattern END AS code, n.roles AS limited_by, w.roles AS wider
    FROM held n
    JOIN held w ON w.user_id = n.user_id AND w.pattern <> n.pattern AND w.counts
    WHERE NOT n.was_unlimited AND NOT n.counts
      AND n.pattern NOT IN (SELECT code FROM decisions)
      AND CASE WHEN n.pattern = '*' THEN w.pattern LIKE '%*%'
               ELSE n.pattern NOT LIKE '%*%' AND (w.pattern = '*' OR (cardinality(w.parts) = cardinality(n.parts)
                    AND NOT EXISTS (SELECT 1 FROM unnest(w.parts, n.parts) p(wide, narrow) WHERE wide NOT IN ('*', narrow)))) END
    UNION ALL
    -- Decisions: a limited role, of the capability itself or else of *, came before an unlimited one.
    SELECT n.user_id, d.code, n.roles, w.roles
    FROM decisions d
    JOIN held n ON n.pattern IN (d.code, '*') AND NOT n.was_unlimited
    JOIN held w ON w.user_id = n.user_id AND w.pattern <> n.pattern AND w.unlimited
        AND (w.pattern = '*' OR (cardinality(w.parts) = 3
             AND NOT EXISTS (SELECT 1 FROM unnest(w.parts, string_to_array(d.code, ':')) p(wide, narrow) WHERE wide NOT IN ('*', narrow))))
    WHERE n.pattern = d.code
       OR NOT EXISTS (SELECT 1 FROM held x WHERE x.user_id = n.user_id AND x.pattern = d.code)
)
SELECT 'user ' || u.email AS who,
       string_agg(DISTINCT g.code, ', ') AS capabilities,
       string_agg(DISTINCT g.limited_by, ', ') AS limited_roles,
       string_agg(DISTINCT g.wider, ', ') AS wider_roles,
       (SELECT string_agg(t.name, ', ' ORDER BY t.name) FROM api_tokens t
        WHERE t.owner_user_id = u.id AND NOT t.revoked
          AND (t.expires_at IS NULL OR t.expires_at > now())) AS api_tokens
FROM gained g
JOIN users u ON u.id = g.user_id AND u.is_active
GROUP BY u.id, u.email
ORDER BY who;
