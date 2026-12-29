SELECT u.email, r.name AS dcim_role, s.scope_type, s.target_id AS current_target, o.id AS organization_id,
       CASE WHEN COALESCE(s.target_id, '') = '' THEN 'no target: the role is unlimited'
            ELSE 'not the ID of an organization: matches nothing' END AS problem
FROM role_scopes s
JOIN user_roles ur ON ur.id = s.assignment_id
JOIN users u ON u.id = ur.user_id
JOIN roles r ON r.id = ur.role_id
LEFT JOIN organizations o ON s.scope_type::text = 'organization' AND o.name = s.target_id
WHERE (s.scope_type::text <> 'global' AND COALESCE(s.target_id, '') = '')
   OR (s.scope_type::text = 'organization' AND NOT EXISTS (
       SELECT 1 FROM organizations x WHERE x.id =
           CASE WHEN s.target_id ~* '^([0-9a-f]{32}|(urn:uuid:)?[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|\{[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\})$'
                THEN replace(lower(s.target_id), 'urn:uuid:', '')::uuid END))
ORDER BY u.email, r.name;
