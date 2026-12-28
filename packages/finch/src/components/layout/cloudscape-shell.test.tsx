import { beforeEach, describe, expect, test, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { StaticRouter } from 'react-router';

const seen = vi.hoisted(() => ({
  caps: [] as string[],
  side: null as any,
  top: null as any,
  navigate: vi.fn(),
}));
vi.mock('react-router', async (original) => ({
  ...(await original() as object), useNavigate: () => seen.navigate,
}));
vi.mock('@refinedev/core', () => ({
  useGetIdentity: () => ({ data: { email: 'u@dcim.test', capabilities: seen.caps } }),
  useLogout: () => ({ mutate: vi.fn() }),
}));
vi.mock('@/contexts/fabric-scope', () => ({
  FabricScopeProvider: (p: { children: unknown }) => p.children,
  useFabricScope: () => ({ fabricId: null, fabrics: [], setFabricId: vi.fn() }),
}));
vi.mock('@/components/global-search', () => ({ GlobalSearch: () => null }));
vi.mock('@cloudscape-design/components/app-layout', () => ({
  default: (p: { navigation: unknown }) => p.navigation,
}));
vi.mock('@cloudscape-design/components/side-navigation', () => ({
  default: (p: unknown) => { seen.side = p; return null; },
}));
vi.mock('@cloudscape-design/components/top-navigation', () => ({
  default: (p: unknown) => { seen.top = p; return null; },
}));

const { Shell } = await import('./cloudscape-shell');
const assign = vi.fn();
(globalThis as any).location = { assign };

function render(caps: string[]) {
  seen.caps = caps;
  renderToStaticMarkup(<StaticRouter location="/sites"><Shell /></StaticRouter>);
  const services = seen.top.utilities[0];
  return {
    hrefs: seen.side.items.map((i: { href: string }) => i.href) as string[],
    serviceIds: services.items.map((i: { id: string }) => i.id) as string[],
    pick: (id: string) => services.onItemClick({ detail: { id } }),
    follow: (href: string) => {
      const preventDefault = vi.fn();
      seen.side.onFollow({ detail: { href }, preventDefault });
      return preventDefault;
    },
  };
}

beforeEach(() => { assign.mockClear(); seen.navigate.mockClear(); });

describe('LIR in the navigation', () => {
  test('the side link is left to the browser, others go through the router', () => {
    const { follow } = render(['*']);
    expect(follow('/lir/')).not.toHaveBeenCalled();
    expect(seen.navigate).not.toHaveBeenCalled();
    expect(follow('/racks')).toHaveBeenCalled();
    expect(seen.navigate).toHaveBeenCalledWith('/racks');
  });

  test('the Services entry loads the page, others go through the router', () => {
    const { pick } = render(['*']);
    pick('/lir/');
    expect(assign.mock.calls).toEqual([['/lir/']]);
    expect(seen.navigate).not.toHaveBeenCalled();
    pick('/racks');
    expect(seen.navigate).toHaveBeenCalledWith('/racks');
    expect(assign).toHaveBeenCalledTimes(1);
  });

  test.each(['lir:requests:create', 'lir:requests:read', 'lir:allocations:read'])('is shown with %s', (cap) => {
    const { hrefs, serviceIds } = render([cap]);
    expect(hrefs).toContain('/lir/');
    expect(serviceIds).toContain('/lir/');
  });

  test('is hidden without a LIR capability', () => {
    const { hrefs, serviceIds } = render(['ipam:subnets:read', 'lir:pools:read']);
    expect(hrefs).toContain('/ipam');
    expect(hrefs).not.toContain('/lir/');
    expect(serviceIds).not.toContain('/lir/');
  });
});
