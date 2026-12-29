// LIR fixtures. The LIR screens are an app of their own (packages/wren) and
// its API is a service of its own (packages/otter-go/cmd/lir); the specs reach
// both through E2E_BASE_URL, like a user does.
import { randomInt, randomUUID } from 'node:crypto';
import { expect, request, type APIRequestContext, type APIResponse, type Browser, type BrowserContext, type Locator, type Page } from '@playwright/test';
import { Api, CREDS } from './helpers';

export const TENANT_CAPS = [
  'lir:requests:create', 'lir:requests:read', 'lir:requests:cancel',
  'lir:allocations:read', 'lir:allocations:return-request', 'lir:pools:read',
];
export const OPERATOR_CAPS = [
  'lir:*:*', 'ipam:subnets:read', 'ipam:fabrics:read', 'ipam:vrfs:read',
  'ipam:supernets:read', 'ipam:supernets:update',
];
export const POOL_ADMIN_CAPS = ['lir:pools:read', 'lir:pools:create', 'lir:pools:update', 'lir:pools:delete'];
export const ORG_ADMIN_CAPS = ['inventory:organizations:*'];
export const ASN_EDITOR_CAPS = ['ipam:subnets:read', 'ipam:subnets:create', 'routing:asns:read', 'routing:asns:update'];

/** The API's answer to someone who approves their own request. */
export const OWN_REQUEST = { detail: 'you made this request; another person must approve it' };
/** What the pages show in place of the button. */
export const OWN_REQUEST_NOTE = 'You made this request. Another person must approve it.';

export type LirUser = { email: string; password: string; token: string };

/** Everything one spec file needs, under names no other run uses. */
export class LirWorld {
  readonly run = randomUUID().slice(0, 8);
  private approver?: LirUser;
  private constructor(
    private readonly rq: APIRequestContext,
    private readonly base: string,
    readonly admin: Api,
    private readonly adminToken: string,
  ) {}

  /** For beforeAll. Its `request` fixture ends there, so the world has a
   *  request context of its own; call `dispose` in afterAll. */
  static async create(baseURL: string): Promise<LirWorld> {
    const rq = await request.newContext();
    return new LirWorld(rq, baseURL, await Api.login(rq, baseURL), await signIn(rq, baseURL, CREDS.email, CREDS.password));
  }

  dispose(): Promise<void> {
    return this.rq.dispose();
  }

  async organization(label: string): Promise<{ id: string; name: string }> {
    const poc = (kind: string) => ({ [`${kind}_poc_name`]: 'E2E', [`${kind}_poc_email`]: 'e2e@example.test' });
    return this.admin.post('/organizations', {
      name: `E2E ${label} ${this.run}`, address_line1: '1 Test St', city: 'Testville', country: 'US',
      ...poc('admin'), ...poc('tech'), ...poc('abuse'),
    });
  }

  /** A user with a role of their own, limited to `organizationId` if given. */
  async user(label: string, caps: string[], organizationId?: string): Promise<LirUser> {
    const email = `e2e-lir-${label}-${this.run}@dcim.local`;
    const password = `E2E-${randomUUID()}`;
    const user = await this.admin.post('/admin/users', { email, display_name: `E2E ${label}`, is_active: true });
    const role = await this.admin.post('/admin/roles', { name: `E2E LIR ${label} ${this.run}`, permission_codes: caps });
    await this.admin.post('/admin/assignments', {
      user_id: user.id, role_id: role.id,
      scopes: organizationId ? [{ scope_type: 'organization', target_id: organizationId }] : [],
    });
    await this.ok(await this.call(this.adminToken, 'POST', `/admin/users/${user.id}/password`, { password }));
    return { email, password, token: await signIn(this.rq, this.base, email, password) };
  }

  /** A fabric with a default VRF, for source blocks and as a target of moves. */
  async fabric(label: string): Promise<{ id: string; vrfId: string; label: string }> {
    const slug = `e2e-${label.toLowerCase()}-${this.run}`;
    const name = `E2E ${label} ${this.run}`;
    const fabric = await this.admin.post('/ipam/fabrics', { name, slug });
    const vrf = await this.admin.post('/ipam/vrfs', { fabric_id: fabric.id, name: 'main', is_default: true });
    return { id: fabric.id, vrfId: vrf.id, label: `${name} (${slug})` };
  }

  /** An unattached /24. Random, because all allocations share one VRF. */
  async block(fabric: { id: string; vrfId: string }): Promise<{ id: string; prefix: string }> {
    const prefix = `10.${randomInt(1, 255)}.${randomInt(0, 256)}.0/24`;
    const net = await this.admin.post('/ipam/supernets', { fabric_id: fabric.id, vrf_id: fabric.vrfId, prefix });
    return { id: net.id, prefix };
  }

