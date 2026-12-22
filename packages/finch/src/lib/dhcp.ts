// DHCP scope management: wire types plus the pure form <-> API mapping.
//
// The validation here is not cosmetic. otter-go stores pools, options and
// reservations as opaque JSON, and its Kea renderer silently drops entries
// it cannot use (a pool with no end address, a reservation with no IP).
// Without these checks an operator would see the entry saved in DCIM and
// never learn that Kea did not get it.

export type DhcpServer = {
  id: string; name: string; fabric_id: string; kea_url: string;
  auth_username: string | null; enabled: boolean;
  last_sync_at: string | null; last_sync_status: string | null;
  last_sync_error: string | null; last_sync_lease_count: number | null;
};

export type IpFamily = 4 | 6;
export type DriftStatus = 'in_sync' | 'drifted' | 'missing_from_kea' | 'never_pushed' | 'error';

export type DhcpPool = { first: string; last: string };
export type DhcpPdPool = { prefix: string; delegated_len: number };
export type DhcpOption = { name?: string; code?: number; data?: string; space?: string };
export type DhcpReservation = { mac?: string; duid?: string; ip: string; hostname?: string };

export type DhcpTimers = {
  valid_lifetime_seconds: number | null;
  renew_timer_seconds: number | null;
  rebind_timer_seconds: number | null;
  preferred_lifetime_seconds: number | null;
};

export type DhcpScope = DhcpTimers & {
  id: string; dhcp_server_id: string;
  subnet_id: string | null; template_id: string | null;
  name: string; ip_family: IpFamily; prefix: string;
  pools: DhcpPool[]; pd_pools: DhcpPdPool[] | null;
  options: DhcpOption[]; reservations: DhcpReservation[];
  enabled: boolean; description: string | null;
  kea_subnet_id: number | null;
  last_diff_at: string | null; last_diff_status: DriftStatus | null;
  deleted_at: string | null; created_at: string; updated_at: string;
};

export type DhcpScopeTemplate = DhcpTimers & {
  id: string; fabric_id: string; name: string; ip_family: IpFamily;
  options: DhcpOption[]; description: string | null;
};

export type PushResult = {
  scope_id: string; kea_subnet_id: number | null;
  status: 'ok' | 'error' | 'unsupported'; error: string | null;
};
export type DiffResult = {
  scope_id: string; kea_subnet_id: number | null; status: DriftStatus;
  dcim_subnet: Record<string, unknown> | null;
  kea_subnet: Record<string, unknown> | null;
  delta: Record<string, { dcim: unknown; kea: unknown }>;
  error: string | null;
};
export type BulkResult<T> = {
  server_id: string; total: number; counts: Record<string, number>; results: T[];
};
export type PushHistoryEntry = {
  id: string; operation: 'add' | 'update' | 'delete';
  kea_subnet_id: number | null; status: string; error: string | null;
  duration_ms: number | null; attempted_at: string;
};
export type ReconcileEntry = {
  reservation_ip: string; identifier: string; status: string;
  ip_address_id: string | null; ip_source: string | null; note: string | null;
};
export type ReconcileReport = {
  scope_id: string; subnet_id: string | null; total: number;
  counts: Record<string, number>; entries: ReconcileEntry[];
};
export type ReconcileSyncReport = {
  upserted: number; promoted: number; skipped_collision: number; skipped_clean: number;
  skipped_mac_mismatch: number; skipped_duid_mismatch: number; skipped_no_subnet: number;
};
export type DriftCounts = {
  scopes_total: number; scope_counts: Record<string, number>; alerts_firing: number;
};
export type DriftSummary = {
  fleet: DriftCounts & { servers_total: number; servers_with_drift: number };
  servers: (DriftCounts & {
    server_id: string; last_push_at: string | null; last_push_status: string | null;
  })[];
};

// ---- addresses ----

type ParsedIp = { family: IpFamily; value: bigint };
type ParsedCidr = ParsedIp & { len: number; last: bigint };

