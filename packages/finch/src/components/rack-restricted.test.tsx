// The rack answer lists an asset at a site the user may not see with its place
// only: restricted is true and every other field is null.
import { expect, test, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';

vi.mock('react-router', () => ({ useNavigate: () => vi.fn() }));
vi.mock('@refinedev/core', () => ({ useUpdate: () => ({ mutate: vi.fn() }) }));
vi.mock('@tanstack/react-query', () => ({
  useQueryClient: () => ({}),
  useQuery: () => ({ data: { palette: {}, stencils: [] } }),
}));
vi.mock('@/lib/access-control-provider', () => ({ hasCapability: () => true }));

const { RackVisualization } = await import('./rack-visualization');
const { PowerChainPanel } = await import('./power-chain-panel');

const restricted = (place: object): any => ({
  id: 'hidden-id', rack_position_u: 30, rack_units: 2, face: 'front', mount: 'rack', restricted: true,
  site_id: null, name: null, hostname: null, kind: null, manufacturer: null, model: null, serial: null,
  pdu_side: null, psu_count: null, port_count: null, lifecycle_state: null, open_alerts: null,
  freshness: null, redundancy: null, ...place,
});

const draw = (place: object, mode: 'stencil' | 'block' = 'stencil') => renderToStaticMarkup(
  <RackVisualization rackId="r1" uHeight={42} uPx={10} mode={mode} assets={[restricted(place)]} />,
);

test.each(['stencil', 'block'] as const)('a restricted asset is a plain box of its size (%s)', (mode) => {
  const box = /<div[^>]*data-testid="restricted-asset"[^>]*>In use \(another site\)<\/div>/.exec(draw({}, mode))?.[0];
  expect(box).toContain('bottom:290px');
  expect(box).toContain('height:19px');
  expect(draw({}, mode)).not.toContain('aria-roledescription="draggable"');
});

test.each([
  ['without a position', { rack_position_u: null }],
  ['on a side rail', { mount: 'vertical-left', rack_position_u: null }],
])('a restricted asset %s is named, without a link', (_, place) => {
  const html = draw(place);
  expect(html).toContain('In use (another site)');
  expect(html).not.toContain('null');
  const empty = renderToStaticMarkup(<RackVisualization rackId="r1" uHeight={42} assets={[]} />);
  expect(html.split('<button').length).toBe(empty.split('<button').length);
});

test('a restricted asset on the other face has a neutral title', () => {
  expect(draw({ face: 'rear' })).toContain('title="In use (another site) (on rear face)"');
});

test('a feed from a PDU of another site is shown without a way to disconnect it', () => {
  const html = renderToStaticMarkup(
    <PowerChainPanel
      rackId="r1" pdus={[]} assets={[{ id: 'a1', name: 'srv', kind: 'server' }]}
      perAsset={{ a1: { sides_covered: ['A'], redundancy: 'single', connections: [{
        pdu_id: 'p1', pdu_name: null, pdu_side: null, outlet_id: null, outlet_position: null,
        outlet_label: null, psu_index: 1, restricted: true,
      }] } } as any}
    />,
  );
  expect(html).toContain('PSU1 → PDU at another site');
  expect(html).not.toContain('null');
  expect(html).not.toContain('Disconnect');
});
