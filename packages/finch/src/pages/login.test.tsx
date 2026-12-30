import { beforeEach, describe, expect, test, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { StaticRouter } from 'react-router';
import { MemoryStorage, fakeBridge, meFetch } from '@/test/fake-bridge';

vi.mock('react', async (original) => (await import('@/test/run-effects')).runEffects(original));
vi.mock('@refinedev/react-router', () => ({
  NavigateToResource: (p: { resource: string }) => `to:${p.resource}`,
}));

const local = new MemoryStorage();
const session = new MemoryStorage();
const replace = vi.fn();
(globalThis as any).localStorage = local;
(globalThis as any).sessionStorage = session;
(globalThis as any).location = { origin: 'https://dcim.test', replace };

const { SignedInPage } = await import('./login');
const { completeSignIn } = await import('./login-callback');
const { standaloneAuthProvider } = await import('@/lib/auth-provider');
const { http } = await import('@/lib/http');
const { initEmbedded, resetEmbeddedForTests } = await import('@/lib/embedded');

const answer = (config: any) => Promise.resolve({
  status: 200, statusText: 'OK', headers: {}, config,
  data: { access_token: 't', user: { id: 'u', email: 'u@dcim.test' }, capabilities: [] },
});

beforeEach(() => {
  resetEmbeddedForTests();
  local.clear();
  session.clear();
  replace.mockClear();
  http.defaults.adapter = vi.fn(answer);
});

describe('/login when signed in', () => {
  const render = (search: string) => renderToStaticMarkup(
    <StaticRouter location={`/login${search}`}><SignedInPage /></StaticRouter>,
  );

  test('goes back to the page that asked for the sign-in', () => {
    expect(render('?next=%2Flir%2Frequests%3Fa%3D1')).toBe('');
    expect(replace.mock.calls).toEqual([['/lir/requests?a=1']]);
  });
  test.each(['', '?next=https%3A%2F%2Fevil.example%2F', '?next=%2Fadmin'])('goes to Sites with %j', (search) => {
    expect(render(search)).toBe('to:inventory/sites');
    expect(replace).not.toHaveBeenCalled();
  });
  test('ignores the target when embedded', async () => {
    const fb = fakeBridge();
    await initEmbedded({ connect: fb.connect, fetch: meFetch({ user: { id: 'u' }, auth_mode: 'console' }) });
    expect(render('?next=%2Flir%2F')).toBe('to:inventory/sites');
    expect(replace).not.toHaveBeenCalled();
  });
});

describe('password sign-in', () => {
  const login = (next?: string | null) => standaloneAuthProvider.login({ email: 'a', password: 'b', next });

  test('leaves the way back to the /login route', async () => {
    expect(await login('/lir/requests')).toEqual({ success: true });
  });
  test.each([undefined, null, '//evil.example'])('goes home with next %j', async (next) => {
    expect(await login(next)).toEqual({ success: true, redirectTo: '/' });
  });
});

describe('SSO callback', () => {
  const KEY = 'dcim.login.next';
  const params = (s: string) => new URLSearchParams(s);

  test.each([
    ['/lir/requests', '/lir/requests'],
    ['https://evil.example/', '/'],
    [null, '/'],
  ])('kept path %j loads %s', async (kept, to) => {
    if (kept) session.store.set(KEY, kept);
    session.store.set('dcim.oidc.state', 's');
    expect(await completeSignIn(params('code=c&state=s'))).toBe(to);
    expect(local.store.get('dcim.token')).toBe('t');
    expect(session.store.size).toBe(0);
  });

  test('keeps which capabilities have no limit', async () => {
    http.defaults.adapter = vi.fn(async (config: any) => {
      const r = await answer(config);
      return { ...r, data: { ...r.data, capabilities: ['a:b:c'], unlimited_capabilities: [] } };
    });
    await completeSignIn(params('code=c'));
    expect(JSON.parse(local.store.get('dcim.identity')!))
      .toMatchObject({ capabilities: ['a:b:c'], unlimited_capabilities: [] });
  });

  test.each([
    ['error=access_denied&error_description=No', 'No'],
    ['', 'Missing authorization code in callback URL.'],
    ['code=c&state=other', 'Sign-in state mismatch. Please retry.'],
  ])('%j fails and removes the kept path', async (query, message) => {
    session.store.set(KEY, '/lir/');
    session.store.set('dcim.oidc.state', 's');
    await expect(completeSignIn(params(query))).rejects.toThrow(message);
    expect(session.store.size).toBe(0);
    expect(http.defaults.adapter).not.toHaveBeenCalled();
  });

  test('a refusal by the API shows its reason and removes the kept path', async () => {
    session.store.set(KEY, '/lir/');
    http.defaults.adapter = vi.fn((config: any) => Promise.reject(Object.assign(new Error('403'), {
      config, response: { status: 403, data: { detail: 'account disabled' } },
    })));
    await expect(completeSignIn(params('code=c'))).rejects.toThrow('account disabled');
    expect(session.store.size).toBe(0);
  });
});
