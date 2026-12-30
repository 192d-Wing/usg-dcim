import { expect, test, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { StaticRouter } from 'react-router';

const alert = { severity: 'major', state: 'firing', first_seen_at: '2026-01-01T00:00:00Z' };
vi.mock('@refinedev/core', () => ({
  useGetIdentity: () => ({ data: { capabilities: ['*'] } }),
  useTable: () => ({
    tableQuery: { isLoading: false },
    result: {
      data: [
        { ...alert, id: 'a1', site_id: null, summary: 'no site' },
        { ...alert, id: 'a2', site_id: '12345678-abcd', summary: 'with site' },
      ],
      total: 2,
    },
    currentPage: 1, pageCount: 1, setCurrentPage: vi.fn(),
  }),
}));

const { AlertsPage, ackFailureText } = await import('./alerts');

const ok = { status: 'fulfilled', value: {} } as const;
const no = (message?: string) => ({ status: 'rejected', reason: message ? new Error(message) : undefined }) as const;

test('a failed acknowledgement shows each reason once', () => {
  expect(ackFailureText([ok, no('alert is not firing'), no('alert is not firing'), no('outside your scope')]))
    .toBe('Acknowledged 1, 3 failed: alert is not firing; outside your scope');
});

test('a failure without a reason is still reported', () => {
  expect(ackFailureText([no()])).toBe('Acknowledged 0, 1 failed: request failed');
});

test('an alert without a site is listed with a dash', () => {
  const html = renderToStaticMarkup(<StaticRouter location="/alerts"><AlertsPage /></StaticRouter>);
  expect(html).toContain('no site');
  expect(html).toContain('>—</span>');
  expect(html).toContain('>12345678…</span>');
});
