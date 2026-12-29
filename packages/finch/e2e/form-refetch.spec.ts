// An open form must survive the refetch that follows a return to the window.
// The API is mocked, so that the fabric list can fail or succeed at will.
import { test, expect } from '@playwright/test';

test.use({ storageState: { cookies: [], origins: [] } });

for (const fabrics of [403, 200]) {
  test(`IPAM keeps its tab and open form on window focus (fabric list ${fabrics})`, async ({ page }) => {
    let checks = 0;
    let fabricLists = 0;
    await page.route((url) => url.pathname.startsWith('/api/v1/'), (route) => {
      const { pathname } = new URL(route.request().url());
      if (pathname.endsWith('/auth/me')) {
        checks += 1;
        return route.fulfill({ json: {
          user: { id: 'u1', email: 'user@example.test' },
          capabilities: ['ipam:subnets:read', 'ipam:subnets:create'],
        } });
      }
      if (pathname.endsWith('/ipam/fabrics')) {
        fabricLists += 1;
        if (fabrics === 403) return route.fulfill({ status: 403, json: { detail: 'missing capability' } });
      }
      return route.fulfill({ json: { items: [], total: 0, page: 1, page_size: 200 } });
    });
    await page.addInitScript(() => localStorage.setItem('dcim.token', 'test'));
    await page.clock.install();

    await page.goto('/ipam');
    await page.getByRole('tab', { name: 'BGP peers' }).click();
    await page.getByRole('tab', { name: 'ASNs' }).click();
    await page.getByRole('button', { name: 'New ASN' }).click();
    const name = page.getByRole('dialog', { name: 'New ASN' }).getByLabel('Name', { exact: true });
    await name.fill('prod-edge');

    // Past the 30 s staleTime, so that the focus refetches every query.
    await page.clock.fastForward(60_000);
    const before = { checks, fabricLists };
    await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange', { bubbles: true })));
    await expect.poll(() => checks).toBeGreaterThan(before.checks);
    await expect.poll(() => fabricLists).toBeGreaterThan(before.fabricLists);
    await page.waitForLoadState('networkidle');

    await expect(name).toHaveValue('prod-edge');
    await expect(page.getByRole('tab', { name: 'BGP peers' })).toHaveAttribute('aria-selected', 'true');
  });
}
