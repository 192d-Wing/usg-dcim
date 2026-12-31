// The registry's side: pools and their source blocks, decisions, returns and
// moves, through the LIR app.
import { randomUUID } from 'node:crypto';
import { test, expect, type BrowserContext, type Page } from '@playwright/test';
import { LirWorld, OPERATOR_CAPS, OWN_REQUEST, OWN_REQUEST_NOTE, POOL_ADMIN_CAPS, button, contextFor, heading, rowOf, said, type LirUser } from './lir-helpers';

test.describe.configure({ mode: 'serial' });

let world: LirWorld;
let operator: LirUser;
let org: { id: string; name: string };
let first: { id: string; name: string; block: { id: string; prefix: string } };
let fabric: { id: string; vrfId: string; label: string };
let context: BrowserContext;
let problems: string[];
let page: Page;

/** 10.1.2.0/24 becomes "10.1.2." */
const within = (prefix: string) => prefix.slice(0, prefix.lastIndexOf('.') + 1);

test.beforeAll(async ({ browser, baseURL }) => {
  world = await LirWorld.create(baseURL!);
  operator = await world.user('operator', OPERATOR_CAPS);
  org = await world.organization('Customer');
  fabric = await world.fabric('Campus');
  first = await world.pool('First', fabric);
  ({ context, problems } = await contextFor(browser, baseURL!, operator));
});
test.beforeEach(async () => { page = await context.newPage(); });
test.afterEach(async () => {
  await page.close();
  expect(problems).toEqual([]);
});
test.afterAll(async () => {
  await context?.close();
  await world?.dispose();
});

test('creates a pool, attaches a block, approves from it instead of the preferred pool', async () => {
  const block = await world.block(fabric);
  const name = `E2E Second ${world.run}`;
  await page.goto('/lir/pools');
  await button(page, 'New pool').click();
  const dialog = page.getByRole('dialog', { name: 'New pool' });
  await dialog.getByLabel('Name', { exact: true }).fill(name);
  await dialog.getByLabel('Short name').fill(`e2e-second-${world.run}`);
  await dialog.getByLabel('Largest block').fill('26');
  await dialog.getByLabel('Smallest block').fill('29');
  await button(dialog, 'Create pool').click();
  await expect(said(page, `Pool ${name} created`)).toBeVisible();
  await page.getByRole('combobox', { name: 'Add a source block' }).fill(block.prefix);
  // The fabric too: another one can have the same prefix.
  await page.getByRole('option').filter({ hasText: block.prefix }).filter({ hasText: `E2E Campus ${world.run}` }).click();
  await button(page, 'Add source block').click();
  await expect(said(page, `Source block added to ${name}`)).toBeVisible();
  await expect(rowOf(page, block.prefix)).toBeVisible();

  const request = await world.request(org.id, first.id, `Override ${world.run}`, 27);
  await page.goto('/lir/approvals');
  await page.getByRole('button', { name: new RegExp(`/27.*${org.name}`, 's') }).click();
  await expect(page.getByText(`Override ${world.run}`)).toBeVisible();
  await page.getByLabel('Take the block from').selectOption({ label: `${name} (/26 to /29)` });
  await page.getByLabel('Notes').fill('Second pool has room');
  await button(page, 'Approve').click();
  const answer = said(page, `Approved. ${org.name} gets`);
  await expect(answer).toBeVisible();
  await expect(answer).toContainText(within(block.prefix));

  const decided = await world.admin.get(`/lir/requests/${request.id}`);
  expect(decided).toMatchObject({ status: 'approved', pool_id: first.id, decision_notes: 'Second pool has room' });
  expect(decided.approved_pool_id).not.toBe(first.id);
});

test('rejects a request with a reason', async () => {
  const request = await world.request(org.id, first.id, `Reject ${world.run}`, 26);
  await page.goto('/lir/approvals');
  await page.getByRole('button', { name: new RegExp(`/26.*${org.name}`, 's') }).click();
  await button(page, 'Reject').click();
  const dialog = page.getByRole('dialog', { name: /Reject this request/ });
  await dialog.getByLabel('Reason').fill('Use the existing block');
  await button(dialog, 'Reject request').click();
  await expect(said(page, `Request for /26 from ${org.name} rejected`)).toBeVisible();
  expect(await world.admin.get(`/lir/requests/${request.id}`)).toMatchObject({ status: 'rejected', decision_notes: 'Use the existing block' });
});

