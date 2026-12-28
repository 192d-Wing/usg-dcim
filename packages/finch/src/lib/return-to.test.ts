import { beforeEach, describe, expect, test } from 'vitest';
import { MemoryStorage } from '@/test/fake-bridge';
import { isReturnPath, rememberReturnTo, returnToFrom, takeReturnTo } from './return-to';

// The accepted and refused examples of is_return_path in
// packages/wren/src/session/sign_in.rs, plus a few more at the end.
const ACCEPTED = [
  '/lir', '/lir/', '/lir/requests', '/lir?x=/../y', '/lir/pools/a-1',
  '/lir/requests?q=50%25', '/lir/...', `/lir/${'a'.repeat(1019)}`,
];
const REFUSED = [
  '', '/', 'lir/', '/lirx', '/admin', '//evil.example/lir/', '/\\evil.example',
  '/lir/\\..\\admin', '/lir//evil.example', '/lir/../admin', '/lir/./x', '/lir/..',
  '/lir/%2e%2e/admin', '/lir/%2F%2Fevil.example', '/lir/a\nb', '/lir/a b', '/lir/#x',
  'https://evil.example/lir/', 'javascript:alert(1)', `/lir/${'a'.repeat(1024)}`,
  '/LIR/', '/lir/a\u0085b', '/lir/a\u00a0b', '/lir?a\tb', '/lir?a\\b', '/lir?a#b',
  // 1024 is a limit on bytes, not on characters.
  `/lir/${'a'.repeat(1020)}`, `/lir/${'\u00e9'.repeat(510)}`,
];

describe('isReturnPath', () => {
  test.each(ACCEPTED)('accepts %j', (p) => expect(isReturnPath(p)).toBe(true));
  test.each(REFUSED)('refuses %j', (p) => expect(isReturnPath(p)).toBe(false));
  test.each([null, undefined, 1, {}])('refuses %j', (p) => expect(isReturnPath(p)).toBe(false));
});

describe('returnToFrom', () => {
  test('decodes once', () => {
    expect(returnToFrom('?next=%2Flir%2Fpools%2F7%3Fa%3D1%26b%3D2')).toBe('/lir/pools/7?a=1&b=2');
    expect(returnToFrom('?next=%2Flir%2F%252e%252e%2Fadmin')).toBeNull();
  });
  test('ignores a missing or foreign target', () => {
    expect(returnToFrom('')).toBeNull();
    expect(returnToFrom('?next=https%3A%2F%2Fevil.example%2Flir%2F')).toBeNull();
    expect(returnToFrom('?next=//evil.example')).toBeNull();
  });
});

describe('the path kept during SSO', () => {
  let storage: MemoryStorage;
  beforeEach(() => {
    storage = new MemoryStorage();
    (globalThis as any).sessionStorage = storage;
  });

  test('is read once', () => {
    rememberReturnTo('/lir/requests');
    expect(storage.store.get('dcim.login.next')).toBe('/lir/requests');
    expect(takeReturnTo()).toBe('/lir/requests');
    expect(takeReturnTo()).toBeNull();
  });
  test('is checked again when read, and removed even if refused', () => {
    storage.store.set('dcim.login.next', 'https://evil.example/');
    expect(takeReturnTo()).toBeNull();
    expect(storage.store.size).toBe(0);
  });
  test.each([null, '//evil.example'])('%j drops the path of an abandoned sign-in', (next) => {
    rememberReturnTo('/lir/');
    rememberReturnTo(next);
    expect(storage.store.size).toBe(0);
  });
});
