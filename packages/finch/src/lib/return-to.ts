// Where to go after sign-in when another DCIM app sent the user here.
//
// wren, the LIR app, opens /login?next=<path>. Anyone can write such a link,
// so only paths of that app are accepted and anything else is ignored.

const NEXT_KEY = 'dcim.login.next';
const MAX_BYTES = 1024;

/** The same rules as is_return_path in packages/wren/src/session/sign_in.rs.
 *  Change both together. */
export function isReturnPath(path: unknown): path is string {
  if (typeof path !== 'string') return false;
  const end = path.search(/[?#]/);
  const route = end < 0 ? path : path.slice(0, end);
  // No path of the app has an escape, so refusing "%" rules out hidden dots
  // and slashes. Dot segments could climb out of /lir.
  return (route === '/lir' || route.startsWith('/lir/'))
    && new TextEncoder().encode(path).length <= MAX_BYTES
    && !/[\\#\p{Cc}\p{White_Space}]/u.test(path)
    && !route.includes('//')
    && !route.includes('%')
    && !route.split('/').some((s) => s === '.' || s === '..');
}

/** The valid `next` of a /login query string, or null. */
export function returnToFrom(search: string): string | null {
  const next = new URLSearchParams(search).get('next');
  return isReturnPath(next) ? next : null;
}

/** Keeps the path while the user is at the identity provider. Without one,
 *  drops what an abandoned sign-in left behind. */
export function rememberReturnTo(next: string | null): void {
  if (isReturnPath(next)) sessionStorage.setItem(NEXT_KEY, next);
  else sessionStorage.removeItem(NEXT_KEY);
}

/** Reads the kept path once: it is removed even if it is not valid. */
export function takeReturnTo(): string | null {
  const next = sessionStorage.getItem(NEXT_KEY);
  sessionStorage.removeItem(NEXT_KEY);
  return isReturnPath(next) ? next : null;
}
