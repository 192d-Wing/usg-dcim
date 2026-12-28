// A tenant whose role is limited to one organization: submits, sees and
// cancels requests, gives a block back, and sees nothing of anyone else's.
import { test, expect } from '@playwright/test';
import { LirWorld, TENANT_CAPS, button, contextFor, heading, rowOf, said, type LirUser } from './lir-helpers';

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