test('nobody approves their own request, but they may reject it', async () => {
  const mine = async (justification: string, prefixLength: number): Promise<string> => {
    const r = await world.call(operator.token, 'POST', '/lir/requests', {
      organization_id: org.id, pool_id: first.id, ip_family: 4, prefix_length: prefixLength, justification,
    });
    expect(r.status()).toBe(201);
    return (await r.json()).id;
  };
  const id = await mine(`Own ${world.run}`, 30);
  await page.goto('/lir/approvals');
  await page.getByRole('button', { name: new RegExp(`/30.*${org.name}`, 's') }).click();
  await expect(page.getByText(`Own ${world.run}`)).toBeVisible();
  await expect(page.getByText(OWN_REQUEST_NOTE)).toBeVisible();
  await expect(button(page, 'Approve')).toHaveCount(0);

  const refused = await world.call(operator.token, 'POST', `/lir/requests/${id}/approve`, {});
  expect(refused.status()).toBe(403);
  expect(await refused.json()).toEqual(OWN_REQUEST);
  expect(await world.admin.get(`/lir/requests/${id}`)).toMatchObject({ status: 'pending_approval' });

  await button(page, 'Reject').click();
  const dialog = page.getByRole('dialog', { name: /Reject this request/ });
  await dialog.getByLabel('Reason').fill('Sent by mistake');
  await button(dialog, 'Reject request').click();
  await expect(said(page, `Request for /30 from ${org.name} rejected`)).toBeVisible();

  // Another person can approve what this one asks for.
  const second = await mine(`Own again ${world.run}`, 30);
  await world.approve(second);
  expect(await world.admin.get(`/lir/requests/${second}`)).toMatchObject({ status: 'approved' });
});

test('moves an unassigned block, then confirms a return', async () => {
  const target = await world.fabric('Target');
  const request = await world.request(org.id, first.id, `Move ${world.run}`);
  const { allocation } = await world.approve(request.id);
  expect(allocation.prefix.startsWith(within(first.block.prefix))).toBe(true);

  await page.goto('/lir/unassigned');
  await button(page, `Move ${allocation.prefix}`).click();
  const move = page.getByRole('dialog', { name: /Move this block/ });
  await move.getByLabel('Fabric').selectOption({ label: target.label });
  await move.getByLabel('VRF').selectOption({ label: 'main (default)' });
  await button(move, 'Move block').click();
  await expect(said(page, `${allocation.prefix} moved to ${target.label}`)).toBeVisible();
  expect(await world.admin.get(`/ipam/supernets/${allocation.tenant_supernet_id}`)).toMatchObject({ fabric_id: target.id, vrf_id: target.vrfId });

  await world.admin.post(`/lir/allocations/${allocation.id}/return-request`, { reason: 'Done' });
  await page.goto('/lir/allocations');
  await expect(heading(page, 'Allocations')).toBeVisible();
  await button(page, `Confirm return ${allocation.prefix}`).click();
  const confirm = page.getByRole('dialog', { name: /Confirm the return/ });
  await button(confirm, 'Confirm return').click();
  await expect(said(page, `${allocation.prefix} returned`)).toBeVisible();
  expect(await world.admin.get(`/lir/allocations/${allocation.id}`)).toMatchObject({ status: 'returned' });
  // The former tenant holds nothing any more.
  expect((await world.call(operator.token, 'GET', `/ipam/supernets/${allocation.tenant_supernet_id}`)).status()).toBe(404);
});

