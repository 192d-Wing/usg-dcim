// DHCP management through the IPAM page's DHCP tab: template, server and
// scope lifecycle, a push, and recording reservations in IPAM. The stack
// has no Kea, so the server points at a port that refuses connections:
// the push must fail visibly, be recorded in the history, and leave the
// scope unpushed. The run's fabric, VRF, supernet and subnet come from
// the API; everything is torn down afterwards.
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { test, expect, type Locator, type Page } from '@playwright/test';
import { Api, uniq } from './helpers';

test.describe.configure({ mode: 'serial' });

const runId = uniq();
const serverName = `e2e-kea-${runId}`;
const templateName = `e2e-tpl-${runId}`;
const scopeName = `e2e-scope-${runId}`;
const fabricName = `E2E DHCP Fabric ${runId}`;
const subnetPrefix = '10.249.1.0/24';
const reservedIp = '10.249.1.10';
let fabricId = '';

test.beforeAll(async ({ request, baseURL }) => {
  const api = await Api.login(request, baseURL!);
  const fabric = await api.post('/ipam/fabrics', {
    name: fabricName, slug: `e2e-dhcp-${runId}`, description: 'E2E fixture',
    enclave: null, classification: null,
    dns_recursive_upstreams: null, dns_deny_networks: null, dns_allow_networks: null,
  });
  fabricId = fabric.id;
  const vrf = await api.post('/ipam/vrfs', {
    fabric_id: fabricId, name: `e2e-dhcp-${runId}`, route_target: null,
    description: 'E2E fixture', is_default: false,
  });
  const supernet = await api.post('/ipam/supernets', {
    fabric_id: fabricId, vrf_id: vrf.id, prefix: '10.249.0.0/16', name: 'E2E DHCP',
  });
  await api.post('/ipam/subnets', { supernet_id: supernet.id, prefix: subnetPrefix, name: 'E2E DHCP' });
});

test.afterAll(async ({ request, baseURL }) => {
  // An empty fabric_id filter would list every fabric's data.
  if (!fabricId) return;
  const api = await Api.login(request, baseURL!);
  // Deleting the server cascades to its scopes, soft-deleted ones included.
  for (const s of await api.list('/ipam/dhcp/servers', { fabric_id: fabricId }).catch(() => [])) {
    await api.delete(`/ipam/dhcp/servers/${s.id}`).catch(() => {});
  }
  for (const t of await api.list('/ipam/dhcp/scope-templates', { fabric_id: fabricId }).catch(() => [])) {
    await api.delete(`/ipam/dhcp/scope-templates/${t.id}`).catch(() => {});
  }
  for (const s of await api.list('/ipam/subnets', { fabric_id: fabricId }).catch(() => [])) {
    for (const a of await api.list('/ipam/addresses', { subnet_id: s.id }).catch(() => [])) {
      await api.delete(`/ipam/addresses/${a.id}`).catch(() => {});
    }
    await api.delete(`/ipam/subnets/${s.id}`).catch(() => {});
  }
  for (const sn of await api.list('/ipam/supernets', { fabric_id: fabricId }).catch(() => [])) {
    await api.delete(`/ipam/supernets/${sn.id}`).catch(() => {});
  }
  for (const v of await api.list('/ipam/vrfs', { fabric_id: fabricId }).catch(() => [])) {
    await api.delete(`/ipam/vrfs/${v.id}`).catch(() => {});
  }
  await api.delete(`/ipam/fabrics/${fabricId}`).catch(() => {});
});

async function openDhcp(page: Page) {
  await page.goto('/ipam');
  await page.getByRole('tab', { name: 'DHCP', exact: true }).click();
  await expect(page.getByRole('button', { name: 'Add Kea server' })).toBeVisible();
}

async function openServer(page: Page) {
  await openDhcp(page);
  await page.getByRole('button', { name: serverName, exact: true }).click();
  await expect(page.getByRole('button', { name: 'Add scope' })).toBeVisible();
}

async function openScope(page: Page) {
  await openServer(page);
  await page.getByRole('button', { name: scopeName, exact: true }).click();
  await expect(page.getByRole('heading', { name: scopeName })).toBeVisible();
}

/** Pick an option in a Cloudscape Select. Options render in a portal. */
async function pick(page: Page, dialog: Locator, label: string, option: RegExp) {
  await dialog.getByLabel(label).click();
  await page.getByRole('option', { name: option }).click();
}