export function parseIp(input: string): ParsedIp | null {
  const s = input.trim();
  if (/^\d{1,3}(\.\d{1,3}){3}$/.test(s)) {
    let v = 0n;
    for (const p of s.split('.')) {
      if (Number(p) > 255 || (p.length > 1 && p.startsWith('0'))) return null;
      v = (v << 8n) | BigInt(p);
    }
    return { family: 4, value: v };
  }
  if (!/^[0-9a-f:]+$/i.test(s)) return null;
  const halves = s.split('::');
  if (halves.length > 2) return null;
  const groups = (h: string) => (h === '' ? [] : h.split(':'));
  const head = groups(halves[0]);
  const tail = halves.length === 2 ? groups(halves[1]) : [];
  const given = head.length + tail.length;
  if (halves.length === 2 ? given > 7 : given !== 8) return null;
  const all = [...head, ...Array<string>(8 - given).fill('0'), ...tail];
  let v = 0n;
  for (const g of all) {
    if (!/^[0-9a-f]{1,4}$/i.test(g)) return null;
    v = (v << 16n) | BigInt(`0x${g}`);
  }
  return { family: 6, value: v };
}

/** Network prefix. Host bits must be zero: Postgres `cidr` rejects them,
 *  and the API reports that only as "internal error". */
export function parseCidr(input: string): ParsedCidr | null {
  const m = /^([^/]+)\/(\d{1,3})$/.exec(input.trim());
  if (!m) return null;
  const ip = parseIp(m[1]);
  if (!ip) return null;
  const len = Number(m[2]);
  const bits = ip.family === 4 ? 32 : 128;
  if (len > bits) return null;
  const size = 1n << BigInt(bits - len);
  if (ip.value % size !== 0n) return null;
  return { ...ip, len, last: ip.value + size - 1n };
}

const within = (ip: ParsedIp, net: ParsedCidr) =>
  ip.family === net.family && ip.value >= net.value && ip.value <= net.last;

/** Lower-case, colon-separated hex: the form Kea reports back, so a scope
 *  does not look drifted over letter case. Null when not valid hex octets. */
export function normalizeHexId(input: string, kind: 'mac' | 'duid'): string | null {
  const s = input.trim().toLowerCase().replaceAll('-', ':');
  const octets = s.includes(':') ? s.split(':') : (s.match(/.{1,2}/g) ?? []);
  if (!octets.every((o) => /^[0-9a-f]{2}$/.test(o))) return null;
  const ok = kind === 'mac' ? octets.length === 6 : octets.length >= 3 && octets.length <= 130;
  return ok ? octets.join(':') : null;
}

// ---- forms ----

/** Option row; `orig` carries keys the form does not show, so they survive. */
export type OptionRow = { name: string; code: string; data: string; space: string; orig?: object };
export type PoolRow = { first: string; last: string; orig?: object };
export type PdPoolRow = { prefix: string; delegated_len: string; orig?: object };
export type ReservationRow = { identifier: string; ip: string; hostname: string; orig?: object };

export type TimerForm = { valid: string; renew: string; rebind: string; preferred: string };

export type TemplateForm = TimerForm & {
  name: string; ip_family: IpFamily; description: string; options: OptionRow[];
};
export type ScopeForm = TemplateForm & {
  prefix: string; subnet_id: string | null; template_id: string | null; enabled: boolean;
  pools: PoolRow[]; pd_pools: PdPoolRow[]; reservations: ReservationRow[];
};

export type FormErrors = Record<string, string>;

const str = (v: unknown) => (v === null || v === undefined ? '' : String(v));

const emptyTemplateForm = (): TemplateForm => ({
  name: '', ip_family: 4, description: '', options: [],
  valid: '', renew: '', rebind: '', preferred: '',
});

export function templateToForm(t?: DhcpScopeTemplate): TemplateForm {
  if (!t) return emptyTemplateForm();
  return {
    name: t.name, ip_family: t.ip_family, description: str(t.description),
    options: t.options.map((o) => ({
      name: str(o.name), code: str(o.code), data: str(o.data), space: str(o.space), orig: o,
    })),
    valid: str(t.valid_lifetime_seconds), renew: str(t.renew_timer_seconds),
    rebind: str(t.rebind_timer_seconds), preferred: str(t.preferred_lifetime_seconds),
  };
}

