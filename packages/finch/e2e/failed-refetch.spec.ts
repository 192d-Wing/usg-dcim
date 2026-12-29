// A page that has loaded must keep its content and open forms when a later
// refetch fails, unless the answer is 403 or 404: then the error replaces them.
// The API is mocked, so that one request can fail on demand.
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
  ...timers, id: 'sc1', dhcp_server_id: 'd1', subnet_id: 'n1', template_id: null, name: 'Scope one', ip_family: 4,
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
  '/ipam/dhcp/scopes/sc1/reconcile': {
    scope_id: 'sc1', subnet_id: 'n1', total: 1, counts: { unbacked: 1 },
    entries: [{
      reservation_ip: '192.0.2.50', identifier: '02:00:00:00:00:01', status: 'unbacked',
      ip_address_id: null, ip_source: null, note: null,
    }],
  },
  '/dns/servers': list({
    id: 'n1', name: 'Auth one', site_id: 's1', fabric_id: 'f1', role: 'auth', unicast_ip: '192.0.2.53', enabled: true,
    last_render_at: null,
  }),
  '/dns/catalog-zones': list({
    id: 'c1', fabric_id: 'f1', name: 'catalog.test', enabled: true, signed: false,
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  }),
};

/** Opens the page with `failing` answering `state.status` once `state.broken` is set. */
async function start(page: Page, path: string, failing: string, broken = false) {
  const state = { broken, status: 500, failures: 0 };
  await page.route((url) => url.pathname.startsWith('/api/v1/'), (route) => {
    const pathname = new URL(route.request().url()).pathname.replace('/api/v1', '');
    if (state.broken && pathname === failing) {
      state.failures += 1;
      // Without a detail the client passes the axios error through unchanged.
      return route.fulfill({ status: state.status, json: state.status === 404 ? {} : { detail: 'try later' } });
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

// `loaded` is text that only the loaded content has; `error` is what replaces it.
const CASES: {
  what: string; path: string; failing: string; loaded: string; error: string; open: (page: Page) => Promise<Locator>;
}[] = [
  {
    what: 'building', path: '/buildings/b1', failing: '/dashboards/buildings/b1',
    loaded: 'Add floor', error: 'Failed to load building.',
    open: async (page) => { await click(page, 'Add floor'); return nameIn(page, 'Add floor'); },
  },
  {
    what: 'rack', path: '/racks/r1', failing: '/dashboards/racks/r1',
    loaded: 'Edit rack', error: 'Failed to load rack.',
    open: async (page) => { await click(page, 'Edit rack'); return nameIn(page, 'Edit rack'); },
  },
  {
    what: 'VRF', path: '/ipam/vrfs/v1', failing: '/ipam/vrfs/v1',
    loaded: 'VRF one', error: 'Failed to load VRF.',
    open: async (page) => page.getByLabel('Name', { exact: true }),
  },
  {
    what: 'DHCP servers', path: '/ipam', failing: '/ipam/dhcp/servers',
    loaded: 'Kea one', error: 'Could not load DHCP servers',
    open: async (page) => { await dhcp(page); await click(page, 'Add Kea server'); return nameIn(page, 'Register Kea DHCP server'); },
  },
  {
    what: 'DHCP scope templates', path: '/ipam', failing: '/ipam/dhcp/scope-templates',
    loaded: 'Add template', error: 'Could not load scope templates',
    open: async (page) => {
      await dhcp(page);
      await page.getByRole('tab', { name: 'Scope templates' }).click();
      await click(page, 'Add template');
      return nameIn(page, 'Add scope template');
    },
  },
  {
    what: 'DHCP scopes', path: '/ipam', failing: '/ipam/dhcp/servers/d1/scopes',
    loaded: 'Scope one', error: 'Could not load scopes',
    open: async (page) => {
      await dhcp(page); await click(page, 'Kea one'); await click(page, 'Add scope');
      return nameIn(page, 'Add scope to Kea one');
    },
  },
  {
    what: 'DHCP scope', path: '/ipam', failing: '/ipam/dhcp/scopes/sc1',
    loaded: 'Push to Kea', error: 'Could not load the scope',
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

  for (const status of [403, 404]) {
    test(`${c.what}: a refetch answered with ${status} replaces the loaded content`, async ({ page }) => {
      const state = await start(page, c.path, c.failing);
      const field = await c.open(page);
      await expect(page.getByText(c.loaded).first()).toBeAttached();
      Object.assign(state, { broken: true, status });
      await returnToWindow(page);
      await expect(page.getByText(c.error, { exact: true })).toBeVisible();
      await expect(field).toHaveCount(0);
      await expect(page.getByText(c.loaded)).toHaveCount(0);
    });
  }
}

for (const status of [500, 403, 404]) {
  test(`IPAM check: a refetch answered with ${status} ${status === 500 ? 'keeps' : 'replaces'} the report`, async ({ page }) => {
    const state = await start(page, '/ipam', '/ipam/dhcp/scopes/sc1/reconcile');
    await dhcp(page); await click(page, 'Kea one'); await click(page, 'Scope one');
    await page.getByRole('tab', { name: 'IPAM check' }).click();
    await click(page, 'Record in IPAM');
    const dialog = page.getByRole('dialog', { name: 'Record reservations in IPAM?' });
    await expect(dialog).toBeVisible();
    Object.assign(state, { broken: true, status });
    await returnToWindow(page);
    await expect(page.getByText('Could not load the IPAM check')).toBeAttached();
    await expect(dialog).toHaveCount(status === 500 ? 1 : 0);
    await expect(page.getByText('192.0.2.50')).toHaveCount(status === 500 ? 1 : 0);
  });
}

for (const failing of ['/dns/catalog-zones', '/ipam/fabrics/f1', '/dns/servers']) {
  for (const status of [500, 403, 404]) {
    test(`catalog zone: ${failing} answered with ${status} ${status === 500 ? 'keeps' : 'replaces'} the panel`, async ({ page }) => {
      const state = await start(page, '/ipam', failing);
      await page.getByRole('tab', { name: 'DNS' }).click();
      await page.getByRole('tab', { name: 'Catalog zone' }).click();
      await click(page, 'Edit AXFR ACL');
      const field = page.getByRole('dialog', { name: 'Edit AXFR allowlist' }).getByLabel('Allowed CIDRs');
      await field.fill('192.0.2.0/24');
      Object.assign(state, { broken: true, status });
      await returnToWindow(page);
      if (status === 500) {
        // The first try and its retry.
        await expect.poll(() => state.failures).toBeGreaterThan(1);
        await expect(field).toHaveValue('192.0.2.0/24');
      } else {
        await expect(page.getByText('Could not load the catalog zone')).toBeVisible();
        await expect(field).toHaveCount(0);
        await expect(page.getByText('catalog.test')).toHaveCount(0);
      }
    });
  }
}

test('catalog zone: a fabric that was never readable does not hide the panel', async ({ page }) => {
  const state = await start(page, '/ipam', '/ipam/fabrics/f1', true);
  state.status = 403;
  await page.getByRole('tab', { name: 'DNS' }).click();
  await page.getByRole('tab', { name: 'Catalog zone' }).click();
  await expect(page.getByText('catalog.test').first()).toBeVisible();
});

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
