-- Returned, but the block is still there. LATERAL with OFFSET 0 looks each
-- supernet up by its ID, also when the statistics are wrong.
SELECT a.id AS allocation, o.name AS organization, a.prefix, a.returned_at, s.id AS supernet,
       f.name AS fabric,
       (SELECT count(*) FROM subnets n WHERE n.supernet_id = s.id) AS subnets,
       (SELECT count(*) FROM supernets c WHERE c.parent_supernet_id = s.id) AS child_supernets
FROM lir_allocations a
JOIN organizations o ON o.id = a.organization_id
CROSS JOIN LATERAL (SELECT id, fabric_id FROM supernets WHERE id = a.tenant_supernet_id OFFSET 0) s
JOIN fabrics f ON f.id = s.fabric_id
WHERE a.status = 'returned' ORDER BY a.returned_at;
