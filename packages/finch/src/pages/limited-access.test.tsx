// What a user whose role has a scope limit is offered.
import { beforeEach, describe, expect, test, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import type { HeldCaps } from '@/lib/caps';
import type { Organization } from '@/components/organizations-tab';

const seen = vi.hoisted(() => ({
  held: undefined as unknown,
  template: 'organization',
  items: [] as unknown[],
  clicks: new Map<string, () => unknown>(),
  success: vi.fn(),
}));
vi.mock('@refinedev/core', () => ({
  useGetIdentity: () => ({ data: seen.held }),
  useInvalidate: () => vi.fn(),
  useList: () => ({ result: { data: [] }, query: { isLoading: false } }),
  useTable: () => ({ tableQuery: {}, result: { data: seen.items, total: seen.items.length }, currentPage: 1, pageCount: 1 }),
}));
vi.mock('react-router', () => ({ useNavigate: () => vi.fn() }));
vi.mock('sonner', () => ({ toast: { success: seen.success, error: vi.fn() } }));
vi.mock('@/lib/http', () => ({ http: { post: async () => ({ data: {} }) } }));
vi.mock('@cloudscape-design/components/button', () => ({
  default: (p: { children?: React.ReactNode; ariaLabel?: string; onClick?: () => unknown }) => {
    if (typeof p.children === 'string' && p.onClick) seen.clicks.set(p.children, p.onClick);
    return <button aria-label={p.ariaLabel}>{p.children}</button>;
  },
}));
vi.mock('@tanstack/react-query', () => ({
  useQueryClient: () => ({ invalidateQueries: async () => undefined }),
  useQuery: () => ({ data: seen.items }),
}));
// The real one renders into a portal, which static rendering leaves out.
vi.mock('@cloudscape-design/components/modal', () => ({
  default: (p: { visible: boolean; children: React.ReactNode; footer?: React.ReactNode }) => (
    p.visible ? <>{p.children}{p.footer}</> : null
  ),
}));

const { OrganizationForm, OrganizationsTab } = await import('@/components/organizations-tab');
const { ReviewModal } = await import('./registrations');
const { SiteFormModal, SitesListPage } = await import('./sites');

const ORG = { id: 'o1', name: 'Acme', arin_org_id: 'ACME-1', city: 'X', country: 'US' } as Organization;
const none = (...capabilities: string[]): HeldCaps => ({ capabilities, unlimited_capabilities: [] });
const all = (...capabilities: string[]): HeldCaps => ({ capabilities, unlimited_capabilities: capabilities });
const oldApi = (...capabilities: string[]): HeldCaps => ({ capabilities });

beforeEach(() => {
  seen.items = [ORG];
  seen.clicks.clear();
  seen.success.mockClear();
});

describe('registration review', () => {
  const review = (
    held: HeldCaps & { id?: string | null },
    status: 'draft' | 'submitted' | 'approved' = 'submitted',
    requester: string | undefined = 'u1',
  ) => renderToStaticMarkup(
    <ReviewModal
      me={held}
      registration={{
        id: 'r1', template_type: seen.template, action_type: 'N', organization_id: 'o1', requester_user_id: requester as string,
        status, push_to_arin: null, submitted_at: null, decided_at: null, decision_notes: null,
        created_at: '', updated_at: '',
      }}
      orgLabel="Acme"
      onClose={() => undefined}
    />,
  );
  const buttons = (held: HeldCaps) => {
    const html = review(held);
    return ['Cancel registration', 'Reject', 'Approve'].filter((t) => html.includes(`>${t}<`));
  };

  test('a limited user can cancel but not decide', () => {
    expect(buttons(none('nicreg:*:*'))).toEqual(['Cancel registration']);
  });
  test('without a limit, or with an API that does not say, all are there', () => {
    expect(buttons(all('nicreg:*:*'))).toEqual(['Cancel registration', 'Reject', 'Approve']);
    expect(buttons(oldApi('nicreg:*:*'))).toEqual(['Cancel registration', 'Reject', 'Approve']);
  });
  test('each decision goes by its own capability', () => {
    expect(buttons({ capabilities: ['nicreg:*:*'], unlimited_capabilities: ['nicreg:requests:reject'] }))
      .toEqual(['Cancel registration', 'Reject']);
  });

  const OWN = 'You made this request. Another person must approve it.';
  const offered = (html: string) => ['Reject', 'Approve', OWN].filter((t) => html.includes(`>${t}<`));

  test('their own form: no Approve but the reason, and Reject stays', () => {
    const html = review({ id: 'u1', ...all('nicreg:*:*') });
    expect(offered(html)).toEqual(['Reject', OWN]);
    expect(html).toContain('>Decision or cancellation notes<');
  });
  test('the ARIN choice goes with Approve', () => {
    const arin = (id: string) => {
      const template = seen.template;
      seen.template = 'network';
      const html = review({ id, ...all('nicreg:*:*') });
      seen.template = template;
      return html.includes('Flow this registration up to ARIN');
    };
    expect(arin('u2')).toBe(true);
    expect(arin('u1')).toBe(false);
  });
  test('their own form, only approve and cancel held: the note is for cancelling', () => {
    const html = review({ id: 'u1', ...all('nicreg:requests:approve', 'nicreg:requests:cancel') });
    expect(offered(html)).toEqual([OWN]);
    expect(html).toContain('>Cancellation note<');
  });
  test.each([
    ['someone else made it', 'u2', 'u1'],
    ['the user ID is unknown', null, 'u1'],
    ['the user ID is missing', undefined, 'u1'],
    ['the user ID is empty', '', ''],
    ['the requester is missing', 'u1', ''],
  ])('Approve is there when %s', (_name, id, requester) => {
    expect(offered(review({ id, ...all('nicreg:*:*') }, 'submitted', requester))).toEqual(['Reject', 'Approve']);
  });
  test('no reason where Approve would not be anyway', () => {
    expect(offered(review({ id: 'u1', ...none('nicreg:*:*') }))).toEqual([]);
    expect(offered(review({ id: 'u1', ...all('nicreg:*:*') }, 'draft'))).toEqual([]);
    expect(offered(review({ id: 'u1', ...all('nicreg:*:*') }, 'approved'))).toEqual([]);
  });

  // The note goes with a decision and with a cancellation, so whoever can do
  // either can write it.
  test.each([
    ['limited', none('nicreg:*:*'), 'submitted', 'Cancellation note'],
    ['limited, draft', none('nicreg:*:*'), 'draft', 'Cancellation note'],
    ['only cancel', all('nicreg:requests:cancel'), 'submitted', 'Cancellation note'],
    ['only decide', all('nicreg:requests:reject'), 'submitted', 'Decision notes'],
    ['both', all('nicreg:*:*'), 'submitted', 'Decision or cancellation notes'],
    ['both, but nothing to decide on a draft', all('nicreg:*:*'), 'draft', 'Cancellation note'],
    ['neither', all('nicreg:requests:read'), 'submitted', null],
    ['already decided', all('nicreg:*:*'), 'approved', null],
  ] as const)('note field: %s', (_name, held, status, want) => {
    const html = review(held, status);
    const shown = ['Cancellation note', 'Decision notes', 'Decision or cancellation notes']
      .filter((t) => html.includes(`>${t}<`));
    expect(shown).toEqual(want ? [want] : []);
  });

  test.each([
    ['Submit', 'draft', 'Registration submitted'],
    ['Cancel registration', 'submitted', 'Registration cancelled'],
    ['Reject', 'submitted', 'Registration rejected'],
    ['Approve', 'submitted', 'Registration approved'],
  ] as const)('%s reports success', async (label, status, message) => {
    review(all('nicreg:*:*'), status);
    await seen.clicks.get(label)!();
    expect(seen.success.mock.calls).toEqual([[message]]);
  });
});

// The form sends no enclave and no classification. Without them the API
// refuses every limited caller, whatever the limit is.
describe('sites', () => {
  const list = (held: HeldCaps) => {
    seen.held = held;
    seen.items = [];
    return renderToStaticMarkup(<SitesListPage />);
  };
  const regionButton = (held: HeldCaps) => {
    seen.held = held;
    const html = renderToStaticMarkup(<SiteFormModal site={null} onDismiss={vi.fn()} onSaved={vi.fn()} />);
    expect(html).toContain('None yet');
    expect(html.includes('use + New')).toBe(seen.clicks.has('New'));
    return seen.clicks.has('New');
  };

  test('New site needs the capability without a limit', () => {
    for (const held of [all('inventory:*:*'), oldApi('inventory:sites:create')]) {
      expect(list(held).match(/New site/g)).toHaveLength(2); // the button and the empty table
    }
    for (const held of [none('inventory:*:*'), all('inventory:sites:read')]) {
      expect(list(held)).not.toContain('New site');
    }
  });

  test('+ New region needs its own capability, without a limit', () => {
    expect(regionButton(all('inventory:*:*'))).toBe(true);
    seen.clicks.clear();
    expect(regionButton(all('inventory:sites:create'))).toBe(false);
    expect(regionButton({ capabilities: ['inventory:*:*'], unlimited_capabilities: ['inventory:sites:create'] })).toBe(false);
  });
});

describe('organizations', () => {
  const actions = (held: HeldCaps | undefined) => {
    seen.held = held;
    const html = renderToStaticMarkup(<OrganizationsTab />);
    expect(html).toContain('Acme');
    return ['New organization', 'Edit Acme', 'Delete Acme'].filter((t) => html.includes(t));
  };

  test.each([
    ['limited', none('inventory:organizations:*'), ['Edit Acme']],
    ['unlimited', all('inventory:organizations:*'), ['New organization', 'Edit Acme', 'Delete Acme']],
    ['old API', oldApi('*'), ['New organization', 'Edit Acme', 'Delete Acme']],
    ['IPAM rights only', all('ipam:*:*'), []],
    ['identity not loaded', undefined, []],
  ])('%s', (_name, held, want) => {
    expect(actions(held)).toEqual(want);
  });

  test('name and ARIN OrgID are read-only for a limited user, with the reason', () => {
    const form = (canEditIdentity: boolean) => renderToStaticMarkup(
      <OrganizationForm org={ORG} canEditIdentity={canEditIdentity} onSaved={() => undefined} />,
    );
    const readOnly = (html: string) => (html.match(/<input[^>]*>/g) ?? [])
      .filter((i) => /readonly/i.test(i)).map((i) => /value="([^"]*)"/.exec(i)?.[1]);
    expect(readOnly(form(false))).toEqual(['Acme', 'ACME-1']);
    expect(form(false).split('Read-only: your access is limited').length - 1).toBe(2);
    expect(readOnly(form(true))).toEqual([]);
    expect(form(true)).not.toContain('Read-only');
  });
});
