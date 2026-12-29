import { beforeEach, expect, test, vi } from 'vitest';
import { MemoryStorage } from '@/test/fake-bridge';

const storage = new MemoryStorage();
(globalThis as any).localStorage = storage;
(globalThis as any).sessionStorage = new MemoryStorage();
(globalThis as any).location = { origin: 'https://dcim.test', href: 'https://dcim.test/' };

const { http, TOKEN_KEY } = await import('./http');
const { standaloneAuthProvider: auth } = await import('./auth-provider');

let me: Record<string, unknown>;
beforeEach(() => {
  storage.clear();
  http.defaults.adapter = vi.fn((config: any) => Promise.resolve({
    status: 200, statusText: 'OK', headers: {}, config,
    data: { access_token: 't', user: { id: 'u', email: 'u@dcim.test' }, capabilities: ['a:b:c'], ...me },
  }));
});

for (const [name, run] of [
  ['sign-in', () => auth.login({ email: 'a', password: 'b' })],
  ['session check', () => { storage.setItem(TOKEN_KEY, 't'); return auth.check(); }],
] as const) {
  test(`${name} keeps which capabilities have no limit`, async () => {
    me = { unlimited_capabilities: [] };
    await run();
    expect(await auth.getIdentity!()).toMatchObject({ capabilities: ['a:b:c'], unlimited_capabilities: [] });
  });

  test(`${name} keeps it open when the API does not say`, async () => {
    me = {};
    await run();
    expect(await auth.getIdentity!()).not.toHaveProperty('unlimited_capabilities');
  });
}
