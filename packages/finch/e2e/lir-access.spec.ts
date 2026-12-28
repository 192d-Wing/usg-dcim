// Getting to the LIR app and out of it: the nav link, sign-in and back,
// sign-out in another tab, and what a user without LIR rights gets.
import { test, expect } from '@playwright/test';
import { loginViaUi } from './helpers';
import { LirWorld, OPERATOR_CAPS, TENANT_CAPS, contextFor, heading, type LirUser } from './lir-helpers';

let world: LirWorld;
let operator: LirUser;
let outsider: LirUser;

test.beforeAll(async ({ baseURL }) => {
  world = await LirWorld.create(baseURL!);
  operator = await world.user('operator', OPERATOR_CAPS);
  outsider = await world.user('outsider', ['inventory:sites:read', 'ipam:subnets:read']);
});
test.afterAll(async () => { await world?.dispose(); });

test('the nav link loads the LIR app, served with its own CSP', async ({ browser, baseURL }) => {
  const { context, problems } = await contextFor(browser, baseURL!, operator);
  const page = await context.newPage();
  await page.goto('/sites');
  const loaded = page.waitForResponse((r) => r.request().isNavigationRequest() && new URL(r.url()).pathname === '/lir/');
  await page.locator('nav a[href="/lir/"]').first().click();
  const csp = (await loaded).headers()['content-security-policy'];
  expect(csp).toContain("default-src 'none'");
  expect(csp).toContain("frame-ancestors 'none'");
  // The first screen this user may open.
  await expect(heading(page, 'Approvals').or(heading(page, 'Request space'))).toBeVisible();
  await page.getByRole('link', { name: 'Back to DCIM' }).click();
  await expect(page.locator('nav a[href="/lir/"]').first()).toBeVisible();
  expect(problems).toEqual([]);
  await context.close();
});

test('without LIR rights there is no link, no screen and no data', async ({ browser, baseURL }) => {
  const { context } = await contextFor(browser, baseURL!, outsider);
  const page = await context.newPage();
  await page.goto('/sites');
  await expect(page.locator('nav a[href="/ipam"]').first()).toBeVisible();
  await expect(page.locator('nav a[href="/lir/"]')).toHaveCount(0);
  await page.goto('/lir/');
  await expect(heading(page, 'No LIR access')).toBeVisible();
  await context.close();

  for (const path of ['/lir/requests', '/lir/allocations', '/lir/pools']) {
    expect((await world.call(outsider.token, 'GET', path)).status(), path).toBe(403);
    expect((await world.call(null, 'GET', path)).status(), `${path}, signed out`).toBe(401);
  }
  const pool = { name: 'x', slug: 'x', ip_family: 4, min_prefix_length: 24, max_prefix_length: 28 };
  expect((await world.call(outsider.token, 'POST', '/lir/pools', pool)).status()).toBe(403);
});

test('signed out at an LIR screen: sign in and land there', async ({ browser, baseURL }) => {
  const { context, problems } = await contextFor(browser, baseURL!);
  const page = await context.newPage();
  await page.goto('/lir/requests');
  await expect(page).toHaveURL(/\/login\?next=%2Flir%2Frequests$/);
  await page.getByLabel('Email').fill(operator.email);
  await page.getByLabel('Password').fill(operator.password);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page).toHaveURL(/\/lir\/requests$/);
  await expect(heading(page, 'My requests')).toBeVisible();
  // Already signed in: the same link leads straight there.
  await page.goto('/login?next=%2Flir%2Fallocations');
  await expect(page).toHaveURL(/\/lir\/allocations$/);
  await expect(heading(page, 'Allocations')).toBeVisible();
  expect(problems).toEqual([]);
  await context.close();
});

for (const next of ['https://example.test/', '//example.test/lir/', '/lir/../admin']) {
  test(`sign-in does not follow next=${next}`, async ({ browser, baseURL }) => {
    const { context } = await contextFor(browser, baseURL!);
    const left: string[] = [];
    await context.route((url) => url.origin !== new URL(baseURL!).origin, (r) => {
      left.push(r.request().url());
      return r.abort();
    });
    const page = await context.newPage();
    await page.goto(`/login?next=${encodeURIComponent(next)}`);
    await page.getByLabel('Email').fill(operator.email);
    await page.getByLabel('Password').fill(operator.password);
    await page.getByRole('button', { name: 'Sign in' }).click();
    await expect(page.locator('a[href="/sites"]').first()).toBeVisible();
    const { origin, pathname } = new URL(page.url());
    expect(origin).toBe(new URL(baseURL!).origin);
    expect(['/', '/sites']).toContain(pathname);
    expect(left).toEqual([]);
    await context.close();
  });
}

test('signing out of DCIM ends the LIR tab', async ({ browser, baseURL }) => {
  // A session of its own: signing out revokes the token.
  const leaver = await world.user('leaver', TENANT_CAPS);
  const { context } = await contextFor(browser, baseURL!, leaver);
  const lir = await context.newPage();
  await lir.goto('/lir/requests');
  await expect(heading(lir, 'My requests')).toBeVisible();
  const dcim = await context.newPage();
  await dcim.goto('/logout');
  await expect(dcim).toHaveURL(/\/login/);
  await expect(lir).toHaveURL(/\/login\?next=%2Flir%2Frequests$/);
  await expect(lir.getByLabel('Password')).toBeVisible();
  expect((await world.call(leaver.token, 'GET', '/lir/requests')).status()).toBe(401);
  await context.close();
});

test('"Sign out" in the LIR app ends the DCIM session', async ({ browser, baseURL }) => {
  const { context } = await contextFor(browser, baseURL!);
  const page = await context.newPage();
  await loginViaUi(page);
  await page.goto('/lir/');
  await page.getByRole('link', { name: 'Sign out' }).click();
  await expect(page).toHaveURL(/\/login/);
  expect(await page.evaluate(() => localStorage.getItem('dcim.token'))).toBeNull();
  await context.close();
});