test('a block with a subnet is not returned until the subnet is deleted', async () => {
  const request = await world.request(org.id, first.id, `In use ${world.run}`);
  const { allocation } = await world.approve(request.id);
  const supernet = `/ipam/supernets/${allocation.tenant_supernet_id}`;
  const subnet = await world.admin.post('/ipam/subnets', {
    supernet_id: allocation.tenant_supernet_id, prefix: allocation.prefix.replace('/28', '/29'), name: 'E2E in use',
  });
  await world.admin.post(`/lir/allocations/${allocation.id}/return-request`, { reason: 'Done' });

  await page.goto('/lir/allocations');
  await button(page, `Confirm return ${allocation.prefix}`).click();
  const confirm = page.getByRole('dialog', { name: /Confirm the return/ });
  await button(confirm, 'Confirm return').click();
  await expect(confirm.getByRole('alert').filter({
    hasText: 'the block is still in use; delete its subnets and child supernets, then confirm the return again',
  })).toBeVisible();
  expect(await world.admin.get(`/lir/allocations/${allocation.id}`)).toMatchObject({ status: 'return_requested' });
  expect(await world.admin.get(supernet)).toMatchObject({ id: allocation.tenant_supernet_id, prefix: allocation.prefix });

  await world.admin.delete(`/ipam/subnets/${subnet.id}`);
  await button(confirm, 'Confirm return').click();
  await expect(said(page, `${allocation.prefix} returned`)).toBeVisible();
  expect(await world.admin.get(`/lir/allocations/${allocation.id}`)).toMatchObject({ status: 'returned' });
  expect((await world.call(operator.token, 'GET', supernet)).status()).toBe(404);
});

test('a pool that a request names cannot be deleted and keeps its blocks', async () => {
  const pool = await world.pool('Kept', fabric);
  const request = await world.request(org.id, pool.id, `Keep ${world.run}`);
  // Even a cancelled request counts.
  await world.admin.post(`/lir/requests/${request.id}/cancel`, {});
  await page.goto(`/lir/pools/${pool.id}`);
  await expect(rowOf(page, pool.block.prefix)).toBeVisible();
  await button(page, 'Delete pool').click();
  const dialog = page.getByRole('dialog', { name: /Delete pool/ });
  await button(dialog, 'Delete pool').click();
  await expect(page.getByRole('alert').filter({ hasText: 'requests or allocations refer to it; disable it instead' })).toBeVisible();
  await button(dialog, 'Keep pool').click();
  await page.reload();
  await expect(rowOf(page, pool.block.prefix)).toBeVisible();
  const sources = await world.admin.list(`/lir/pools/${pool.id}/supernets`);
  expect(sources.map((s) => s.id)).toEqual([pool.block.id]);
});

test('an unused pool is deleted and its block is free again', async () => {
  const pool = await world.pool('Unused', fabric);
  await page.goto(`/lir/pools/${pool.id}`);
  await button(page, 'Delete pool').click();
  await button(page.getByRole('dialog', { name: /Delete pool/ }), 'Delete pool').click();
  await expect(said(page, `Pool ${pool.name} deleted`)).toBeVisible();
  expect((await world.call(operator.token, 'GET', `/lir/pools/${pool.id}`)).status()).toBe(404);
  // A block that is still attached would be refused with 409.
  expect((await world.call(operator.token, 'POST', `/lir/pools/${first.id}/supernets`, { supernet_id: pool.block.id })).status()).toBe(204);
});

