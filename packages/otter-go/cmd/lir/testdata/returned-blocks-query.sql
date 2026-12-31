-- Returned, but the block is still there.
SELECT a.id AS allocation, o.name AS organization, a.prefix, a.returned_at, s.id AS supernet,
       f.name AS fabric,
       (SELECT count(*) FROM subnets n WHERE n.supernet_id = s.id) AS subnets,
       (SELECT count(*) FROM supernets c WHERE c.parent_supernet_id = s.id) AS child_supernets
FROM lir_allocations a
JOIN organizations o ON o.id = a.organization_id
JOIN supernets s ON s.id = a.tenant_supernet_id
JOIN fabrics f ON f.id = s.fabric_id
WHERE a.status = 'returned' ORDER BY a.returned_at;
