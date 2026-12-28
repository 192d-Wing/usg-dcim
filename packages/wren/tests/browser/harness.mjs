// The browser, the origins and what every check needs.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import { start } from './stub.mjs';

const require = createRequire(import.meta.url);
const { chromium } = require('playwright');
const axeSource = fs.readFileSync(require.resolve('axe-core/axe.min.js'), 'utf8');

export const stub = await start();
export const { state, tool } = stub;
export const browser = await chromium.launch();
export const SHOTS = process.env.SHOTS;

/** A page that fails the check on any console, page, network or CSP error. */
export async function open({ token, allow = [], theme = 'light', mobile = false, frameTheme = 'light' } = {}) {
  const context = await browser.newContext({
    colorScheme: theme,
    locale: 'en-US',
    timezoneId: 'UTC',
    viewport: mobile ? { width: 375, height: 800 } : { width: 1200, height: 800 },
  });
  await context.exposeFunction('plan', () => ({ init: state.init, refresh: state.consoleRefresh, theme: frameTheme }));
  await context.exposeFunction('refreshed', (ok) => {
    if (ok) state.gate = true;
  });
  const bad = [];
  await context.exposeFunction('violation', (v) => bad.push(`CSP ${v}`));
  await context.addInitScript(() =>
    addEventListener('securitypolicyviolation', (e) => window.violation(`${e.violatedDirective} ${e.blockedURI}`)),
  );
  if (token) {
    await context.addInitScript(
      ([origin, value]) => {
        if (location.origin === origin && !sessionStorage.planted) {
          sessionStorage.planted = '1';
          localStorage.setItem('dcim.token', value);
        }
      },
      [tool, token],
    );
  }
  const page = await context.newPage();
  page.on('console', (m) => {
    // Chromium ignores the integrity attribute Trunk puts on WASM preloads.
    if (['error', 'warning'].includes(m.type()) && !m.text().includes('crbug.com/981419')) bad.push(m.text());
  });
  page.on('pageerror', (e) => bad.push(String(e)));
  page.on('requestfailed', (r) => bad.push(`failed ${r.url()} ${r.failure()?.errorText}`));
  return {
    context,
    page,
    async done() {
      // Chromium logs every 4xx and 5xx; a check names those it causes.
      const rest = bad.filter((b) => !allow.some((a) => b.includes(a)));
      await context.close();
      assert.deepEqual(rest, []);
    },
  };
}

export async function axe(target, what) {
  // CDP evaluation is not subject to the page's CSP.
  await target.evaluate(axeSource);
  const found = await target.evaluate(async () => {
    const r = await axe.run(document, { runOnly: ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa', 'best-practice'] });
    return { bad: r.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(' | ')}`), passes: r.passes.length };
  });
  assert.ok(found.passes > 5, what);
  assert.deepEqual(found.bad, [], what);
}

export const heading = (scope, name) => scope.getByRole('heading', { level: 1, name, exact: true }).waitFor();

/** Runs the checks whose name contains the first argument, or all. */
export async function run(checks) {
  const only = process.argv[2];
  let failed = 0;
  for (const [name, check] of Object.entries(checks)) {
    if (only && !name.includes(only)) continue;
    stub.reset();
    try {
      await check();
      console.log(`ok    ${name}`);
    } catch (e) {
      failed += 1;
      console.log(`FAIL  ${name}\n${e.stack}\n`);
    }
  }
  console.log(`Chromium ${browser.version()}: ${failed} failed`);
  await browser.close();
  stub.close();
  process.exitCode = failed ? 1 : 0;
}