export function scopeToForm(s?: DhcpScope): ScopeForm {
  if (!s) {
    return {
      ...emptyTemplateForm(), prefix: '', subnet_id: null, template_id: null, enabled: true,
      pools: [], pd_pools: [], reservations: [],
    };
  }
  return {
    ...templateToForm({ ...s, fabric_id: '' }),
    prefix: s.prefix, subnet_id: s.subnet_id, template_id: s.template_id, enabled: s.enabled,
    pools: s.pools.map((p) => ({ first: str(p.first), last: str(p.last), orig: p })),
    pd_pools: (s.pd_pools ?? []).map((p) => ({
      prefix: str(p.prefix), delegated_len: str(p.delegated_len), orig: p,
    })),
    reservations: s.reservations.map((r) => ({
      identifier: str(s.ip_family === 4 ? r.mac : r.duid), ip: str(r.ip),
      hostname: str(r.hostname), orig: r,
    })),
  };
}

const TIMER_KEYS = ['valid', 'renew', 'rebind', 'preferred'] as const;

function timerValue(s: string): number | null {
  return s.trim() === '' ? null : Number(s);
}

export function validateTemplate(f: TemplateForm): FormErrors {
  const e: FormErrors = {};
  if (!f.name.trim()) e.name = 'Name required';
  else if (f.name.trim().length > 128) e.name = 'Use 128 characters or fewer';
  if (f.description.trim().length > 512) e.description = 'Use 512 characters or fewer';
  for (const k of TIMER_KEYS) {
    if (k === 'preferred' && f.ip_family === 4) continue;
    const raw = f[k].trim();
    if (raw && (!/^\d+$/.test(raw) || Number(raw) < 1 || Number(raw) > 2_147_483_647)) {
      e[k] = 'Enter a whole number of seconds';
    }
  }
  const [valid, renew, rebind, preferred] = TIMER_KEYS.map((k) => (e[k] ? null : timerValue(f[k])));
  if (renew !== null && rebind !== null && renew >= rebind) e.renew = 'Must be shorter than the rebind timer';
  if (rebind !== null && valid !== null && rebind >= valid) e.rebind = 'Must be shorter than the valid lifetime';
  if (f.ip_family === 6 && preferred !== null && valid !== null && preferred > valid) {
    e.preferred = 'Cannot exceed the valid lifetime';
  }
  f.options.forEach((o, i) => {
    const code = o.code.trim();
    if (!o.name.trim() && !code) e[`options.${i}.name`] = 'Name or code required';
    const max = f.ip_family === 4 ? 254 : 65_535;
    if (code && (!/^\d+$/.test(code) || Number(code) < 1 || Number(code) > max)) {
      e[`options.${i}.code`] = `Enter 1–${max}`;
    }
    if (!o.data.trim()) e[`options.${i}.data`] = 'Value required';
  });
  return e;
}

function validatePools(f: ScopeForm, net: ParsedCidr | null, e: FormErrors) {
  const ranges: { lo: bigint; hi: bigint }[] = [];
  f.pools.forEach((p, i) => {
    const first = parseIp(p.first);
    const last = parseIp(p.last);
    if (first?.family !== f.ip_family) e[`pools.${i}.first`] = `Enter an IPv${f.ip_family} address`;
    else if (net && !within(first, net)) e[`pools.${i}.first`] = 'Outside the prefix';
    if (last?.family !== f.ip_family) e[`pools.${i}.last`] = `Enter an IPv${f.ip_family} address`;
    else if (net && !within(last, net)) e[`pools.${i}.last`] = 'Outside the prefix';
    if (e[`pools.${i}.first`] || e[`pools.${i}.last`] || !first || !last) return;
    if (first.value > last.value) { e[`pools.${i}.last`] = 'Must not be before the first address'; return; }
    if (ranges.some((r) => first.value <= r.hi && last.value >= r.lo)) {
      e[`pools.${i}.first`] = 'Overlaps another pool';
    }
    ranges.push({ lo: first.value, hi: last.value });
  });
}

