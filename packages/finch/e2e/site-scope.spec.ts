// Screens around the site checks of the API: the Move dialog, the asset import
// and acknowledging alerts. The API is mocked, so that it can refuse on demand
// and answer with an asset that old data left in a rack of another site.
import { test, expect, type Page } from '@playwright/test';

test.use({ storageState: { cookies: [], origins: [] } });

const sites: Record<string, object> = {
  s1: { id: 's1', code: 'EAST', name: 'East site' },
  s2: { id: 's2', code: 'WEST', name: 'West site' },
};
const racks = [
  { id: 'r1', site_id: 's1', code: 'E1', name: 'East one', u_height: 42 },
  { id: 'r2', site_id: 's1', code: 'E2', name: 'East two', u_height: 42 },
  { id: 'r3', site_id: 's2', code: 'W1', name: 'West one', u_height: 42 },
];
const asset = (id: string, site_id: string, u: number) => ({
  id, site_id, name: id, hostname: null, kind: 'server', manufacturer: null, model: null, serial: null,
  rack_position_u: u, rack_units: 1, face: 'front', mount: 'rack', lifecycle_state: 'active', open_alerts: 0,
});
/** As the API lists an asset at a site that the user may not see. */
const restricted = (id: string, u: number | null, units: number) => ({
  id, rack_position_u: u, rack_units: units, face: 'front', mount: 'rack', restricted: true,
  site_id: null, name: null, hostname: null, kind: null, manufacturer: null, model: null, serial: null,
  pdu_side: null, psu_count: null, port_count: null, lifecycle_state: null, open_alerts: null,
  freshness: null, redundancy: null,
});
const alert = (id: string) => ({
  id, site_id: 's1-long-id', severity: 'major', state: 'firing', summary: id, first_seen_at: '2026-01-01T00:00:00Z',
});
const list = (items: unknown[]) => ({ items, total: items.length, page: 1, page_size: 200 });

/** Mocks the API and returns the bodies of all writes. */
async function mock(page: Page, inRack: Record<string, unknown[]> = {}, moveStatus = 200) {
  const writes: { path: string; body: any }[] = [];
  await page.route((url) => url.pathname.startsWith('/api/v1/'), (route) => {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname.replace('/api/v1', '');
    if (request.method() !== 'GET') {
      writes.push({ path, body: request.postDataJSON() });
      if (path === '/alerts/a2/ack') return route.fulfill({ status: 409, json: { detail: 'alert is no longer firing' } });
      if (path === '/inventory/assets/bulk') {
        return route.fulfill({ json: { inserted: 1, updated: 0, failed: 1, errors: [{ row: 1, error: 'refused' }] } });
      }
      if (moveStatus !== 200) return route.fulfill({ status: moveStatus, json: { detail: 'placement U9-U9 collides' } });
      return route.fulfill({ json: {} });
    }
    if (path === '/auth/me') {
      return route.fulfill({ json: { user: { id: 'u1', email: 'user@example.test' }, capabilities: ['*'] } });
    }
    const rack = racks.find((r) => path === `/dashboards/racks/${r.id}`);
    if (rack) {
      return route.fulfill({ json: {
        rack: { ...rack, row_id: 'w1', max_kw: null, serial: null },
        capacity: null, power_chain: { per_asset: {}, pdus: [] },
        assets: inRack[rack.id] ?? (rack.id === 'r1' ? [asset('east-srv', 's1', 1), asset('west-srv', 's2', 5)] : []),
      } });
    }
    if (path === '/stencils') return route.fulfill({ json: { palette: {}, stencils: [] } });
    if (path === '/dashboards/forecast/racks/r1') return route.fulfill({ json: null });
    if (path.startsWith('/inventory/sites/')) return route.fulfill({ json: sites[path.split('/')[3]] });
    if (path === '/inventory/sites') return route.fulfill({ json: list(Object.values(sites)) });
    if (path === '/inventory/racks') {
      return route.fulfill({ json: list(racks.filter((r) => r.site_id === url.searchParams.get('site_id'))) });
    }
    if (path === '/alerts') return route.fulfill({ json: list([alert('a1'), alert('a2')]) });
    return route.fulfill({ json: list([]) });
  });
  await page.addInitScript(() => localStorage.setItem('dcim.token', 'test'));
  return writes;
}

for (const [name, site, offered, refused] of [
  ['east-srv', 'EAST · East site', /^E2 /, /^W1 /],
  ['west-srv', 'WEST · West site', /^W1 /, /^E\d /],
] as const) {
  test(`Move offers ${name} only racks at its own site`, async ({ page }) => {
    const writes = await mock(page);
    await page.goto('/racks/r1');
    await page.getByRole('button', { name: `Move ${name}` }).click();
    const modal = page.getByRole('dialog', { name: `Move ${name}` });
    await expect(modal.getByTestId('move-asset-site')).toContainText(site);
    await expect(modal.getByLabel('Target site')).toHaveCount(0);

    await modal.getByRole('button', { name: /Target rack/ }).click();
    await expect(page.getByRole('option', { name: offered })).toBeVisible();
    await expect(page.getByRole('option', { name: refused })).toHaveCount(0);
    await page.getByRole('option', { name: offered }).click();
    await modal.getByRole('button', { name: 'Move', exact: true }).click();
    await expect(page.getByText(new RegExp(`Moved ${name}`))).toBeVisible();
    expect(writes).toEqual([{
      path: `/inventory/assets/${name}`,
      body: { rack_id: name === 'east-srv' ? 'r2' : 'r3', rack_position_u: name === 'east-srv' ? 1 : 5, face: 'front' },
    }]);
  });
}

