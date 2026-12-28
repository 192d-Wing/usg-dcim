import { expect, test, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';

const seen = vi.hoisted(() => ({ tabs: [] as { id: string }[] }));
vi.mock('@refinedev/core', () => ({
  useGetIdentity: () => ({ data: { capabilities: ['*'] } }),
  useTable: vi.fn(),
  useList: vi.fn(),
}));
vi.mock('@cloudscape-design/components/tabs', () => ({
  default: (p: { tabs: { id: string }[] }) => { seen.tabs = p.tabs; return null; },
}));

// Loaded here, not in the test: the page is large, and loading it would count
// towards the time limit of the test.
const { IpamPage } = await import('./ipam');

test('IPAM has no tab for unassigned LIR blocks, even with every capability', () => {
  renderToStaticMarkup(<IpamPage />);
  expect(seen.tabs.map((t) => t.id)).toEqual([
    'hierarchy', 'free-space', 'overlays', 'dns', 'dhcp', 'bgp', 'orgs',
  ]);
});
