import { describe, expect, test } from 'vitest';
import {
  bulkPushSummary, changedFields, deleteReachedKea, describeKeaValue, diffProblem, driftStatus, isSyncable, normalizeHexId, parseCidr, parseIp,
  scopeBody, scopeToForm, templateBody, templateToForm, validateScope, validateTemplate,
  type DhcpScope, type DiffResult, type PushHistoryEntry, type PushResult, type ReconcileEntry, type ScopeForm,
} from './dhcp';

const scope = (over: Partial<DhcpScope> = {}): DhcpScope => ({
  id: 's1', dhcp_server_id: 'k1', subnet_id: null, template_id: null,
  name: 'users', ip_family: 4, prefix: '10.0.1.0/24',
  pools: [{ first: '10.0.1.50', last: '10.0.1.200' }], pd_pools: null, options: [],
  reservations: [{ mac: '00:11:22:33:44:55', ip: '10.0.1.10' }],
  valid_lifetime_seconds: null, renew_timer_seconds: null,
  rebind_timer_seconds: null, preferred_lifetime_seconds: null,
  enabled: true, description: null, kea_subnet_id: null,
  last_diff_at: null, last_diff_status: null, deleted_at: null, created_at: '', updated_at: '',
  ...over,
});
const form = (over: Partial<ScopeForm> = {}): ScopeForm => ({ ...scopeToForm(scope()), ...over });
const form6 = (over: Partial<ScopeForm> = {}): ScopeForm => form({
  ip_family: 6, prefix: '2001:db8:1::/64', pools: [], reservations: [], ...over,
});

describe('addresses', () => {
  test.each([
    ['10.0.0.1', 4, 0x0a000001n], ['::1', 6, 1n], ['::', 6, 0n],
    ['2001:db8::1', 6, 0x20010db8000000000000000000000001n],
    ['1:2:3:4:5:6:7:8', 6, 0x00010002000300040005000600070008n],
  ])('parses %s', (s, family, value) => expect(parseIp(s)).toEqual({ family, value }));

  test.each([
    '', '10.0.0', '10.0.0.256', '10.0.0.01', '1::2::3', ':1', '1:2:3:4:5:6:7', '1:2:3:4:5:6:7:8:9',
    '1:2:3:4::5:6:7:8', '2001:db8::zz', '12345::', 'fe80::1%en0',
  ])('rejects %j', (s) => expect(parseIp(s)).toBeNull());

  test.each(['10.0.1.0/24', '0.0.0.0/0', '10.0.0.1/32', '2001:db8::/32'])('accepts network %s', (s) => {
    expect(parseCidr(s)).not.toBeNull();
  });
  test.each(['10.0.1.5/24', '10.0.1.0', '10.0.1.0/33', '2001:db8::1/64', '10.0.1.0/'])(
    'rejects network %s', (s) => expect(parseCidr(s)).toBeNull(),
  );
});

describe('normalizeHexId', () => {
  test.each(['00:1A:2B:3C:4D:5E', '00-1a-2b-3c-4d-5e', '001A2B3C4D5E'])('%s', (s) => {
    expect(normalizeHexId(s, 'mac')).toBe('00:1a:2b:3c:4d:5e');
  });
  test.each(['', '00:11:22', '00:11:22:33:44:zz', '0:11:22:33:44:55'])('rejects MAC %j', (s) => {
    expect(normalizeHexId(s, 'mac')).toBeNull();
  });
  test('DUIDs vary in length', () => {
    expect(normalizeHexId('00:03:00:01:AA:BB', 'duid')).toBe('00:03:00:01:aa:bb');
    expect(normalizeHexId('00:03', 'duid')).toBeNull();
  });
});

