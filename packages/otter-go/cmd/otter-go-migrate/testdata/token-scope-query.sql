SELECT t.name, u.email AS owner, t.scope_json::text AS scope_json, t.created_at, t.expires_at, t.last_used_at
FROM api_tokens t
JOIN users u ON u.id = t.owner_user_id
WHERE t.scope_json::jsonb NOT IN ('{}', '[]', 'null') AND NOT t.revoked
ORDER BY u.email, t.name;
