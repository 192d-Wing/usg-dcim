// A tenant whose role is limited to one organization: submits, sees and
// cancels requests, gives a block back, and sees nothing of anyone else's.
import { randomUUID } from 'node:crypto';
import { test, expect } from '@playwright/test';
import { ASN_EDITOR_CAPS, LirWorld, ORG_ADMIN_CAPS, TENANT_CAPS, button, contextFor, heading, rowOf, said, type LirUser } from './lir-helpers';

test.describe.configure({ mode: 'serial' });

let world: LirWorld;
let tenant: LirUser;
let ours: { id: string; name: string };
let theirs: { id: string; name: string };
let pool: { id: string; name: string };
let foreignRequest: string;
let foreignAllocation: string;

test.beforeAll(async ({ baseURL }) => {
  world = await LirWorld.create(baseURL!);
  ours = await world.organization('Tenant');
  theirs = await world.organization('Neighbor');
  tenant = await world.user('tenant', TENANT_CAPS, ours.id);
  pool = await world.pool('Shared', await world.fabric('Source'));
  foreignRequest = (await world.request(theirs.id, pool.id, 'Neighbor waiting')).id;
  const approved = await world.request(theirs.id, pool.id, 'Neighbor approved');
  foreignAllocation = (await world.admin.post(`/lir/requests/${approved.id}/approve`, {})).allocation.id;
});
test.afterAll(async () => { await world?.dispose(); });

test('submits a request, sees it and cancels it', async ({ browser, baseURL }) => {
  const { context, problems } = await contextFor(browser, baseURL!, tenant);
  const page = await context.newPage();
  await page.goto('/lir/request');
  await page.getByLabel('Organization').selectOption({ label: ours.name });
  await page.getByLabel('Preferred pool').selectOption({ label: `${pool.name} (/25 to /30)` });
  await page.getByLabel('Prefix length').fill('29');
  await page.getByLabel('Purpose').fill('data');
  await page.getByLabel('Why you need it').fill('Badge readers');
  await button(page, 'Send request').click();
  await expect(said(page, 'Request sent')).toBeVisible();

  await page.goto('/lir/requests');
  await expect(page.getByText('Badge readers')).toBeVisible();
  await expect(page.getByText(theirs.name)).toHaveCount(0);
  await button(page, 'Cancel request for /29').click();
  const dialog = page.getByRole('dialog', { name: /Cancel this request/ });
  await dialog.getByLabel('Notes').fill('Found space');
  await button(dialog, 'Cancel request').click();
  await expect(said(page, 'Request for /29 cancelled')).toBeVisible();
  await expect(rowOf(page, 'Badge readers').getByText('Cancelled')).toBeVisible();
  expect(problems).toEqual([]);
  await context.close();

  const mine = await (await world.call(tenant.token, 'GET', '/lir/requests')).json();
  expect(mine.total).toBe(1);
  expect(mine.items[0]).toMatchObject({ organization_id: ours.id, status: 'cancelled', decision_notes: 'Found space', purpose: 'data' });
});

test('another organization is out of reach by API', async () => {
  for (const path of ['/lir/requests', '/lir/allocations']) {
    for (const query of ['', `?organization_id=${theirs.id}`, '?limit=200&offset=0', '?limit=200&offset=200']) {
      const r = await world.call(tenant.token, 'GET', path + query);
      expect(r.status()).toBe(200);
      expect(await r.text(), path + query).not.toContain(theirs.id);
    }
  }
  // Past the end: an empty page that still counts only their own.
  const past = await (await world.call(tenant.token, 'GET', '/lir/requests?limit=200&offset=200')).json();
  expect(past).toMatchObject({ items: [], total: 1 });

  const calls: Array<[method: string, path: string, body?: unknown]> = [
    ['GET', `/lir/requests/${foreignRequest}`],
    ['POST', `/lir/requests/${foreignRequest}/cancel`, {}],
    ['GET', `/lir/allocations/${foreignAllocation}`],
    ['POST', `/lir/allocations/${foreignAllocation}/return-request`, { reason: 'x' }],
  ];
  for (const [method, path, body] of calls) {
    expect((await world.call(tenant.token, method, path, body)).status(), `${method} ${path}`).toBe(404);
  }
  // Rights this role does not have, on a row it cannot see.
  for (const verb of ['approve', 'reject']) {
    expect((await world.call(tenant.token, 'POST', `/lir/requests/${foreignRequest}/${verb}`, { reason: 'x' })).status(), verb).toBe(403);
  }
  const submit = await world.call(tenant.token, 'POST', '/lir/requests', {
    organization_id: theirs.id, ip_family: 4, prefix_length: 28, justification: 'x',
  });
  expect(submit.status()).toBe(403);
  const after = await world.admin.get(`/lir/requests/${foreignRequest}`);
  expect(after.status).toBe('pending_approval');
});

test('the organization picker offers only their own', async ({ browser, baseURL }) => {
  const { context } = await contextFor(browser, baseURL!, tenant);
  const page = await context.newPage();
  await page.goto('/lir/request');
  // The first option is the prompt, without a value.
  await expect(page.getByLabel('Organization').locator('option:not([value=""])')).toHaveText([ours.name]);
  await context.close();
});

