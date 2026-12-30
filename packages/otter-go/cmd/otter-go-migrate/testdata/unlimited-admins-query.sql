SELECT 'user ' || u.email AS who, u.last_login_at
FROM user_roles ur
JOIN users u ON u.id = ur.user_id AND u.is_active
JOIN roles r ON r.id = ur.role_id
WHERE r.permission_codes::jsonb ? '*'
  AND (NOT EXISTS (SELECT 1 FROM role_scopes s WHERE s.assignment_id = ur.id)
       OR EXISTS (SELECT 1 FROM role_scopes s WHERE s.assignment_id = ur.id AND s.scope_type::text = 'global'))
UNION
SELECT 'identity provider role ' || m.idp_role, NULL
FROM oidc_role_mappings m
JOIN roles r ON r.id = m.dcim_role_id
WHERE r.permission_codes::jsonb ? '*'
  AND (m.scope_dimension::text = 'global' OR (m.scope_dimension IS NULL AND COALESCE(m.scope_target, '') = ''))
ORDER BY who;