test('register a server and add a template', async ({ page }) => {
  await openDhcp(page);
  await page.getByRole('button', { name: 'Add Kea server' }).click();
  const server = page.getByRole('dialog', { name: 'Register Kea DHCP server' });
  await server.getByLabel('Name', { exact: true }).fill(serverName);
  await pick(page, server, 'Fabric', new RegExp(fabricName));
  await server.getByLabel('Kea Control Agent URL').fill('http://127.0.0.1:1');
  await server.getByRole('button', { name: 'Register' }).click();
  await expect(page.getByRole('row', { name: new RegExp(serverName) })).toBeVisible();

  await page.getByRole('tab', { name: 'Scope templates' }).click();
  await page.getByRole('button', { name: 'Add template' }).click();
  const template = page.getByRole('dialog', { name: 'Add scope template' });
  await template.getByLabel('Name', { exact: true }).fill(templateName);
  await pick(page, template, 'Fabric', new RegExp(fabricName));
  await template.getByLabel('Valid lifetime (seconds)').fill('7200');
  await template.getByRole('button', { name: 'Add option' }).click();
  await template.getByLabel('option 1 Name').fill('domain-name-servers');
  await template.getByLabel('option 1 Value').fill('10.249.0.53');
  await template.getByRole('button', { name: 'Add template' }).click();
  await expect(page.getByRole('row', { name: new RegExp(templateName) })).toContainText('7200 s');
});

test('add a scope; a bad pool is refused before it is saved', async ({ page }) => {
  await openServer(page);
  await page.getByRole('button', { name: 'Add scope' }).click();
  const dialog = page.getByRole('dialog', { name: `Add scope to ${serverName}` });
  await dialog.getByLabel('Name', { exact: true }).fill(scopeName);
  await pick(page, dialog, 'IPAM subnet', /10\.249\.1\.0\/24/);
  await expect(dialog.getByLabel('Prefix', { exact: true })).toHaveValue(subnetPrefix);
  await pick(page, dialog, 'Template', new RegExp(templateName));

  await dialog.getByRole('button', { name: 'Add pool' }).click();
  await dialog.getByLabel('pool 1 First address').fill('10.249.1.50');
  await dialog.getByLabel('pool 1 Last address').fill('10.249.2.10');
  await dialog.getByRole('button', { name: 'Add reservation' }).click();
  await dialog.getByLabel('reservation 1 MAC').fill('00-11-22-33-44-AA');
  await dialog.getByLabel('reservation 1 IP address').fill(reservedIp);
  await dialog.getByRole('button', { name: 'Add scope' }).click();
  await expect(dialog.getByText('Outside the prefix')).toBeVisible();

  await dialog.getByLabel('pool 1 Last address').fill('10.249.1.200');
  await dialog.getByRole('button', { name: 'Add scope' }).click();
  await expect(page.getByRole('heading', { name: scopeName })).toBeVisible();
  // Stored in the form Kea reports back.
  await expect(page.getByRole('row', { name: /00:11:22:33:44:aa/ })).toContainText(reservedIp);
});

test('edit the scope', async ({ page }) => {
  await openScope(page);
  await page.getByRole('button', { name: 'Edit', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: `Edit scope ${scopeName}` });
  await expect(dialog.getByLabel('Prefix', { exact: true })).toBeDisabled();
  await dialog.getByLabel('Description').fill('edited by e2e');
  await dialog.getByRole('button', { name: 'Save scope' }).click();
  await expect(dialog).toBeHidden();
  await expect(page.getByText('edited by e2e')).toBeVisible();
  // The edit left the untouched lists alone.
  await expect(page.getByRole('row', { name: /10\.249\.1\.50/ })).toContainText('10.249.1.200');
});

test('a failed push says so and lands in the history', async ({ page }) => {
  await openScope(page);
  await page.getByRole('button', { name: 'Push to Kea' }).click();
  const dialog = page.getByRole('dialog', { name: `Push ${scopeName} to Kea` });
  await expect(dialog.getByText('Kea does not have this scope yet.')).toBeVisible();
  await dialog.getByRole('button', { name: 'Push to Kea' }).click();
  await expect(dialog.getByText('The push did not finish')).toBeVisible();
  await dialog.getByRole('button', { name: 'Close', exact: true }).last().click();

  await page.getByRole('tab', { name: 'Push history' }).click();
  await expect(page.getByRole('row', { name: /Add.*Failed/ })).toBeVisible();
});

