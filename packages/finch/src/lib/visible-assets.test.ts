import { beforeEach, expect, test, vi } from 'vitest';
import { MemoryStorage } from '@/test/fake-bridge';

(globalThis as any).localStorage = new MemoryStorage();
const { http } = await import('./http');
const { getVisibleAssets } = await import('./visible-assets');

let status: Record<string, number>;
beforeEach(() => {
  http.defaults.adapter = vi.fn((config: any) => {
    const id = config.url.split('/').pop();
    if (!status[id]) return Promise.resolve({ status: 200, statusText: 'OK', headers: {}, config, data: { id } });
    return Promise.reject(Object.assign(new Error('failed'), {
      config, response: { status: status[id], data: { detail: `no ${id}` } },
    }));
  });
});

test('a refused or missing asset does not hide the others', async () => {
  status = { b: 403, c: 404 };
  expect(await getVisibleAssets(['a', 'b', 'c', 'd'])).toEqual([{ id: 'a' }, { id: 'd' }]);
});

test('any other failure is not hidden', async () => {
  status = { b: 500 };
  await expect(getVisibleAssets(['a', 'b'])).rejects.toThrow('no b');
});
