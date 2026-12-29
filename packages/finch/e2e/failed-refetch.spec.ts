// A page that has loaded must keep its content and open forms when a later
// refetch fails. The API is mocked, so that one request can fail on demand.
import { test, expect, type Locator, type Page } from '@playwright/test';

test.use({ storageState: { cookies: [], origins: [] } });

const site = { id: 's1', code: 'S1', name: 'Site one' };
const rollup = {
  u_used: 0, u_total: 42, u_free: 42, u_pct: 0, kw_max_sum: null, kw_current: null, kw_pct: null,
  racks_total: 0, racks_with_kw_rating: 0,
};
const timers = {
  valid_lifetime_seconds: null, renew_timer_seconds: null, rebind_timer_seconds: null, preferred_lifetime_seconds: null,
};
const scope = {
  ...timers, id: 'sc1', dhcp_server_id: 'd1', subnet_id: null, template_id: null, name: 'Scope one', ip_family: 4,
  prefix: '192.0.2.0/24', pools: [], pd_pools: null, options: [], reservations: [], enabled: true, description: null,
  kea_subnet_id: null, last_diff_at: null, last_diff_status: null, deleted_at: null,
  created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
};
const list = (...items: unknown[]) => ({ items, total: items.length, page: 1, page_size: 200 });

const API: Record<string, unknown> = {
  '/auth/me': { user: { id: 'u1', email: 'user@example.test' }, capabilities: ['*'] },
  '/ipam/fabrics': list({ id: 'f1', name: 'Fabric one', slug: 'fabric-one' }),
  '/dashboards/buildings/b1': {
    building: { id: 'b1', site_id: 's1', code: 'B1', name: 'Building one' }, site, capacity: rollup, floors: [],
  },
  '/dashboards/racks/r1': {
    rack: { id: 'r1', site_id: 's1', row_id: 'w1', name: 'Rack one', code: 'R1', u_height: 42, max_kw: null, serial: null },
    capacity: null, power_chain: { per_asset: {}, pdus: [] }, assets: [],
  },
  '/dashboards/forecast/racks/r1': null,
  '/ipam/vrfs/v1': { id: 'v1', fabric_id: 'f1', name: 'VRF one', route_target: null, description: null, is_default: false },
  '/ipam/fabrics/f1': { id: 'f1', name: 'Fabric one', slug: 'fabric-one', catalog_transfer_acl: null },
  '/ipam/dhcp/servers': list({
    id: 'd1', name: 'Kea one', fabric_id: 'f1', kea_url: 'http://kea.example.test', auth_username: null, enabled: true,
    last_sync_at: null, last_sync_status: null, last_sync_error: null, last_sync_lease_count: null,
  }),
  '/ipam/dhcp/drift-summary': { fleet: { scopes_total: 0 }, servers: [] },
  '/ipam/dhcp/servers/d1/scopes': list(scope),
  '/ipam/dhcp/scopes/sc1': scope,
  '/dns/catalog-zones': list({
    id: 'c1', fabric_id: 'f1', name: 'catalog.test', enabled: true, signed: false,
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  }),
};

/** Opens the page with `failing` answering 500 once `state.broken` is set. */
async function start(page: Page, path: string, failing: string, broken = false) {
  const state = { broken, failures: 0 };
  await page.route((url) => url.pathname.startsWith('/api/v1/'), (route) => {
    const pathname = new URL(route.request().url()).pathname.replace('/api/v1', '');
    if (state.broken && pathname === failing) {
      state.failures += 1;
      return route.fulfill({ status: 500, json: { detail: 'try later' } });
    }
    return route.fulfill({ json: pathname in API ? API[pathname] : list() });
  });
  await page.addInitScript(() => localStorage.setItem('dcim.token', 'test'));
  await page.clock.install();
  await page.goto(path);
  return state;
}

async function returnToWindow(page: Page) {
  // Past the 30 s staleTime, so that the focus refetches every query.
  await page.clock.fastForward(60_000);
  await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange', { bubbles: true })));
}

const nameIn = (page: Page, dialog: string) =>
  page.getByRole('dialog', { name: dialog }).getByLabel('Name', { exact: true });
const click = (page: Page, name: string) => page.getByRole('button', { name, exact: true }).click();
const dhcp = async (page: Page) => page.getByRole('tab', { name: 'DHCP' }).click();

const CASES: { what: string; path: string; failing: string; open: (page: Page) => Promise<Locator> }[] = [
  {
    what: 'building', path: '/buildings/b1', failing: '/dashboards/buildings/b1',
    open: async (page) => { await click(page, 'Add floor'); return nameIn(page, 'Add floor'); },
  },
  {
    what: 'rack', path: '/racks/r1', failing: '/dashboards/racks/r1',
    open: async (page) => { await click(page, 'Edit rack'); return nameIn(page, 'Edit rack'); },
  },
  {
    what: 'VRF', path: '/ipam/vrfs/v1', failing: '/ipam/vrfs/v1',
    open: async (page) => page.getByLabel('Name', { exact: true }),
  },
  {
    what: 'DHCP servers', path: '/ipam', failing: '/ipam/dhcp/servers',
    open: async (page) => { await dhcp(page); await click(page, 'Add Kea server'); return nameIn(page, 'Register Kea DHCP server'); },
  },
  {
    what: 'DHCP scope templates', path: '/ipam', failing: '/ipam/dhcp/scope-templates',
    open: async (page) => {
      await dhcp(page);
      await page.getByRole('tab', { name: 'Scope templates' }).click();
      await click(page, 'Add template');
      return nameIn(page, 'Add scope template');
    },
  },
  {
    what: 'DHCP scopes', path: '/ipam', failing: '/ipam/dhcp/servers/d1/scopes',
    open: async (page) => {
      await dhcp(page); await click(page, 'Kea one'); await click(page, 'Add scope');
      return nameIn(page, 'Add scope to Kea one');
    },
  },
  {
    what: 'DHCP scope', path: '/ipam', failing: '/ipam/dhcp/scopes/sc1',
    open: async (page) => {
      await dhcp(page); await click(page, 'Kea one'); await click(page, 'Scope one'); await click(page, 'Edit');
      return nameIn(page, 'Edit scope Scope one');
    },
  },
];

for (const c of CASES) {
  test(`${c.what}: a failed refetch is reported and keeps the open form`, async ({ page }) => {
    const state = await start(page, c.path, c.failing);
    const field = await c.open(page);
    await field.fill('typed');
    state.broken = true;
    await returnToWindow(page);
    // Wait for the error itself, which comes after the retry.
    await expect(page.getByText(/try later|Failed to load/).first()).toBeAttached();
    await expect(field).toHaveValue('typed');
    await expect(page.getByText(/Could not load/).first()).toBeAttached();
  });
}

test('catalog zone: a query that keeps failing does not interrupt the open form', async ({ page }) => {
  const state = await start(page, '/ipam', '/ipam/fabrics/f1', true);
  await page.getByRole('tab', { name: 'DNS' }).click();
  await page.getByRole('tab', { name: 'Catalog zone' }).click();
  await click(page, 'Edit AXFR ACL');
  const field = page.getByRole('dialog', { name: 'Edit AXFR allowlist' }).getByLabel('Allowed CIDRs');
  await field.fill('192.0.2.0/24');
  const before = state.failures;
  await returnToWindow(page);
  await expect.poll(() => state.failures).toBeGreaterThan(before + 1);
  await expect(field).toHaveValue('192.0.2.0/24');
  // Unmounting the form, however briefly, would have moved the focus.
  await expect(field).toBeFocused();
});