describe('validateScope', () => {
  test('accepts a complete v4 scope', () => expect(validateScope(form())).toEqual({}));

  test.each<[string, Partial<ScopeForm>, string]>([
    ['blank name', { name: ' ' }, 'name'],
    ['host bits in the prefix', { prefix: '10.0.1.5/24' }, 'prefix'],
    ['prefix of the other family', { prefix: '2001:db8::/64' }, 'prefix'],
    ['pool with no end', { pools: [{ first: '10.0.1.5', last: '' }] }, 'pools.0.last'],
    ['pool outside the prefix', { pools: [{ first: '10.0.1.5', last: '10.0.2.5' }] }, 'pools.0.last'],
    ['reversed pool', { pools: [{ first: '10.0.1.9', last: '10.0.1.5' }] }, 'pools.0.last'],
    ['overlapping pools', {
      pools: [{ first: '10.0.1.5', last: '10.0.1.9' }, { first: '10.0.1.9', last: '10.0.1.20' }],
    }, 'pools.1.first'],
    ['reservation with no IP', { reservations: [{ identifier: '00:11:22:33:44:55', ip: '', hostname: '' }] }, 'reservations.0.ip'],
    ['same MAC written two ways', {
      reservations: [
        { identifier: '00:11:22:33:44:AA', ip: '10.0.1.5', hostname: '' },
        { identifier: '00-11-22-33-44-aa', ip: '10.0.1.6', hostname: '' },
      ],
    }, 'reservations.1.identifier'],
    ['same IP twice', {
      reservations: [
        { identifier: '00:11:22:33:44:aa', ip: '10.0.1.5', hostname: '' },
        { identifier: '00:11:22:33:44:bb', ip: '10.0.1.5', hostname: '' },
      ],
    }, 'reservations.1.ip'],
    ['option with neither name nor code', { options: [{ name: '', code: '', data: 'x', space: '' }] }, 'options.0.name'],
    ['option with no value', { options: [{ name: 'routers', code: '', data: '', space: '' }] }, 'options.0.data'],
    ['v4 option code out of range', { options: [{ name: '', code: '255', data: 'x', space: '' }] }, 'options.0.code'],
  ])('rejects %s', (_, over, key) => {
    expect(Object.keys(validateScope(form(over)))).toEqual([key]);
  });

  test('delegation length must fit inside its pool', () => {
    const pd = (delegated_len: string) =>
      validateScope(form6({ pd_pools: [{ prefix: '2001:db8:f000::/36', delegated_len }] }));
    expect(pd('56')).toEqual({});
    expect(Object.keys(pd('32'))).toEqual(['pd_pools.0.delegated_len']);
    expect(Object.keys(pd(''))).toEqual(['pd_pools.0.delegated_len']);
  });
});

describe('validateTemplate timers', () => {
  const t = (over: object) => Object.keys(validateTemplate({ ...templateToForm(), name: 't', ...over }));
  test('all optional', () => expect(t({})).toEqual([]));
  test('renew < rebind < valid', () => {
    expect(t({ renew: '900', rebind: '1800', valid: '3600' })).toEqual([]);
    expect(t({ renew: '1800', rebind: '1800' })).toEqual(['renew']);
    expect(t({ rebind: '3600', valid: '3600' })).toEqual(['rebind']);
  });
  test.each(['0', '-5', '1.5', '1h', '99999999999'])('rejects %s', (valid) => expect(t({ valid })).toEqual(['valid']));
  test('preferred lifetime applies to v6 only', () => {
    expect(t({ ip_family: 6, preferred: '7200', valid: '3600' })).toEqual(['preferred']);
    expect(t({ ip_family: 4, preferred: 'junk' })).toEqual([]);
  });
});

describe('request bodies', () => {
  test('v4 never sends v6-only fields, even if typed before switching family', () => {
    const b = scopeBody(form({ preferred: '600', pd_pools: [{ prefix: '2001:db8::/36', delegated_len: '56' }] }));
    expect(b.preferred_lifetime_seconds).toBeNull();
    expect(b.pd_pools).toBeNull();
  });

  test('reservations carry the identifier of their family, normalised', () => {
    expect(scopeBody(form({
      reservations: [{ identifier: '00-11-22-33-44-AA', ip: '10.0.1.5', hostname: '' }],
    })).reservations).toEqual([{ mac: '00:11:22:33:44:aa', ip: '10.0.1.5' }]);
    expect(scopeBody(form6({
      reservations: [{ identifier: '00:03:00:01:AA', ip: '2001:db8:1::5', hostname: 'h' }],
    })).reservations).toEqual([{ duid: '00:03:00:01:aa', ip: '2001:db8:1::5', hostname: 'h' }]);
  });

  test('an unedited scope has no changes; an edit sends only its own field', () => {
    const s = scope({ options: [{ code: 6, data: '10.0.0.53' }], valid_lifetime_seconds: 3600 });
    const before = scopeBody(scopeToForm(s));
    expect(changedFields(before, scopeBody(scopeToForm(s)))).toEqual({});
    expect(changedFields(before, scopeBody({ ...scopeToForm(s), description: 'x' }))).toEqual({ description: 'x' });
  });

  test('clearing a timer and unlinking a template send null', () => {
    const s = scope({ valid_lifetime_seconds: 3600, template_id: 't1' });
    const after = scopeBody({ ...scopeToForm(s), valid: '', template_id: null });
    expect(changedFields(scopeBody(scopeToForm(s)), after)).toEqual({
      valid_lifetime_seconds: null, template_id: null,
    });
  });

  test('keys the form does not show survive an edit; cleared ones are dropped', () => {
    const orig = { name: 'routers', code: 3, data: '10.0.1.1', 'always-send': true };
    const f = templateToForm({
      id: 't', fabric_id: 'f', name: 't', ip_family: 4, description: null, options: [orig],
      valid_lifetime_seconds: null, renew_timer_seconds: null,
      rebind_timer_seconds: null, preferred_lifetime_seconds: null,
    });
    f.options[0] = { ...f.options[0], code: '', data: '10.0.1.2' };
    expect(templateBody(f).options).toEqual([{ name: 'routers', data: '10.0.1.2', 'always-send': true }]);
  });
});

