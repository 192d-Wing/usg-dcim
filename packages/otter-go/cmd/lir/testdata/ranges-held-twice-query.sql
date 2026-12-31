-- Ranges held twice. Two ranges overlap only if one contains the other, so
-- each range is listed under its own prefix and every shorter length in use,
-- and sorting brings it together with the ranges that contain it. There is no
-- join between ranges: right after an upgrade or a bulk load the statistics
-- can be wrong, and such a join then takes minutes.
WITH lengths AS MATERIALIZED (
    SELECT DISTINCT family(prefix) AS family, masklen(prefix) AS length FROM lir_allocations),
ranges AS (
    SELECT a, l.length = masklen(a.prefix) AS own,
           array_agg(a) FILTER (WHERE l.length = masklen(a.prefix))
               OVER (PARTITION BY src.vrf_id, set_masklen(a.prefix, l.length)) AS holders
    FROM lir_allocations a
    JOIN supernets src ON src.id = a.pool_supernet_id
    JOIN lengths l ON l.family = family(a.prefix) AND l.length <= masklen(a.prefix)
    WHERE a.status <> 'returned'
       OR EXISTS (SELECT 1 FROM supernets t WHERE t.id = a.tenant_supernet_id))
SELECT (x.a).id AS allocation_1, (x.a).organization_id AS organization_1, (x.a).prefix AS prefix_1, (x.a).status AS status_1,
       y.id AS allocation_2, y.organization_id AS organization_2, y.prefix AS prefix_2, y.status AS status_2
FROM ranges x CROSS JOIN LATERAL unnest(x.holders) AS y
WHERE NOT x.own OR y.id < (x.a).id;
