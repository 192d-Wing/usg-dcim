import { expect, test, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';

const check = vi.hoisted(() => ({ current: {} as { data?: { authenticated: boolean }; isFetching: boolean } }));
vi.mock('@refinedev/core', () => ({ useIsAuthenticated: () => check.current }));

const { RequireAuth } = await import('./require-auth');

test.each([
  ['first check in flight', undefined, true, ''],
  ['signed in', true, false, 'page'],
  ['signed in, checking again', true, true, 'page'],
  ['signed out', false, false, 'login'],
  ['signed out, checking again', false, true, ''],
  ['check failed', undefined, false, 'login'],
])('%s', (_name, authenticated, isFetching, shown) => {
  check.current = { data: authenticated === undefined ? undefined : { authenticated }, isFetching };
  expect(renderToStaticMarkup(<RequireAuth fallback="login">page</RequireAuth>)).toBe(shown);
});