test('asset import names wrong values and numbers rows as in the file', async ({ page }) => {
  const writes = await mock(page);
  await page.goto('/import');
  await expect(page.getByText('New assets are assigned to this site.')).toBeVisible();
  await page.getByRole('button', { name: /^Site/ }).click();
  await page.getByRole('option', { name: /EAST/ }).click();

  const upload = (csv: string) => page.locator('input[type="file"]').first()
    .setInputFiles({ name: 'assets.csv', mimeType: 'text/csv', buffer: Buffer.from(csv) });
  await upload('name,kind,lifecycle_state\nsrv1,server,active\nsrv2,server,Active\n');
  await expect(page.getByText(
    'row 3: lifecycle_state "Active" is not one of: planned, staged, active, maintenance, decommissioned, retired',
  )).toBeVisible();
  await expect(page.getByRole('button', { name: 'Import 2 rows' })).toBeDisabled();
  expect(writes).toEqual([]);

  await page.getByRole('button', { name: 'Clear' }).click();
  await upload('name,kind\nsrv1,server\nsrv2,server\n');
  await page.getByRole('button', { name: 'Import 2 rows' }).click();
  await expect(page.getByText('row 3: refused')).toBeVisible();
});

test('acknowledging shows why the server refused', async ({ page }) => {
  await mock(page);
  await page.goto('/alerts');
  for (const id of ['a1', 'a2']) await page.getByRole('checkbox', { name: `Select alert ${id}` }).check({ force: true });
  await page.getByRole('button', { name: 'Acknowledge', exact: true }).click();
  await expect(page.getByText('Acknowledged 1, 1 failed: alert is no longer firing')).toBeVisible();
});

test('a restricted asset is a taken place without actions', async ({ page }) => {
  await mock(page, { r1: [asset('east-srv', 's1', 1), restricted('hidden', 30, 2), restricted('loose', null, 1)] });
  await page.goto('/racks/r1');
  await expect(page.getByTestId('restricted-asset')).toHaveText('In use (another site)');
  await page.getByTestId('restricted-asset').click();
  const rows = page.getByRole('table').filter({ has: page.getByRole('columnheader', { name: 'Hostname' }) })
    .getByRole('row', { name: /In use \(another site\)/ });
  await expect(rows).toHaveCount(2);
  await expect(rows.getByRole('button')).toHaveCount(0);
  await rows.first().click();
  await expect(page).toHaveURL(/\/racks\/r1$/);
  await expect(page.getByRole('button', { name: /^Move / })).toHaveCount(1);

  await page.getByRole('button', { name: 'Edit rack' }).click();
  const edit = page.getByRole('dialog', { name: 'Edit rack' });
  await edit.getByRole('button', { name: '24U' }).click();
  await expect(edit.getByText('In use (another site) (U30–U31)')).toBeVisible();
  await page.keyboard.press('Escape');

  await page.getByRole('button', { name: 'Add device' }).first().click();
  const add = page.getByRole('dialog', { name: 'Add device to rack' });
  await add.getByLabel('Name', { exact: true }).fill('new');
  await add.getByLabel(/Position U/).fill('31');
  await add.getByRole('button', { name: 'Add device' }).click();
  await expect(add.getByText(/Slots already occupied: U31/)).toBeVisible();
});

test('Move counts a restricted asset in the target rack as taken', async ({ page }) => {
  await mock(page, { r1: [asset('east-srv', 's1', 1)], r2: [restricted('hidden', 30, 2)] });
  await page.goto('/racks/r1');
  await page.getByRole('button', { name: 'Move east-srv' }).click();
  const modal = page.getByRole('dialog', { name: 'Move east-srv' });
  await modal.getByRole('button', { name: /Target rack/ }).click();
  await page.getByRole('option', { name: /^E2 / }).click();
  await modal.getByLabel('Position U', { exact: true }).fill('31');
  await expect(modal.getByText('U31 already occupied on the front face.')).toBeVisible();
  await expect(modal.getByRole('button', { name: 'Move', exact: true })).toBeDisabled();
});

test('Move shows why the server refused', async ({ page }) => {
  await mock(page, {}, 409);
  await page.goto('/racks/r1');
  await page.getByRole('button', { name: 'Move east-srv' }).click();
  const modal = page.getByRole('dialog', { name: 'Move east-srv' });
  await modal.getByLabel('Position U', { exact: true }).fill('9');
  await modal.getByRole('button', { name: 'Move', exact: true }).click();
  await expect(page.getByText('placement U9-U9 collides')).toBeVisible();
  await expect(modal).toBeVisible();
});
