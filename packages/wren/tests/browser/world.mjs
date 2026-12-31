// Made-up data for the flow checks: loaded into the in-memory API below, or
// into a real database by real.mjs.

const id = (kind, n) => `${String(kind).padStart(8, '0')}-0000-4000-8000-${String(n).padStart(12, '0')}`;
const day = (n, hour = 14) => new Date(Date.UTC(2026, 11, 26 - n, hour, 20)).toISOString();

export const ORG = { wing: id(1, 1), harbor: id(1, 2), range: id(1, 3) };
export const USER = { operator: id(2, 1), tenant: id(2, 2), reader: id(2, 3), limited: id(2, 4), nowhere: id(2, 5) };
export const POOL = { enterprise: id(3, 1), links: id(3, 2), site6: id(3, 3), retired: id(3, 4) };
export const NET = { enterprise1: id(4, 1), links: id(4, 3), site6: id(4, 4), spare4: id(4, 5), spare6: id(4, 6), spareLab: id(4, 7), child: id(4, 8), returning: id(4, 103) };
export const FABRIC = { landing: id(5, 1), campus: id(5, 2), lab: id(5, 3) };
export const VRF = { landing: id(6, 1), campusDefault: id(6, 2), campusMgmt: id(6, 3), labDefault: id(6, 4) };
export const REQ = { noPool: id(7, 1), links: id(7, 2), v6: id(7, 3), long: id(7, 4) };
export const ALLOC = { registered: id(8, 1), unknown: id(8, 2), returning: id(8, 3), queued: id(8, 4), returned: id(8, 5), internal: id(8, 6), returning2: id(8, 7), leftover: id(8, 8) };

/** The nth of `many`; the last one has waited longest. */
export const sensor = (n) => id(9, n - 1);

export const UNKNOWN = 'arin outcome unknown: the net may be registered, check ARIN before retrying: arin http 504: upstream request timeout';
const LONG = 'The new maintenance hangar opens in March and needs its own network for badge readers, cameras and building controls. These devices cannot share the office network. We expect 80 devices in the first year and up to 110 in the second, all in building 214 and the two gate houses.';

/**
 * `many` more pending requests, `blocks` more allocations and sources, `free`
 * more blocks to add to a pool; with `inUse`, the block Harbor returns still
 * has a child supernet.
 */