test('a pool administrator limited to one organization sees pools but cannot change them', async ({ browser, baseURL }) => {
  const limited = await world.user('pool-admin', POOL_ADMIN_CAPS, org.id);
  const pool = await world.pool('Fixed', fabric);
  const spare = await world.block(fabric);

  const own = await contextFor(browser, baseURL!, limited);
  const view = await own.context.newPage();
  await view.goto('/lir/pools');
  await expect(view.getByRole('link', { name: pool.name })).toBeVisible();
  await expect(button(view, 'New pool')).toHaveCount(0);
  await view.goto(`/lir/pools/${pool.id}`);
  await expect(rowOf(view, pool.block.prefix)).toBeVisible();
  for (const name of [/^Detach/, 'Add source block', 'Save changes', 'Delete pool']) {
    await expect(view.getByRole('button', { name })).toHaveCount(0);
  }
  expect(own.problems).toEqual([]);
  await own.context.close();

  const before = await world.admin.get(`/lir/pools/${pool.id}`);
  const slug = `e2e-refused-${world.run}`;
  // The same refusal whether or not the pool exists.
  for (const id of [pool.id, randomUUID()]) {
    const changes: Array<[method: string, path: string, body?: unknown]> = [
      ['POST', '/lir/pools', { name: slug, slug, ip_family: 4, min_prefix_length: 25, max_prefix_length: 30 }],
      ['PATCH', `/lir/pools/${id}`, { description: 'x' }],
      ['DELETE', `/lir/pools/${id}`],
      ['POST', `/lir/pools/${id}/supernets`, { supernet_id: spare.id }],
      ['DELETE', `/lir/pools/${id}/supernets/${pool.block.id}`],
    ];
    for (const [method, path, body] of changes) {
      expect((await world.call(limited.token, method, path, body)).status(), `${method} ${path}`).toBe(403);
    }
  }
  expect(await world.admin.get(`/lir/pools/${pool.id}`)).toEqual(before);
  const sources = await world.admin.list(`/lir/pools/${pool.id}/supernets`);
  expect(sources.map((s) => s.id)).toEqual([pool.block.id]);
  const pools = await (await world.call(limited.token, 'GET', '/lir/pools?limit=200')).json();
  expect(pools.items.map((p: { slug: string }) => p.slug)).not.toContain(slug);
});

test('a user limited to one organization, with every LIR right, decides nothing', async ({ browser, baseURL }) => {
  const limited = await world.user('limited-decider', ['lir:*:*'], org.id);
  const waiting = await world.request(org.id, first.id, `Limited ${world.run}`, 29);
  const approved = await world.request(org.id, first.id, `Held ${world.run}`, 29);
  const { allocation } = await world.approve(approved.id);
  await world.admin.post(`/lir/allocations/${allocation.id}/return-request`, { reason: 'Done' });
  const before = await world.admin.get(`/lir/allocations/${allocation.id}`);

  const own = await contextFor(browser, baseURL!, limited);
  const view = await own.context.newPage();
  await view.goto('/lir/approvals');
  await expect(heading(view, 'Approvals')).toBeVisible();
  await view.getByRole('button', { name: new RegExp(`/29.*${org.name}`, 's') }).click();
  await expect(view.getByText(`Limited ${world.run}`)).toBeVisible();
  await expect(view.getByText('Only administrators without a scope limit can approve or reject requests.')).toBeVisible();
  await expect(view.getByRole('button', { name: /^(Approve|Reject)/ })).toHaveCount(0);
  await expect(view.getByRole('navigation').getByText('waiting')).toHaveCount(0);

  await view.goto('/lir/allocations');
  await expect(rowOf(view, allocation.prefix)).toBeVisible();
  await expect(view.getByText('Only administrators without a scope limit can confirm returns or retry ARIN.')).toBeVisible();
  await expect(view.getByRole('button', { name: /^(Confirm|Retry)/ })).toHaveCount(0);
  expect(own.problems).toEqual([]);
  await own.context.close();

  // The same refusal for their own and for unknown IDs.
  for (const [path, id] of [
    ['requests/ID/approve', waiting.id], ['requests/ID/reject', waiting.id],
    ['allocations/ID/return-confirm', allocation.id], ['allocations/ID/arin/retry', allocation.id],
  ]) {
    const answers: string[] = [];
    for (const target of [id, randomUUID()]) {
      const r = await world.call(limited.token, 'POST', `/lir/${path.replace('ID', target)}`, { reason: 'x' });
      expect(r.status(), path).toBe(403);
      answers.push(await r.text());
    }
    expect(answers[0], path).toBe(answers[1]);
  }
  expect(await world.admin.get(`/lir/requests/${waiting.id}`)).toMatchObject({ status: 'pending_approval' });
  expect(await world.admin.get(`/lir/allocations/${allocation.id}`)).toEqual(before);

  // The buttons are there for the operator, on the same two rows.
  await page.goto('/lir/approvals');
  await page.getByRole('button', { name: new RegExp(`/29.*${org.name}`, 's') }).click();
  await expect(button(page, 'Approve')).toBeVisible();
  await page.goto('/lir/allocations');
  await expect(button(page, `Confirm return ${allocation.prefix}`)).toBeVisible();
});
