import type { ReactNode } from 'react';
import { useIsAuthenticated } from '@refinedev/core';

/** Guard for the signed-in pages. Refine's <Authenticated> renders nothing
 *  whenever its check is in flight, also for the background refetch on window
 *  focus, which unmounts the page and drops open forms. This one keeps the
 *  page until a check says that the user is signed out. */
export function RequireAuth({ fallback, children }: Readonly<{ fallback: ReactNode; children: ReactNode }>) {
  const { data, isFetching } = useIsAuthenticated();
  if (data?.authenticated) return children;
  // Signed out may be a stale answer, for example just after sign-in.
  return isFetching ? null : fallback;
}