test('record the reservation in IPAM', async ({ page }) => {
  await openScope(page);
  await page.getByRole('tab', { name: 'IPAM check' }).click();
  const row = page.getByRole('row', { name: rx(reservedIp) });
  await expect(row).toContainText('Not in IPAM');
  await page.getByRole('button', { name: 'Record in IPAM' }).click();
  await page.getByRole('dialog', { name: 'Record reservations in IPAM?' })
    .getByRole('button', { name: 'Record in IPAM' }).click();
  await expect(row).toContainText('Matches');
});

test('delete the scope, then restore it', async ({ page }) => {
  await openScope(page);
  await page.getByRole('button', { name: 'Delete', exact: true }).click();
  const confirm = page.getByRole('dialog', { name: `Delete scope ${scopeName}?` });
  await expect(confirm.getByText(/was never pushed/)).toBeVisible();
  await confirm.getByRole('button', { name: 'Delete scope' }).click();
  await expect(page.getByRole('button', { name: 'Restore' })).toBeVisible();

  await page.getByRole('button', { name: 'All scopes' }).click();
  await expect(page.getByText('No scopes on this server.')).toBeVisible();
  await page.getByText('Show deleted').click();
  await expect(page.getByRole('row', { name: new RegExp(scopeName) })).toContainText('Deleted');

  await page.getByRole('button', { name: scopeName, exact: true }).click();
  await page.getByRole('button', { name: 'Restore' }).click();
  await page.getByRole('dialog', { name: `Restore scope ${scopeName}?` })
    .getByRole('button', { name: 'Restore scope' }).click();
  await expect(page.getByRole('button', { name: 'Push to Kea' })).toBeVisible();
});

/** Row-name matcher for a literal address. */
function rx(s: string) {
  return new RegExp(s.replaceAll('.', '\\.'));
}

// A deleted scope keeps its Kea subnet ID for a restore, so the next scope
// must get another one. Only the real database enforces that, and only an
// accepted push claims an ID, so this one uses a stub Kea that accepts
// everything. It needs an API on this machine; CI has one.
test('a new scope can be pushed after a pushed scope is deleted', async ({ request, baseURL }) => {
  const kea = createServer((req, res) => {
    let body = '';
    req.on('data', (chunk) => { body += chunk; });
    req.on('end', () => {
      const { command } = JSON.parse(body);
      res.setHeader('Content-Type', 'application/json');
      res.end(JSON.stringify([{
        result: 0, text: 'ok', arguments: command === 'reservation-get-all' ? { hosts: [] } : {},
      }]));
    });
  });
  await new Promise<void>((resolve) => { kea.listen(0, '127.0.0.1', resolve); });
  try {
    const api = await Api.login(request, baseURL!);
    const server = await api.post('/ipam/dhcp/servers', {
      fabric_id: fabricId, name: `e2e-stub-kea-${runId}`,
      kea_url: `http://127.0.0.1:${(kea.address() as AddressInfo).port}`,
    });
    const addScope = (name: string, prefix: string) => api.post(`/ipam/dhcp/servers/${server.id}/scopes`, {
      dhcp_server_id: server.id, name: `${name}-${runId}`, ip_family: 4, prefix,
    });
    const push = (id: string) => api.post(`/ipam/dhcp/scopes/${id}/push`, {});

    const first = await addScope('e2e-first', '10.249.10.0/24');
    const pushed = await push(first.id);
    test.skip(!process.env.CI && /transport_error/.test(pushed.error ?? ''), 'the API cannot reach this machine');
    expect(pushed).toMatchObject({ status: 'ok', kea_subnet_id: 1 });
    await api.delete(`/ipam/dhcp/scopes/${first.id}`);

    const second = await addScope('e2e-second', '10.249.11.0/24');
    expect(await push(second.id)).toMatchObject({ status: 'ok', kea_subnet_id: 2 });

    await api.post(`/ipam/dhcp/scopes/${first.id}/restore`, {});
    expect(await push(first.id)).toMatchObject({ status: 'ok', kea_subnet_id: 1 });
  } finally {
    kea.closeAllConnections();
    await new Promise((resolve) => { kea.close(resolve); });
  }
});
