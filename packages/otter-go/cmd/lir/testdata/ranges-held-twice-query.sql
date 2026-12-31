-- Ranges held twice. Two ranges overlap only if one contains the other, so
-- each is looked up under its own prefix and every shorter one in use.
WITH held AS MATERIALIZED (
    SELECT a.id, a.organization_id, a.prefix, a.status, src.vrf_id
    FROM lir_allocations a JOIN supernets src ON src.id = a.pool_supernet_id
    WHERE a.status <> 'returned'
       OR EXISTS (SELECT 1 FROM supernets t WHERE t.id = a.tenant_supernet_id)),
lengths AS (SELECT DISTINCT family(prefix) AS family, masklen(prefix) AS length FROM held),
pairs AS (
    SELECT least(i.id, o.id) AS id_1, greatest(i.id, o.id) AS id_2
    FROM held i
    JOIN lengths l ON l.family = family(i.prefix) AND l.length <= masklen(i.prefix)
    JOIN held o ON o.vrf_id = i.vrf_id AND o.prefix = set_masklen(i.prefix, l.length)
    WHERE l.length < masklen(i.prefix) OR o.id < i.id)
SELECT x.id AS allocation_1, x.organization_id AS organization_1, x.prefix AS prefix_1, x.status AS status_1,
       y.id AS allocation_2, y.organization_id AS organization_2, y.prefix AS prefix_2, y.status AS status_2
FROM pairs p JOIN held x ON x.id = p.id_1 JOIN held y ON y.id = p.id_2;