  /** A pool that gives out /25 to /30 from a /24 of its own. */
  async pool(label: string, fabric: { id: string; vrfId: string }): Promise<{ id: string; name: string; block: { id: string; prefix: string } }> {
    const pool = await this.admin.post('/lir/pools', {
      name: `E2E ${label} ${this.run}`, slug: `e2e-${label.toLowerCase()}-${this.run}`,
      ip_family: 4, min_prefix_length: 25, max_prefix_length: 30,
    });
    const block = await this.block(fabric);
    await this.ok(await this.call(this.adminToken, 'POST', `/lir/pools/${pool.id}/supernets`, { supernet_id: block.id }));
    return { id: pool.id, name: pool.name, block };
  }

  async request(organizationId: string, poolId: string, justification: string, prefixLength = 28): Promise<{ id: string }> {
    return this.admin.post('/lir/requests', {
      organization_id: organizationId, pool_id: poolId, ip_family: 4, prefix_length: prefixLength, justification,
    });
  }

  /** Approves a request that `admin` made: nobody may approve their own, so a
   *  second administrator does it. */
  async approve(requestId: string): Promise<{ allocation: { id: string; prefix: string; tenant_supernet_id: string } }> {
    this.approver ??= await this.user('approver', OPERATOR_CAPS);
    const r = await this.call(this.approver.token, 'POST', `/lir/requests/${requestId}/approve`, {});
    await this.ok(r);
    return r.json();
  }

  /** A NIC form for a new organization, made by `token`'s user. */
  async registration(
    organization: { id: string; name: string }, token = this.adminToken, status: 'draft' | 'submitted' = 'submitted',
  ): Promise<string> {
    const r = await this.call(token, 'POST', '/nic-registrations', {
      template_type: 'organization', action_type: 'N', organization_id: organization.id, status,
      payload: {
        agency: 'ARMY', organization_name: organization.name, address_line1: '1 Test St', city: 'Testville',
        state_code: 'VA',
      },
    });
    await this.ok(r);
    return (await r.json()).registration.id;
  }

  /** A private-use ASN owned by `organizationId`. Delete it with `admin`. */
  async asn(organizationId: string): Promise<{ id: string; name: string }> {
    return this.admin.post('/bgp/asns', {
      asn: randomInt(4_200_000_000, 4_294_967_295), name: `E2E ASN ${randomUUID().slice(0, 8)}`,
      kind: 'private', organization_id: organizationId, description: null,
    });
  }

  /** Any call as anyone; the caller checks the answer. */
  call(token: string | null, method: string, path: string, data?: unknown): Promise<APIResponse> {
    return this.rq.fetch(`${this.base}/api/v1${path}`, {
      method, data, headers: token ? { Authorization: `Bearer ${token}` } : {},
    });
  }

  private async ok(r: APIResponse): Promise<void> {
    expect(r.ok(), `${r.url()}: ${r.status()} ${await r.text()}`).toBeTruthy();
  }
}

async function signIn(rq: APIRequestContext, base: string, email: string, password: string): Promise<string> {
  const r = await rq.post(`${base}/api/v1/auth/login`, { data: { email, password } });
  expect(r.ok(), `login as ${email}: ${r.status()}`).toBeTruthy();
  return (await r.json()).access_token;
}

/** A browser of their own for one user; without a user, nobody is signed in.
 *  `problems` collects refused content and uncaught errors on every page. */
export async function contextFor(browser: Browser, baseURL: string, user?: LirUser): Promise<{ context: BrowserContext; problems: string[] }> {
  const context = await browser.newContext({
    baseURL,
    storageState: {
      cookies: [],
      origins: user ? [{ origin: new URL(baseURL).origin, localStorage: [{ name: 'dcim.token', value: user.token }] }] : [],
    },
  });
  const problems: string[] = [];
  context.on('page', (page) => {
    page.on('pageerror', (e) => problems.push(e.message));
    page.on('console', (m) => {
      if (m.type() === 'error' && /content security policy/i.test(m.text())) problems.push(m.text());
    });
  });
  return { context, problems };
}

export const heading = (page: Page, name: string | RegExp): Locator => page.getByRole('heading', { level: 1, name });
export const said = (page: Page, text: string | RegExp): Locator => page.getByRole('status').filter({ hasText: text });
export const rowOf = (page: Page, text: string): Locator => page.getByRole('row').filter({ hasText: text });
export const button = (scope: Page | Locator, name: string): Locator => scope.getByRole('button', { name, exact: true });
