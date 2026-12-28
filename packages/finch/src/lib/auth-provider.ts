import type { AuthProvider } from '@refinedev/core';
import { http, TOKEN_KEY } from './http';
import { endSession, getEmbeddedIdentity, isEmbedded, setEmbeddedIdentity } from './embedded';
import { isReturnPath } from './return-to';

type Identity = {
  id: string | null;
  email: string | null;
  capabilities: string[];
};

const IDENTITY_KEY = 'dcim.identity';
const ID_TOKEN_KEY = 'dcim.id_token';

// Embedded in the console: identity lives in memory only (no token,
// identity or id_token in localStorage), sign-in/out belong to the
// console, and a 401 never redirects to /login (the shell shows its
// "session ended" state instead).
export const embeddedAuthProvider: AuthProvider = {
  async login() {
    return {
      success: false,
      error: { name: 'LoginError', message: 'Sign-in is handled by the console.' },
    };
  },
  async logout() {
    return { success: true };
  },
  async check() {
    try {
      const me = await http.get('/auth/me');
      if (me.data?.auth_mode !== 'console') {
        endSession();
        return { authenticated: false, logout: false };
      }
      setEmbeddedIdentity({
        id: me.data.user?.id ?? null,
        email: me.data.user?.email ?? null,
        capabilities: me.data.capabilities ?? [],
      });
      return { authenticated: true };
    } catch {
      // 401 already ended the session via the http interceptor; this also
      // covers network failures. endSession() is idempotent (one notify).
      endSession();
      return { authenticated: false, logout: false };
    }
  },
  async onError() {
    return {};
  },
  async getPermissions() {
    return getEmbeddedIdentity()?.capabilities ?? [];
  },
  async getIdentity() {
    return getEmbeddedIdentity();
  },
};

export const standaloneAuthProvider: AuthProvider = {
  async login({ email, password, next }: { email: string; password: string; next?: string | null }) {
    try {
      const r = await http.post('/auth/login', { email, password });
      localStorage.setItem(TOKEN_KEY, r.data.access_token);
      const me = await http.get('/auth/me');
      const identity: Identity = {
        id: me.data.user.id,
        email: me.data.user.email,
        capabilities: me.data.capabilities ?? [],
      };
      localStorage.setItem(IDENTITY_KEY, JSON.stringify(identity));
      // With a page to return to, the signed-in branch of /login leaves
      // for it; a redirectTo here would route into this app first.
      return isReturnPath(next) ? { success: true } : { success: true, redirectTo: '/' };
    } catch (err: any) {
      // The API 401s with {"detail": "invalid credentials"}, which is
      // not the {error:{...}} envelope http.ts normalizes — so the
      // status lives on the raw axios error for that path.
      const status = err?.statusCode ?? err?.response?.status;
      const message =
        status === 401
          ? 'Invalid email or password.'
          : err?.response?.data?.detail ?? err?.message ?? 'Sign-in failed.';
      return { success: false, error: { name: 'LoginError', message } };
    }
  },

  async logout() {
    // Capture the id_token before wiping local state, so we can pass
    // it to Keycloak's end-session endpoint and terminate the SSO
    // session — without this, the IdP cookie stays alive and the
    // next "Login using DOD E-ICAM" click silently re-signs the user in.
    const idToken = localStorage.getItem(ID_TOKEN_KEY);
    // Best-effort: revoke our session JWT server-side so a leaked
    // copy can't be replayed during its remaining TTL. The interceptor
    // attaches the bearer header from localStorage; do this BEFORE
    // we wipe.
    try {
      await http.post('/auth/logout');
    } catch {
      // Ignore — server-side revocation is defense in depth; we still
      // clear local state below so the SPA itself forgets the token.
    }
    localStorage.removeItem(TOKEN_KEY);
    localStorage.removeItem(IDENTITY_KEY);
    localStorage.removeItem(ID_TOKEN_KEY);
    if (idToken) {
      const redirect = encodeURIComponent(`${globalThis.location.origin}/login`);
      const hint = encodeURIComponent(idToken);
      globalThis.location.href =
        `/api/v1/auth/oidc/logout?id_token_hint=${hint}&post_logout_redirect_uri=${redirect}`;
      // The browser navigation above wins over any redirectTo Refine
      // tries to apply, so we just acknowledge success.
      return { success: true };
    }
    return { success: true, redirectTo: '/login' };
  },

  async check() {
    const token = localStorage.getItem(TOKEN_KEY);
    if (!token) return { authenticated: false, redirectTo: '/login', logout: false };
    try {
      const me = await http.get('/auth/me');
      const identity: Identity = {
        id: me.data.user.id,
        email: me.data.user.email,
        capabilities: me.data.capabilities ?? [],
      };
      localStorage.setItem(IDENTITY_KEY, JSON.stringify(identity));
      return { authenticated: true };
    } catch {
      return { authenticated: false, redirectTo: '/login', logout: true };
    }
  },

  async onError(error: any) {
    if (error?.statusCode === 401) {
      return { logout: true, redirectTo: '/login' };
    }
    return {};
  },

  async getPermissions() {
    const id = identityFromCache();
    return id?.capabilities ?? [];
  },

  async getIdentity() {
    return identityFromCache();
  },
};

// Dispatches per call so detection (which completes before first render)
// decides the branch; standalone behaviour is the original provider.
export const authProvider: AuthProvider = {
  login: (p) => (isEmbedded() ? embeddedAuthProvider : standaloneAuthProvider).login(p),
  logout: (p) => (isEmbedded() ? embeddedAuthProvider : standaloneAuthProvider).logout(p),
  check: (p) => (isEmbedded() ? embeddedAuthProvider : standaloneAuthProvider).check(p),
  onError: (e) => (isEmbedded() ? embeddedAuthProvider : standaloneAuthProvider).onError(e),
  getPermissions: (p) => (isEmbedded() ? embeddedAuthProvider : standaloneAuthProvider).getPermissions!(p),
  getIdentity: (p) => (isEmbedded() ? embeddedAuthProvider : standaloneAuthProvider).getIdentity!(p),
};

function identityFromCache(): Identity | null {
  const raw = localStorage.getItem(IDENTITY_KEY);
  if (!raw) return null;
  try {
    return JSON.parse(raw) as Identity;
  } catch {
    return null;
  }
}