export function seed({ many = 0, blocks = 0, free = 0, inUse = false } = {}) {
  const pool = (key, name, slug, ip_family, min, max, more = {}) => ({
    id: POOL[key], name, slug, description: null, ip_family, fabric_id: null, classification: null,
    min_prefix_length: min, max_prefix_length: max, default_supernet_purpose: null, arin_parent_net_handle: null,
    enabled: true, created_at: day(60), updated_at: day(60), ...more,
  });
  const net = (nid, prefix, more = {}) => ({
    id: nid, fabric_id: FABRIC.campus, vrf_id: VRF.campusDefault, site_id: null, prefix, name: null,
    description: null, purpose: null, lir_pool_id: null, owner_organization_id: null, created_at: day(60), updated_at: day(60), ...more,
  });
  const request = (rid, organization_id, prefix_length, justification, n, more = {}) => ({
    id: rid, organization_id, requester_user_id: USER.tenant, pool_id: null, site_id: null, ip_family: 4, prefix_length,
    purpose: null, classification: null, justification, status: 'pending_approval', submitted_at: day(n), decided_at: null,
    decided_by_user_id: null, decision_notes: null, approved_pool_id: null, created_at: day(n), updated_at: day(n), ...more,
  });
  const requests = [
    request(REQ.noPool, ORG.wing, 27, 'Phones for the new operations desk', 0),
    request(REQ.links, ORG.harbor, 31, 'Link between the pier and the main switch room', 1, { pool_id: POOL.links, purpose: 'transit' }),
    request(REQ.v6, ORG.wing, 64, 'IPv6 trial on the guest network', 2, { ip_family: 6, pool_id: POOL.site6, purpose: 'data' }),
    request(REQ.long, ORG.range, 25, LONG, 3, { pool_id: POOL.enterprise, purpose: 'facilities' }),
    request(id(7, 5), ORG.wing, 25, 'Temporary training room', 9, {
      status: 'rejected', decided_at: day(8), decided_by_user_id: USER.operator, decision_notes: 'Use the existing training network, 198.51.100.64/26.',
    }),
    request(id(7, 6), ORG.wing, 28, 'Second printer network', 12, { status: 'cancelled' }),
  ];
  const supernets = [
    net(NET.enterprise1, '198.51.100.0/24', { lir_pool_id: POOL.enterprise, name: 'Enterprise block 1' }),
    net(id(4, 2), '203.0.113.0/24', { lir_pool_id: POOL.enterprise, name: 'Enterprise block 2' }),
    net(NET.links, '192.0.2.252/30', { lir_pool_id: POOL.links, name: 'Links' }),
    net(NET.site6, '2001:db8:40::/44', { lir_pool_id: POOL.site6, name: 'Site block' }),
    net(NET.spare4, '192.0.2.0/25', { name: 'Spare' }),
    net(NET.spare6, '2001:db8:80::/44', { name: 'Spare, IPv6' }),
    net(NET.spareLab, '192.0.2.0/25', { fabric_id: FABRIC.lab, vrf_id: VRF.labDefault }),
  ];
  const allocations = [];
  const allocate = (key, n, organization_id, prefix, from, pool_id, days, more = {}) => {
    const family = prefix.includes(':') ? 6 : 4;
    const rid = id(7, 100 + n);
    requests.push(request(rid, organization_id, Number(prefix.split('/')[1]), 'Approved earlier', days + 1, {
      ip_family: family, pool_id, status: 'approved', decided_at: day(days), decided_by_user_id: USER.operator, approved_pool_id: pool_id,
    }));
    supernets.push(net(id(4, 100 + n), prefix, { fabric_id: FABRIC.landing, vrf_id: VRF.landing, owner_organization_id: organization_id }));
    allocations.push({
      id: ALLOC[key] ?? id(8, 100 + n), request_id: rid, organization_id, pool_id, pool_supernet_id: from, tenant_supernet_id: id(4, 100 + n),
      prefix, allocated_at: day(days), allocated_by_user_id: USER.operator, status: 'active', return_requested_at: null,
      return_requested_by_user_id: null, return_reason: null, returned_at: null, returned_by_user_id: null, arin_status: 'none',
      arin_net_handle: null, arin_last_attempt_at: null, arin_last_error: null, arin_attempts: 0, created_at: day(days), updated_at: day(days), ...more,
    });
  };
  const asked = { status: 'return_requested', return_requested_at: day(1), return_requested_by_user_id: USER.tenant };
  allocate('registered', 1, ORG.wing, '198.51.100.0/27', NET.enterprise1, POOL.enterprise, 20, { arin_status: 'registered', arin_net_handle: 'NET-198-51-100-0-2', arin_attempts: 1 });
  allocate('unknown', 2, ORG.wing, '198.51.100.32/28', NET.enterprise1, POOL.enterprise, 6, { arin_status: 'failed', arin_attempts: 5, arin_last_error: UNKNOWN });
  allocate('returning', 3, ORG.harbor, '198.51.100.64/26', NET.enterprise1, POOL.enterprise, 30, { ...asked, return_reason: 'The pier office has closed', arin_status: 'registered', arin_net_handle: 'NET-198-51-100-64-1', arin_attempts: 1 });
  allocate('queued', 4, ORG.range, '198.51.100.128/27', NET.enterprise1, POOL.enterprise, 1, { arin_status: 'pending' });
  allocate('returned', 5, ORG.range, '198.51.100.160/28', NET.enterprise1, POOL.enterprise, 45, {
    status: 'returned', returned_at: day(3), returned_by_user_id: USER.operator, return_reason: 'Exercise over',
    arin_status: 'failed', arin_net_handle: 'NET-198-51-100-160-1', arin_attempts: 2, arin_last_error: 'arin http 503: service unavailable',
  });
  // A return deletes the tenant's supernet. The one of `leftover` below is still
  // there, as for blocks returned before that rule.
  supernets.pop();
  allocate('internal', 6, ORG.wing, '2001:db8:40::/64', NET.site6, POOL.site6, 15);
  allocate('returning2', 7, ORG.range, '198.51.100.176/28', NET.enterprise1, POOL.enterprise, 4, { ...asked, return_reason: 'Not needed', arin_status: 'pending' });
  // Returned before ARIN registered it: nothing is left to retry.
  allocate('leftover', 8, ORG.range, '198.51.100.224/28', NET.enterprise1, POOL.enterprise, 50, {
    status: 'returned', returned_at: day(2), returned_by_user_id: USER.operator, return_reason: 'Ordered twice',
    arin_status: 'failed', arin_attempts: 5, arin_last_error: 'allocation returned before its ARIN registration finished; it is not submitted again. If an earlier attempt reached ARIN, check there for a leftover net.',
  });
  if (inUse) {
    supernets.push(net(NET.child, '198.51.100.64/27', { fabric_id: FABRIC.landing, vrf_id: VRF.landing, owner_organization_id: ORG.harbor, parent_supernet_id: NET.returning }));
  }
  for (let n = 0; n < many; n++) requests.push(request(sensor(n + 1), ORG.range, 29, `Sensor network ${n + 1}`, 20 + n, { pool_id: POOL.enterprise }));
  for (let n = 0; n < blocks; n++) {
    supernets.push(net(id(10, n), `10.8.${n}.0/30`, { lir_pool_id: POOL.links }));
    allocate('more', 10 + n, ORG.range, `10.9.${n}.0/29`, NET.enterprise1, POOL.enterprise, 60 + n);
  }

  for (let n = 0; n < free; n++) supernets.push(net(id(12, n), `10.7.${n}.0/24`, { name: `Free ${n + 1}` }));

  const org = (oid, name) => ({ id: oid, name });
  const everything = ['lir:*:*', 'ipam:fabrics:read', 'ipam:vrfs:read', 'ipam:supernets:read', 'ipam:supernets:update', 'ipam:supernets:delete', 'ipam:subnets:read'];
  // `org` or `site` limits everything the user holds to that one.
  return {
    users: [
      { id: USER.operator, name: 'operator', caps: everything, org: null },
      { id: USER.tenant, name: 'tenant', caps: ['lir:requests:create', 'lir:requests:read', 'lir:requests:cancel', 'lir:allocations:read', 'lir:allocations:return-request', 'lir:pools:read', 'ipam:subnets:read'], org: ORG.wing },
      { id: USER.reader, name: 'reader', caps: ['lir:pools:read', 'lir:requests:read', 'lir:allocations:read'], org: null },
      { id: USER.limited, name: 'limited', caps: everything, org: ORG.wing },
      // Limited, but to no organization.
      { id: USER.nowhere, name: 'nowhere', caps: ['lir:requests:create', 'lir:requests:read', 'lir:pools:read'], org: null, site: id(11, 1) },
    ],
    organizations: [org(ORG.wing, '192d Airlift Wing'), org(ORG.harbor, 'Harbor Logistics Group'), org(ORG.range, 'Range Operations Center')],
    fabrics: [
      { id: FABRIC.campus, name: 'Campus', slug: 'campus', is_system: false },
      { id: FABRIC.lab, name: 'Lab', slug: 'lab', is_system: false },
      { id: FABRIC.landing, name: 'LIR Unassigned (landing)', slug: 'lir-unassigned', is_system: true },
    ],
    vrfs: [
      { id: VRF.campusDefault, fabric_id: FABRIC.campus, name: 'main', is_default: true },
      { id: VRF.campusMgmt, fabric_id: FABRIC.campus, name: 'management', is_default: false },
      { id: VRF.labDefault, fabric_id: FABRIC.lab, name: 'main', is_default: true },
      { id: VRF.landing, fabric_id: FABRIC.landing, name: 'default', is_default: true },
    ],
    pools: [
      pool('enterprise', 'Enterprise', 'enterprise', 4, 24, 29, { description: 'Offices and shared services', fabric_id: FABRIC.campus, classification: 'NIPR', default_supernet_purpose: 'data', arin_parent_net_handle: 'NET-198-51-100-0-1' }),
      pool('links', 'Point to point', 'point-to-point', 4, 30, 31, { description: 'Links between switches' }),
      pool('site6', 'Site IPv6', 'site-ipv6', 6, 48, 64, { fabric_id: FABRIC.campus }),
      pool('retired', 'Retired range', 'retired-range', 4, 20, 28, { enabled: false }),
    ],
    supernets,
    requests,
    allocations,
  };
}