test('the organization list, its total and single reads show only their own', async () => {
  const list = async (query: string) => {
    const r = await world.call(tenant.token, 'GET', `/organizations${query}`);
    expect(r.status(), query).toBe(200);
    return r.json();
  };
  for (const query of ['', '?page_size=500', '?limit=1&offset=0']) {
    const seen = await list(query);
    expect(seen.items.map((o: { id: string }) => o.id), query).toEqual([ours.id]);
    expect(seen.total, query).toBe(1);
  }
  // Past the end: an empty page that still counts only their own.
  expect(await list('?limit=1&offset=1')).toMatchObject({ items: [], total: 1 });

  expect((await world.call(tenant.token, 'GET', `/organizations/${ours.id}`)).status()).toBe(200);
  const hidden = await world.call(tenant.token, 'GET', `/organizations/${theirs.id}`);
  const missing = await world.call(tenant.token, 'GET', `/organizations/${randomUUID()}`);
  expect(hidden.status()).toBe(404);
  expect(missing.status()).toBe(404);
  expect(await hidden.text()).toBe(await missing.text());
});

test('a limited organization administrator changes only their own', async () => {
  const limited = await world.user('org-admin', ORG_ADMIN_CAPS, ours.id);
  const change = { description: `Changed ${world.run}` };
  expect((await world.call(limited.token, 'PATCH', `/organizations/${ours.id}`, change)).status()).toBe(200);
  expect(await world.admin.get(`/organizations/${ours.id}`)).toMatchObject(change);

  const before = await world.admin.get(`/organizations/${theirs.id}`);
  const refused = await world.call(limited.token, 'PATCH', `/organizations/${theirs.id}`, change);
  expect(refused.status()).toBe(404);
  expect(await refused.text()).not.toContain(theirs.name);
  expect(await world.admin.get(`/organizations/${theirs.id}`)).toEqual(before);

  // Creating and deleting need the right without a limit, even for their own.
  expect((await world.call(limited.token, 'POST', '/organizations', { name: `E2E Refused ${world.run}` })).status()).toBe(403);
  for (const id of [ours.id, theirs.id]) {
    expect((await world.call(limited.token, 'DELETE', `/organizations/${id}`)).status()).toBe(403);
    await world.admin.get(`/organizations/${id}`);
  }
});

for (const failing of [false, true]) {
  test(`saving an ASN keeps an owner that ${failing ? 'could not be loaded' : 'the editor cannot see'}`, async ({ browser, baseURL }) => {
    const editor = await world.user(failing ? 'asn-failing' : 'asn-editor', ASN_EDITOR_CAPS, ours.id);
    const asn = await world.asn(theirs.id);
    const { context } = await contextFor(browser, baseURL!, editor);
    try {
      const page = await context.newPage();
      if (failing) {
        await page.route(/\/api\/v1\/organizations\?/, (r) => r.fulfill({ status: 503, json: { detail: 'unavailable' } }));
      }
      await page.goto('/ipam');
      await page.getByRole('tab', { name: 'BGP peers' }).click();
      const answered = page.waitForResponse(/\/api\/v1\/organizations\?/);
      await page.getByRole('tab', { name: 'ASNs' }).click();
      await answered;
      await button(page, `Edit ${asn.name}`).click();
      const dialog = page.getByRole('dialog', { name: 'Edit ASN' });
      await expect(dialog.getByTestId('asn-organization')).toContainText(`${theirs.id.slice(0, 8)}…`);
      const saving = page.waitForResponse((r) => r.request().method() === 'PATCH' && r.url().endsWith(`/bgp/asns/${asn.id}`));
      await button(dialog, 'Save').click();
      const saved = await saving;
      expect(saved.status()).toBe(200);
      expect(saved.request().postDataJSON()).toMatchObject({ organization_id: theirs.id });
      expect(await saved.json()).toMatchObject({ organization_id: theirs.id });
    } finally {
      await context.close();
      await world.admin.delete(`/bgp/asns/${asn.id}`);
    }
  });
}

test('asks to return a block', async ({ browser, baseURL }) => {
  const request = await world.request(ours.id, pool.id, 'Return me');
  const { allocation } = await world.admin.post(`/lir/requests/${request.id}/approve`, {});
  const { context } = await contextFor(browser, baseURL!, tenant);
  const page = await context.newPage();
  await page.goto('/lir/allocations');
  await expect(heading(page, 'Allocations')).toBeVisible();
  await button(page, `Request return ${allocation.prefix}`).click();
  const dialog = page.getByRole('dialog', { name: /Give this block back/ });
  await dialog.getByLabel('Reason').fill('Building closed');
  await button(dialog, 'Request return').click();
  await expect(said(page, `Return of ${allocation.prefix} requested`)).toBeVisible();
  // Confirming is the registry's part.
  await expect(page.getByRole('button', { name: /^(Confirm return|Retry ARIN)/ })).toHaveCount(0);
  await context.close();
  expect((await world.call(tenant.token, 'POST', `/lir/allocations/${allocation.id}/return-confirm`)).status()).toBe(403);
  expect((await world.admin.get(`/lir/allocations/${allocation.id}`))).toMatchObject({ status: 'return_requested', return_reason: 'Building closed' });
});

test('a value the database cannot hold is refused, not an error', async () => {
  const body = { organization_id: ours.id, ip_family: 4, prefix_length: 28, justification: 'x' };
  const long = await world.call(tenant.token, 'POST', '/lir/requests', { ...body, purpose: 'p'.repeat(33) });
  expect(long.status()).toBe(422);
  expect(await long.json()).toEqual({ detail: 'a value is longer than allowed' });
  const nul = await world.call(tenant.token, 'POST', '/lir/requests', { ...body, justification: 'a\u0000b' });
  expect(nul.status()).toBe(422);
  expect(await nul.json()).toEqual({ detail: 'a value contains a character that cannot be stored' });
  expect((await world.call(tenant.token, 'POST', '/lir/requests', { ...body, purpose: 'p'.repeat(32) })).status()).toBe(201);
});