function validateReservations(f: ScopeForm, net: ParsedCidr | null, e: FormErrors) {
  const kind = f.ip_family === 4 ? 'mac' : 'duid';
  const ids = new Set<string>();
  const ips = new Set<bigint>();
  f.reservations.forEach((r, i) => {
    const id = normalizeHexId(r.identifier, kind);
    if (!id) e[`reservations.${i}.identifier`] = `Enter a valid ${kind.toUpperCase()}`;
    else if (ids.has(id)) e[`reservations.${i}.identifier`] = 'Already reserved above';
    else ids.add(id);
    const ip = parseIp(r.ip);
    if (ip?.family !== f.ip_family) e[`reservations.${i}.ip`] = `Enter an IPv${f.ip_family} address`;
    else if (net && !within(ip, net)) e[`reservations.${i}.ip`] = 'Outside the prefix';
    else if (ips.has(ip.value)) e[`reservations.${i}.ip`] = 'Already reserved above';
    else ips.add(ip.value);
  });
}

export function validateScope(f: ScopeForm): FormErrors {
  const e = validateTemplate(f);
  const net = parseCidr(f.prefix);
  if (net?.family !== f.ip_family) {
    e.prefix = `Enter an IPv${f.ip_family} network such as ${f.ip_family === 4 ? '10.0.1.0/24' : '2001:db8:1::/64'}`;
  }
  const usable = e.prefix ? null : net;
  validatePools(f, usable, e);
  validateReservations(f, usable, e);
  if (f.ip_family === 6) {
    f.pd_pools.forEach((p, i) => {
      const pd = parseCidr(p.prefix);
      if (pd?.family !== 6) e[`pd_pools.${i}.prefix`] = 'Enter an IPv6 network such as 2001:db8:f000::/36';
      const len = Number(p.delegated_len);
      const min = pd?.family === 6 ? pd.len : 1;
      if (!/^\d+$/.test(p.delegated_len.trim()) || len < min || len > 128) {
        e[`pd_pools.${i}.delegated_len`] = `Enter ${min}–128`;
      }
    });
  }
  return e;
}

/** Copy of `orig` with `values` applied; blank values remove the key. */
function overlay(orig: object | undefined, values: Record<string, unknown>) {
  const out: Record<string, unknown> = { ...orig };
  for (const [k, v] of Object.entries(values)) {
    if (v === '' || v === null) delete out[k];
    else out[k] = v;
  }
  return out;
}

export function templateBody(f: TemplateForm): Record<string, unknown> {
  return {
    name: f.name.trim(),
    description: f.description.trim() || null,
    options: f.options.map((o) => overlay(o.orig, {
      name: o.name.trim(), code: o.code.trim() ? Number(o.code) : null,
      data: o.data.trim(), space: o.space.trim(),
    })),
    valid_lifetime_seconds: timerValue(f.valid),
    renew_timer_seconds: timerValue(f.renew),
    rebind_timer_seconds: timerValue(f.rebind),
    preferred_lifetime_seconds: f.ip_family === 6 ? timerValue(f.preferred) : null,
  };
}

/** Mutable scope fields. Server, family and prefix are fixed at creation. */
export function scopeBody(f: ScopeForm): Record<string, unknown> {
  const idKey = f.ip_family === 4 ? 'mac' : 'duid';
  return {
    ...templateBody(f),
    subnet_id: f.subnet_id, template_id: f.template_id, enabled: f.enabled,
    pools: f.pools.map((p) => overlay(p.orig, { first: p.first.trim(), last: p.last.trim() })),
    pd_pools: f.ip_family === 6 && f.pd_pools.length > 0
      ? f.pd_pools.map((p) => overlay(p.orig, {
        prefix: p.prefix.trim(), delegated_len: Number(p.delegated_len),
      }))
      : null,
    reservations: f.reservations.map((r) => overlay(r.orig, {
      [idKey]: normalizeHexId(r.identifier, idKey) ?? r.identifier.trim(),
      ip: r.ip.trim(), hostname: r.hostname.trim(),
    })),
  };
}