// The rules the real handlers apply, as far as the flows reach them.

const num = (a) => a.split('.').reduce((n, part) => n * 256 + Number(part), 0);
const dotted = (n) => [24, 16, 8, 0].map((s) => Math.floor(n / 2 ** s) % 256).join('.');
const range = (prefix) => {
  const [address, length] = prefix.split('/');
  return [num(address), num(address) + 2 ** (32 - length) - 1];
};

/** First free IPv4 block, lowest address first. */
function carve(parents, length, used) {
  for (const parent of parents) {
    const [first, last] = range(parent.prefix);
    const step = 2 ** (32 - length);
    if (step >= last - first + 1) continue;
    for (let at = first; at < last; at += step) {
      if (used.every((u) => ((x) => x[1] < at || x[0] >= at + step)(range(u)))) return [parent, `${dotted(at)}/${length}`];
    }
  }
  return null;
}

/** An in-memory LIR and IPAM API. `call` returns [status, body]. */
export function memory(options) {
  const w = seed(options);
  let made = 0;
  const now = () => new Date().toISOString();
  const no = (status, detail) => [status, { detail }];
  const page = (items, url, by) => {
    const limit = Number(url.searchParams.get('limit') ?? url.searchParams.get('page_size') ?? 50);
    const offset = Number(url.searchParams.get('offset') ?? 0);
    const all = by ? [...items].sort((a, b) => b[by].localeCompare(a[by]) || b.id.localeCompare(a.id)) : items;
    return [200, { items: all.slice(offset, offset + limit), total: all.length, limit, offset }];
  };
  const isLimited = (user) => Boolean(user.org || user.site);
  const mayUse = (user, organization) => !isLimited(user) || organization === user.org;
  const inScope = (user) => (row) => mayUse(user, row.organization_id);
  const hasChildren = (supernet) => w.supernets.some((s) => s.parent_supernet_id === supernet);
  const has = (user, cap) => user.caps.some((c) => c === cap || (c.endsWith(':*:*') && cap.startsWith(c.slice(0, -3))));

  return function call(userName, method, url, body) {
    const user = w.users.find((u) => u.name === userName);
    const p = url.pathname.replace('/api/v1/', '');
    const [area, kind, one, verb, sub] = p.split('/');
    const need = (cap) => !has(user, cap) && no(403, `missing capability: ${cap}`);
    // Pools belong to all organizations, and only the registry decides
    // requests, returns and ARIN retries: a limit rules all of these out.
    const needUnlimited = (cap) => need(cap) || (isLimited(user) && no(403, `${cap} is limited by scope; this change needs it without a limit`));
    const status = url.searchParams.get('status');
    const byStatus = (r) => !status || r.status === status;
    if (p === 'auth/me') return [200, { user: { id: user.id, email: `${user.name}@example.test` }, via_token: false, capabilities: user.caps, unlimited_capabilities: isLimited(user) ? [] : user.caps, auth_mode: user.embedded ? 'console' : 'local' }];
    if (p === 'organizations') return page(w.organizations.filter((o) => mayUse(user, o.id)), url);
    if (p === 'ipam/fabrics') return need('ipam:fabrics:read') || page(w.fabrics, url);
    if (p === 'ipam/vrfs') return need('ipam:vrfs:read') || page(w.vrfs.filter((v) => v.fabric_id === url.searchParams.get('fabric_id')), url);
    if (area === 'ipam' && kind === 'supernets' && one) {
      const refused = need(`ipam:supernets:${{ GET: 'read', DELETE: 'delete', POST: 'update' }[method]}`);
      if (refused) return refused;
      const net = w.supernets.find((s) => s.id === one);
      if (!net) return no(404, 'supernet not found');
      if (method === 'GET') {
        // As otter-go answers: neither the owner nor the pool.
        const { id, fabric_id, vrf_id, parent_supernet_id = null, site_id, prefix, name, description, purpose, created_at, updated_at } = net;
        return [200, { id, fabric_id, vrf_id, parent_supernet_id, site_id, prefix, name, description, purpose, created_at, updated_at }];
      }
      if (method === 'DELETE') {
        if (hasChildren(one) || w.allocations.some((a) => a.tenant_supernet_id === one && a.status !== 'returned')) return no(409, 'a related record is missing, or other records still refer to this one');
        w.supernets = w.supernets.filter((s) => s !== net);
        return [204];
      }
      if (net.fabric_id !== FABRIC.landing) return no(409, 'supernet is not in the LIR landing fabric; nothing to move');
      return [200, Object.assign(net, body)];
    }

    if (kind === 'pools') {
      if (verb === 'available-supernets') {
        const refused = needUnlimited('lir:pools:update') || need('ipam:supernets:read');
        if (refused) return refused;
        const pool = w.pools.find((x) => x.id === one);
        if (!pool) return no(404, 'lir pool not found');
        const q = (url.searchParams.get('q') ?? '').trim().toLowerCase();
        if (q.length > 100) return no(400, 'q is longer than 100 characters');
        const free = w.supernets
          .filter((s) => !s.lir_pool_id && !s.owner_organization_id && s.fabric_id !== FABRIC.landing)
          .filter((s) => s.prefix.includes(':') === (pool.ip_family === 6) && Number(s.prefix.split('/')[1]) <= pool.max_prefix_length)
          .map((s) => ({ id: s.id, prefix: s.prefix, name: s.name, fabric_id: s.fabric_id, fabric_name: w.fabrics.find((f) => f.id === s.fabric_id).name, vrf_name: w.vrfs.find((v) => v.id === s.vrf_id).name }))
          .filter((s) => [s.prefix, s.name ?? '', s.fabric_name].some((text) => text.toLowerCase().includes(q)));
        return page(free.sort((a, b) => a.prefix.localeCompare(b.prefix, 'en', { numeric: true }) || a.fabric_name.localeCompare(b.fabric_name)), url);
      }
      const cap = verb === 'supernets' ? 'lir:pools:update' : `lir:pools:${{ POST: 'create', PATCH: 'update', DELETE: 'delete' }[method]}`;
      const refused = method === 'GET' ? need('lir:pools:read') : needUnlimited(cap);
      if (refused) return refused;
      const pool = w.pools.find((x) => x.id === one);
      if (one && !pool) return no(404, 'pool not found');
      if (verb === 'supernets') {
        if (method === 'GET') return page(w.supernets.filter((s) => s.lir_pool_id === one), url);
        const net = w.supernets.find((s) => s.id === (sub ?? body.supernet_id));
        if (!net) return no(404, 'supernet not found');
        if (method === 'DELETE') {
          if (w.allocations.some((a) => a.pool_supernet_id === net.id && a.status !== 'returned')) return no(409, 'supernet has live allocations carved from it; return them first');
          net.lir_pool_id = null;
          return [204];
        }
        if (net.lir_pool_id) return no(409, 'supernet is already attached to a pool');
        if (net.prefix.includes(':') !== (pool.ip_family === 6)) return no(422, "supernet family doesn't match pool family");
        net.lir_pool_id = one;
        return [204];
      }
      if (method === 'GET') return one ? [200, pool] : page([...w.pools].sort((a, b) => a.name.localeCompare(b.name)), url);
      if (method === 'POST') {
        if (w.pools.some((x) => x.name === body.name || x.slug === body.slug)) return no(409, 'a record with these values already exists');
        const made_ = { id: id(3, 100 + (made += 1)), created_at: now(), updated_at: now(), description: null, fabric_id: null, classification: null, default_supernet_purpose: null, arin_parent_net_handle: null, ...body };
        w.pools.push(made_);
        return [201, made_];
      }
      if (method === 'PATCH') return [200, Object.assign(pool, body)];
      if (w.allocations.some((a) => a.pool_id === one) || w.requests.some((r) => r.pool_id === one || r.approved_pool_id === one)) {
        return no(409, 'pool cannot be deleted: requests or allocations refer to it; disable it instead');
      }
      w.pools = w.pools.filter((x) => x !== pool);
      for (const s of w.supernets) if (s.lir_pool_id === one) s.lir_pool_id = null;
      return [204];
    }

    if (kind === 'requests') {
      if (method === 'GET') return need('lir:requests:read') || page(w.requests.filter(inScope(user)).filter(byStatus), url, 'submitted_at');
      const cap = `lir:requests:${verb ?? 'create'}`;
      // Asked before the lookup, so a refusal does not tell what exists.
      const refused = ['approve', 'reject'].includes(verb) ? needUnlimited(cap) : need(cap);
      if (refused) return refused;
      if (!one) {
        if (!mayUse(user, body.organization_id)) return no(403, 'organization is outside your lir:requests:create scope');
        const r = { pool_id: null, purpose: null, site_id: null, classification: null, ...body, id: id(7, 1000 + (made += 1)), requester_user_id: user.id, status: 'pending_approval', submitted_at: now(), decided_at: null, decided_by_user_id: null, decision_notes: null, approved_pool_id: null, created_at: now(), updated_at: now() };
        w.requests.push(r);
        return [201, r];
      }
      const r = w.requests.filter(inScope(user)).find((x) => x.id === one);
      if (!r) return no(404, 'request not found');
      if (verb === 'approve' && r.requester_user_id === user.id) return no(403, 'you made this request; another person must approve it');
      if (r.status !== 'pending_approval') return no(409, `request is not in pending_approval; cannot ${verb}`);
      if (verb === 'cancel') return [200, Object.assign(r, { status: 'cancelled', decision_notes: body?.notes ?? null })];
      const decided = { decided_at: now(), decided_by_user_id: user.id };
      if (verb === 'reject') return body.reason ? [200, Object.assign(r, decided, { status: 'rejected', decision_notes: body.reason })] : no(422, 'reason is required');
      const pool = w.pools.find((x) => x.id === (body?.approved_pool_id ?? r.pool_id));
      if (!pool) return no(422, 'no pool to approve into: request had no pool_id and body had no override');
      if (!pool.enabled) return no(409, 'approved pool is disabled; enable it or pick another');
      const from = w.supernets.filter((s) => s.lir_pool_id === pool.id);
      if (!from.length) return no(409, 'pool has no source supernets; attach one before approving');
      // A returned range stays taken while its supernet is still there.
      const taken = w.allocations
        .filter((a) => a.pool_id === pool.id && (a.status !== 'returned' || w.supernets.some((s) => s.id === a.tenant_supernet_id)))
        .map((a) => a.prefix);
      // The flows approve IPv6 once.
      const found = r.ip_family === 6 ? [from[0], '2001:db8:40:1::/64'] : carve(from, r.prefix_length, taken);
      if (!found) return no(409, 'pool exhausted: no free range at the requested prefix length');
      const n = 1000 + (made += 1);
      const net = { ...w.supernets[0], id: id(4, n), prefix: found[1], fabric_id: FABRIC.landing, vrf_id: VRF.landing, lir_pool_id: null, owner_organization_id: r.organization_id };
      const a = { ...w.allocations[0], id: id(8, n), request_id: r.id, organization_id: r.organization_id, pool_id: pool.id, pool_supernet_id: found[0].id, tenant_supernet_id: net.id, prefix: found[1], allocated_at: now(), arin_status: pool.arin_parent_net_handle ? 'pending' : 'none', arin_net_handle: null, arin_attempts: 0, status: 'active' };
      w.supernets.push(net);
      w.allocations.push(a);
      Object.assign(r, decided, { status: 'approved', approved_pool_id: pool.id, decision_notes: body?.notes ?? null });
      return [200, { request: r, allocation: a }];
    }

    if (kind === 'allocations') {
      const a = w.allocations.filter(inScope(user)).find((x) => x.id === one);
      const missing = one && !a && no(404, 'allocation not found');
      if (method === 'GET') return need('lir:allocations:read') || missing || (one ? [200, a] : page(w.allocations.filter(inScope(user)).filter(byStatus), url, 'allocated_at'));
      const cap = `lir:allocations:${verb === 'arin' ? 'arin-retry' : verb}`;
      const refused = (verb === 'return-request' ? need(cap) : needUnlimited(cap)) || missing;
      if (refused) return refused;
      if (verb === 'arin') {
        if (!['failed', 'none'].includes(a.arin_status)) return no(409, "allocation arin_status must be 'failed' or 'none' to retry");
        if (a.status === 'returned' && !a.arin_net_handle) return no(409, 'allocation was returned before ARIN registered it; there is nothing to retry');
        return [200, Object.assign(a, { arin_status: a.arin_net_handle ? 'removing' : 'pending', arin_attempts: 0, arin_last_error: null })];
      }
      if (verb === 'return-request') {
        if (a.status !== 'active') return no(409, "allocation must be 'active' to request return");
        return [200, Object.assign(a, { status: 'return_requested', return_requested_at: now(), return_reason: body.reason })];
      }
      if (a.status !== 'return_requested') return no(409, "allocation must be 'return_requested' to confirm return");
      if (hasChildren(a.tenant_supernet_id)) return no(409, 'the block is still in use; delete its subnets and child supernets, then confirm the return again');
      w.supernets = w.supernets.filter((s) => s.id !== a.tenant_supernet_id);
      return [200, Object.assign(a, { status: 'returned', returned_at: now(), arin_status: a.arin_status === 'registered' ? 'removing' : a.arin_status })];
    }
    return no(404, 'no stub');
  };
}
