// What finch offers a user whose role is limited to one organization, where
// the API needs a right without a limit.
import { test, expect } from '@playwright/test';
import { FIXTURES } from './helpers';
import { LirWorld, OWN_REQUEST, OWN_REQUEST_NOTE, button, contextFor, rowOf, type LirUser } from './lir-helpers';

const CAPS = [
  'nicreg:*:*', 'inventory:organizations:*', 'ipam:subnets:read',
  'inventory:sites:read', 'inventory:sites:create', 'inventory:sites:update', 'inventory:regions:*',
];

let world: LirWorld;
let limited: LirUser;
let staff: LirUser;
let org: { id: string; name: string };
let registration: string;

test.beforeAll(async ({ baseURL }) => {
  world = await LirWorld.create(baseURL!);
  org = await world.organization('Limited');
  await world.admin.patch(`/organizations/${org.id}`, { arin_org_id: `E2E-${world.run}` });
  limited = await world.user('limited', CAPS, org.id);
  staff = await world.user('staff', CAPS);
  registration = await world.registration(org);
});
test.afterAll(async () => { await world?.dispose(); });

test('only a user without a limit is offered the decision on a registration', async ({ browser, baseURL }) => {
  for (const [user, decides] of [[limited, false], [staff, true]] as const) {
    const { context, problems } = await contextFor(browser, baseURL!, user);
    const page = await context.newPage();
    await page.goto('/registrations');
    await page.getByRole('tab', { name: 'Registrations' }).click();
    await button(rowOf(page, org.name), 'Open').click();
    const dialog = page.getByRole('dialog');
    await expect(button(dialog, 'Cancel registration')).toBeVisible();
    for (const name of ['Approve', 'Reject']) {
      await expect(button(dialog, name)).toHaveCount(decides ? 1 : 0);
    }
    expect(problems).toEqual([]);
    await context.close();
  }
  // What they can do is cancel, with a note.
  const { context } = await contextFor(browser, baseURL!, limited);
  const page = await context.newPage();
  await page.goto('/registrations');
  await page.getByRole('tab', { name: 'Registrations' }).click();
  await button(rowOf(page, org.name), 'Open').click();
  await page.getByRole('dialog').getByLabel('Cancellation note').fill('No longer needed');
  for (const verb of ['approve', 'reject']) {
    expect((await world.call(limited.token, 'POST', `/nic-registrations/${registration}/${verb}`, {})).status()).toBe(403);
  }
  await button(page.getByRole('dialog'), 'Cancel registration').click();
  await expect(page.getByText('Registration cancelled')).toBeVisible();
  expect((await world.admin.get(`/nic-registrations/${registration}`)).registration)
    .toMatchObject({ status: 'cancelled', decision_notes: 'No longer needed' });
  await context.close();
});

test('nobody approves a registration they made, but they may reject it', async ({ browser, baseURL }) => {
  const customer = await world.organization('Own form');
  const other = await world.user('other-staff', CAPS);
  const id = await world.registration(customer, staff.token);
  const approval = (who: LirUser, form: string) => world.call(who.token, 'POST', `/nic-registrations/${form}/approve`, { push_to_arin: false });

  for (const [user, own] of [[other, false], [staff, true]] as const) {
    const { context, problems } = await contextFor(browser, baseURL!, user);
    const page = await context.newPage();
    await page.goto('/registrations');
    await page.getByRole('tab', { name: 'Registrations' }).click();
    await button(rowOf(page, customer.name), 'Open').click();
    const dialog = page.getByRole('dialog');
    await expect(button(dialog, 'Reject')).toBeVisible();
    await expect(button(dialog, 'Approve')).toHaveCount(own ? 0 : 1);
    await expect(dialog.getByText(OWN_REQUEST_NOTE)).toHaveCount(own ? 1 : 0);
    if (own) {
      const refused = await approval(staff, id);
      expect(refused.status()).toBe(403);
      expect(await refused.json()).toEqual(OWN_REQUEST);
      await button(dialog, 'Reject').click();
      await expect(page.getByText('Registration rejected')).toBeVisible();
    }
    expect(problems).toEqual([]);
    await context.close();
  }
  expect((await world.admin.get(`/nic-registrations/${id}`)).registration).toMatchObject({ status: 'rejected' });

  const second = await world.registration(customer, staff.token);
  expect((await approval(other, second)).status()).toBe(200);
});

test("who submits another person's draft cannot approve it, and sees why", async ({ browser, baseURL }) => {
  const customer = await world.organization('Draft');
  const id = await world.registration(customer, undefined, 'draft');
  expect((await world.call(staff.token, 'POST', `/nic-registrations/${id}/submit`)).status()).toBe(200);
  const { context } = await contextFor(browser, baseURL!, staff);
  const page = await context.newPage();
  await page.goto('/registrations');
  await page.getByRole('tab', { name: 'Registrations' }).click();
  await button(rowOf(page, customer.name), 'Open').click();
  // The API does not say who submitted it, so the button is there.
  await button(page.getByRole('dialog'), 'Approve').click();
  await expect(page.getByText(OWN_REQUEST.detail)).toBeVisible();
  expect((await world.admin.get(`/nic-registrations/${id}`)).registration).toMatchObject({ status: 'submitted' });
  await context.close();
});

