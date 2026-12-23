// Collector enrollment: the token shown after enrolling must work for that
// collector's heartbeat and nothing else, until the collector is retired.
import { test, expect } from '@playwright/test';
import { Api, FIXTURES, uniq } from './helpers';

const name = `e2e-collector-${uniq()}`;

test('an enrolled collector can sign in with its token until it is decommissioned', async ({ page, request, baseURL }) => {
  const api = await Api.login(request, baseURL!);
  const { siteId } = await api.ensureFixtures();

  await page.goto('/collectors');
  await page.getByRole('button', { name: 'Enroll collector' }).click();
  const form = page.getByRole('dialog', { name: 'Enroll a new collector' });
  await form.getByRole('button', { name: /^Site/ }).click();
  await page.getByRole('option', { name: new RegExp(FIXTURES.siteCode) }).click();
  await form.getByLabel('Collector name').fill(name);
  await form.getByRole('button', { name: 'Enroll', exact: true }).click();

  const boot = page.getByRole('dialog', { name: 'Bootstrap the collector' });
  const token = /enroll_[\w-]+/.exec(await boot.innerText())![0];
  const script = await boot.locator('pre').filter({ hasText: 'collector_id:' }).first().innerText();
  const id = /collector_id: (\S+)/.exec(script)![1];
  expect(script).toContain(`site_id: ${siteId}`);
  expect(script).toContain('api_token_file: /etc/dcim/token');

  const headers = { Authorization: `Bearer ${token}` };
  const heartbeat = () => request.post(`${baseURL}/api/v1/collectors/${id}/heartbeat`, { headers, data: {} });
  expect((await heartbeat()).status()).toBe(200);
  expect((await request.get(`${baseURL}/api/v1/collectors`, { headers })).status()).toBe(403);

  await page.reload();
  await expect(page.getByRole('row').filter({ hasText: name })).toContainText('healthy');

  await api.delete(`/collectors/${id}`);
  expect((await heartbeat()).status()).toBe(401);
});
