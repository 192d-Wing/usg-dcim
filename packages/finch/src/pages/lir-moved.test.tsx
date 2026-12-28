import { beforeEach, describe, expect, test, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { StaticRouter } from 'react-router';
import { fakeBridge, meFetch } from '@/test/fake-bridge';

vi.mock('react', async (original) => (await import('@/test/run-effects')).runEffects(original));
const button = vi.hoisted(() => ({ onClick: undefined as undefined | (() => void) }));
vi.mock('@cloudscape-design/components/button', () => ({
  default: (p: { children: string; onClick: () => void }) => {
    button.onClick = p.onClick;
    return p.children;
  },
}));
vi.mock('@cloudscape-design/components/alert', () => ({
  default: (p: { children: string }) => p.children,
}));

const { LirMovedPage } = await import('./lir-moved');
const { initEmbedded, resetEmbeddedForTests } = await import('@/lib/embedded');

const replace = vi.fn();
const assign = vi.fn();
(globalThis as any).location = { replace, assign };
const render = (path: string) => renderToStaticMarkup(
  <StaticRouter location={path}><LirMovedPage /></StaticRouter>,
);

beforeEach(() => {
  resetEmbeddedForTests();
  replace.mockClear();
  assign.mockClear();
});

describe('standalone', () => {
  test('/lir loads the LIR app once', () => {
    render('/lir');
    expect(replace.mock.calls).toEqual([['/lir/']]);
  });

  // finch answering at /lir/ means nothing routes to the app. Loading it
  // again would get finch again, without end.
  test.each(['/lir/', '/lir/?a=1', '/lir/requests', '/lir//', '/LIR', '/LIR/'])(
    'never redirects at %s', (path) => {
      expect(render(path)).toContain('The LIR app is not available at this address.');
      expect(replace).not.toHaveBeenCalled();
      expect(assign).not.toHaveBeenCalled();
    },
  );
});

describe('embedded', () => {
  test.each(['/lir', '/lir/', '/lir/requests'])('%s offers the console entry, on click only', async (path) => {
    const fb = fakeBridge();
    await initEmbedded({ connect: fb.connect, fetch: meFetch({ user: { id: 'u' }, auth_mode: 'console' }) });
    expect(render(path)).toContain('LIR has its own entry in the console.');
    expect(replace).not.toHaveBeenCalled();
    expect(fb.bridge()!.calls.navigateConsole).toBeUndefined();
    button.onClick!();
    expect(fb.bridge()!.calls.navigateConsole).toEqual([['lir', '/']]);
  });
});