test('a limited user edits an organization, but not its name or ARIN OrgID', async ({ browser, baseURL }) => {
  const { context, problems } = await contextFor(browser, baseURL!, limited);
  const page = await context.newPage();
  await page.goto('/ipam');
  await page.getByRole('tab', { name: 'Organizations' }).click();
  await button(page, `Edit ${org.name}`).click();
  await expect(button(page, 'New organization')).toHaveCount(0);
  await expect(button(page, `Delete ${org.name}`)).toHaveCount(0);

  const dialog = page.getByRole('dialog');
  for (const [label, value] of [['Legal name (OrgName)', org.name], ['ARIN OrgID', `E2E-${world.run}`]]) {
    await expect(dialog.getByLabel(label)).toHaveValue(value);
    await expect(dialog.getByLabel(label)).not.toBeEditable();
  }
  await expect(dialog.getByText('Read-only: your access is limited')).toHaveCount(2);

  // Renamed by someone else while the form is open: saving must still work,
  // and must not undo it.
  const renamed = `${org.name} renamed`;
  await world.admin.patch(`/organizations/${org.id}`, { name: renamed });
  await dialog.getByLabel('State / Province').fill('VA');
  await dialog.getByLabel('Postal code').fill('22202');
  await dialog.getByLabel('Description').fill('Changed in the form');
  await button(dialog, 'Save').click();
  await expect(page.getByText('Organization updated')).toBeVisible();
  expect(await world.admin.get(`/organizations/${org.id}`)).toMatchObject({
    name: renamed, arin_org_id: `E2E-${world.run}`, description: 'Changed in the form',
  });
  await world.admin.patch(`/organizations/${org.id}`, { name: org.name });
  expect(problems).toEqual([]);
  await context.close();
});

test('the reason is shown when the API refuses a change the form offered', async ({ browser, baseURL }) => {
  const { context } = await contextFor(browser, baseURL!, limited);
  const page = await context.newPage();
  // An API that does not report limits: the form offers everything.
  await page.route(/\/api\/v1\/auth\/me$/, async (route) => {
    const response = await route.fetch();
    const { unlimited_capabilities: _unlimited, ...me } = await response.json();
    await route.fulfill({ response, json: me });
  });
  await page.goto('/ipam');
  await page.getByRole('tab', { name: 'Organizations' }).click();
  await button(page, `Edit ${org.name}`).click();
  const dialog = page.getByRole('dialog');
  await dialog.getByLabel('State / Province').fill('VA');
  await dialog.getByLabel('Postal code').fill('22202');
  await dialog.getByLabel('Legal name (OrgName)').fill('Refused');
  await button(dialog, 'Save').click();
  await expect(page.getByText('changing name or arin_org_id needs inventory:organizations:update without a scope limit')).toBeVisible();
  expect(await world.admin.get(`/organizations/${org.id}`)).toMatchObject({ name: org.name });
  await context.close();
});

test('a limited user saves a site and its organization stays', async ({ browser, baseURL }) => {
  const { siteId } = await world.admin.ensureFixtures();
  const before = await world.admin.get(`/inventory/sites/${siteId}`);
  await world.admin.patch(`/inventory/sites/${siteId}`, { organization_id: org.id });
  const { context, problems } = await contextFor(browser, baseURL!, limited);
  try {
    const page = await context.newPage();
    await page.goto('/sites');
    await button(rowOf(page, FIXTURES.siteCode), 'Edit').click();
    const dialog = page.getByRole('dialog');
    await expect(dialog.getByLabel(/organization/i)).toHaveCount(0);
    await dialog.getByLabel('Address').fill(`Changed ${world.run}`);
    await button(dialog, 'Save').click();
    await expect(page.getByText('Site updated')).toBeVisible();
    expect(await world.admin.get(`/inventory/sites/${siteId}`)).toMatchObject({
      address: `Changed ${world.run}`, organization_id: org.id,
    });
    expect((await world.call(limited.token, 'PATCH', `/inventory/sites/${siteId}`, { organization_id: null })).status()).toBe(403);
    expect(problems).toEqual([]);
  } finally {
    await world.admin.patch(`/inventory/sites/${siteId}`, {
      organization_id: before.organization_id ?? null, address: before.address ?? null,
    });
    await context.close();
  }
});

test('New site and + New region are only for a user without a limit', async ({ browser, baseURL }) => {
  await world.admin.ensureFixtures();
  const region = (await world.admin.list('/inventory/regions')).find((r) => r.code === FIXTURES.regionCode);
  for (const [user, creates] of [[limited, false], [staff, true]] as const) {
    const { context, problems } = await contextFor(browser, baseURL!, user);
    const page = await context.newPage();
    await page.goto('/sites');
    await expect(page.getByRole('heading', { level: 1, name: /Sites/ })).toBeVisible();
    await expect(page.getByText('Loading sites…')).toBeHidden();
    await expect(button(page, 'New site')).toHaveCount(creates ? 1 : 0);
    if (creates) {
      await button(page, 'New site').click();
      await expect(button(page.getByRole('dialog'), 'New')).toBeVisible();
    }
    expect(problems).toEqual([]);
    await context.close();
  }

  // What the form would send is refused, even with a limit to this very region.
  const role = await world.admin.post('/admin/roles', {
    name: `E2E Region ${world.run}`, permission_codes: ['inventory:sites:create', 'inventory:regions:create'],
  });
  const regional = await world.user('regional', ['inventory:sites:read']);
  const { id } = (await world.admin.list('/admin/users')).find((u) => u.email === regional.email);
  await world.admin.post('/admin/assignments', {
    user_id: id, role_id: role.id, scopes: [{ scope_type: 'region', target_id: region.id }],
  });
  const name = `E2E Refused ${world.run}`;
  for (const [path, body] of [
    ['/inventory/sites', { region_id: region.id, name, code: name, lifecycle_state: 'active', metadata_json: {} }],
    ['/inventory/regions', { name, code: name }],
  ] as const) {
    expect((await world.call(regional.token, 'POST', path, body)).status(), path).toBe(403);
  }
});