test('describeKeaValue', () => {
  expect(describeKeaValue(null)).toEqual(['not set']);
  expect(describeKeaValue([])).toEqual(['none']);
  expect(describeKeaValue(3600)).toEqual(['3600']);
  expect(describeKeaValue([{ pool: '10.0.1.5 - 10.0.1.9' }])).toEqual(['10.0.1.5 - 10.0.1.9']);
  expect(describeKeaValue([{ code: 6, data: '10.0.0.53' }])).toEqual(['option 6 = 10.0.0.53']);
  expect(describeKeaValue([{ 'hw-address': 'aa', 'ip-address': '10.0.1.5', hostname: 'h' }])).toEqual(['aa → 10.0.1.5 (h)']);
  expect(describeKeaValue([{ duid: 'bb', 'ip-addresses': ['::5'] }])).toEqual(['bb → ::5']);
  expect(describeKeaValue([{ prefix: '2001:db8::', 'prefix-len': 36, 'delegated-len': 56 }])).toEqual(['2001:db8::/36 → /56']);
});

describe('deleteReachedKea', () => {
  const entry = (over: Partial<PushHistoryEntry>): PushHistoryEntry => ({
    id: 'h', operation: 'delete', kea_subnet_id: 1, status: 'ok', error: null,
    duration_ms: 1, attempted_at: '', ...over,
  });
  test('confirmed', () => expect(deleteReachedKea([entry({})])).toEqual({ ok: true, error: null }));
  test('refused', () => {
    expect(deleteReachedKea([entry({ status: 'error', error: 'boom' })])).toEqual({ ok: false, error: 'boom' });
  });
  test('never attempted: a disabled server records nothing', () => {
    expect(deleteReachedKea([entry({ operation: 'update' })]).ok).toBe(false);
    expect(deleteReachedKea([]).ok).toBe(false);
  });
});

test('isSyncable matches what the reconcile sync acts on', () => {
  const e = (status: string, ip_source: string | null, reservation_ip = '10.0.1.5'): ReconcileEntry => ({
    status, ip_source, reservation_ip, identifier: '', ip_address_id: null, note: null,
  });
  expect(isSyncable(e('unbacked', null))).toBe(true);
  expect(isSyncable(e('clean', 'dhcp'))).toBe(true);
  expect(isSyncable(e('clean', 'reservation'))).toBe(false);
  expect(isSyncable(e('collision', 'static'))).toBe(false);
  expect(isSyncable(e('mac_mismatch', 'dhcp'))).toBe(false);
  expect(isSyncable(e('unbacked', null, 'junk'))).toBe(false);
});

test('driftStatus fills in only what is certain', () => {
  expect(driftStatus(scope())).toBe('never_pushed');
  expect(driftStatus(scope({ kea_subnet_id: 4 }))).toBeNull();
  expect(driftStatus(scope({ kea_subnet_id: 4, last_diff_status: 'drifted' }))).toBe('drifted');
});

describe('push and comparison wording', () => {
  const push = (status: PushResult['status'], error: string | null = null): PushResult =>
    ({ scope_id: 's', kea_subnet_id: 1, status, error });

  test('bulk summary separates failures, warnings and clean pushes', () => {
    expect(bulkPushSummary([push('ok'), push('ok')])).toEqual({ type: 'success', text: 'Pushed 2 of 2.' });
    expect(bulkPushSummary([push('ok'), push('ok', 'warning: x')]))
      .toEqual({ type: 'warning', text: 'Pushed 2 of 2, 1 with a warning.' });
    expect(bulkPushSummary([push('ok', 'warning: x'), push('error', 'y'), push('unsupported', 'z')]).text)
      .toMatch(/^2 of 3 did not finish/);
  });

  test('a comparison that ran but missed one part is not reported as failed', () => {
    const diff = (kea_subnet: DiffResult['kea_subnet']): DiffResult =>
      ({ scope_id: 's', kea_subnet_id: 1, status: 'error', dcim_subnet: {}, kea_subnet, delta: {}, error: 'x' });
    expect(diffProblem(diff({ id: 1 }))).toEqual({ type: 'warning', header: 'Some settings could not be compared' });
    expect(diffProblem(diff(null))).toEqual({ type: 'error', header: 'Kea could not be compared' });
  });
});