/** Only the keys that differ, so an edit cannot overwrite a field another
 *  operator changed in the meantime. */
export function changedFields(
  before: Record<string, unknown>, after: Record<string, unknown>,
): Record<string, unknown> {
  return Object.fromEntries(
    Object.entries(after).filter(([k, v]) => JSON.stringify(v) !== JSON.stringify(before[k])),
  );
}

// ---- display ----

function describeItem(v: unknown): string {
  if (typeof v !== 'object' || v === null) return String(v);
  const o = v as Record<string, any>;
  if ('pool' in o) return String(o.pool);
  if ('delegated-len' in o) return `${o.prefix}/${o['prefix-len']} → /${o['delegated-len']}`;
  if ('hw-address' in o || 'duid' in o) {
    const ip = o['ip-address'] ?? (o['ip-addresses'] ?? []).join(', ');
    return `${o['hw-address'] ?? o.duid} → ${ip}${o.hostname ? ` (${o.hostname})` : ''}`;
  }
  if ('data' in o && ('name' in o || 'code' in o)) {
    return `${o.name ?? `option ${o.code}`} = ${o.data}`;
  }
  return JSON.stringify(v);
}

/** Lines describing one side of a Kea subnet field in the comparison table. */
export function describeKeaValue(v: unknown): string[] {
  if (v === null || v === undefined) return ['not set'];
  if (Array.isArray(v)) return v.length === 0 ? ['none'] : v.map(describeItem);
  return [describeItem(v)];
}

/** Heading for the problem a comparison reported. With a Kea subnet in the
 *  result the comparison did run, but one part (reservations) is unknown. */
export const diffProblem = (d: DiffResult) => (d.kea_subnet
  ? { type: 'warning' as const, header: 'Some settings could not be compared' }
  : { type: 'error' as const, header: 'Kea could not be compared' });

/** One line on a finished bulk push. A push that is not ok may still have
 *  changed the subnet, so this never says that Kea refused it. */
export function bulkPushSummary(results: PushResult[]): { type: 'success' | 'warning' | 'error'; text: string } {
  const total = results.length;
  const failed = results.filter((r) => r.status !== 'ok').length;
  if (failed > 0) return { type: 'error', text: `${failed} of ${total} did not finish. See the details below.` };
  const warned = results.filter((r) => r.error).length;
  if (warned > 0) return { type: 'warning', text: `Pushed ${total} of ${total}, ${warned} with a warning.` };
  return { type: 'success', text: `Pushed ${total} of ${total}.` };
}

/** What the push history says about a delete just issued. The DELETE call
 *  answers 204 even when Kea refused, so this is the only signal. */
export function deleteReachedKea(entries: PushHistoryEntry[]): { ok: boolean; error: string | null } {
  const latest = entries[0];
  if (latest?.operation !== 'delete') return { ok: false, error: null };
  return { ok: latest.status === 'ok', error: latest.error };
}

/** A reservation whose address IPAM knows only as a lease. The API calls
 *  this "clean", but the sync still has work to do on it. */
export const isLeaseOnly = (e: ReconcileEntry) => e.status === 'clean' && e.ip_source === 'dhcp';

/** Whether the IPAM sync would change anything for this reservation. */
export const isSyncable = (e: ReconcileEntry) =>
  isLeaseOnly(e) || (e.status === 'unbacked' && parseIp(e.reservation_ip) !== null);

/** Status to show for a scope. The API stores none until the first check;
 *  without a Kea subnet ID that can only mean it was never pushed. */
export const driftStatus = (s: DhcpScope): DriftStatus | null =>
  s.last_diff_status ?? (s.kea_subnet_id === null ? 'never_pushed' : null);
