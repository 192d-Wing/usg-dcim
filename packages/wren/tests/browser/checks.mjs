// Run through run.sh.
import assert from 'node:assert/strict';
import { flows } from './flows.mjs';
import { SHOTS, axe, heading, open, run, state, stub, tool } from './harness.mjs';

const POOL = '/pools/0b9d6c1e-0000-4000-8000-000000000001';
const jwt = (exp) => `x.${Buffer.from(JSON.stringify({ exp })).toString('base64url')}.x`;
const calls = (path) => state.log.filter((r) => r.path.startsWith(path));

const storage = (page) => page.evaluate(() => ({ ...localStorage }));
const is401 = ['status of 401'];

const checks = {
  async 'standalone: signed in, refresh not needed'() {
    const { page, done } = await open({ token: 'token-1' });
    await page.goto(`${tool}/lir/requests`);
    await heading(page, 'My requests');
    await page.getByText('op@example.test').waitFor();
    // me_local holds lir:*:read and ipam:subnets:read.
    const nav = await page.locator('nav li').allInnerTexts();
    assert.deepEqual(nav, ['My requests', 'Allocations', 'Pools', 'Unassigned']);
    await page.getByText('Requests (731)').waitFor();
    // Access first, then what the screen needs, each once.
    assert.deepEqual(state.log.map((r) => r.path), ['/api/v1/auth/me', '/api/v1/lir/requests?limit=200', '/api/v1/organizations?page_size=500']);
    assert.equal(state.log[0].auth, 'Bearer token-1');
    assert.equal(await page.evaluate(() => document.activeElement.tagName), 'BODY');
    await axe(page, 'app');
    await done();
  },

  async 'standalone: denied capability'() {
    const { page, done } = await open({ token: 'token-1' });
    await page.goto(`${tool}/lir/approvals`);
    await heading(page, 'Approvals');
    await page.getByText('lir:requests:approve or lir:requests:reject').waitFor();
    await axe(page, 'denied');
    await done();
  },

  async 'standalone: no permissions at all'() {
    state.me = 'me_no_capabilities';
    const { page, done } = await open({ token: 'token-1' });
    await page.goto(`${tool}/lir/`);
    await heading(page, 'No LIR access');
    await done();
  },

  async 'standalone: loading state until the user is known'() {
    state.delay = 900;
    const { page, done } = await open({ token: 'token-1' });
    await page.goto(`${tool}/lir/approvals`);
    await page.getByText('Checking your access').waitFor();
    assert.equal(await page.locator('nav').count(), 0);
    assert.equal(await page.getByText('may not open').count(), 0);
    await page.getByText('may not open').waitFor();
    await done();
  },

  async 'standalone: signed out goes to sign-in with a return path'() {
    const { page, done } = await open();
    await page.goto(`${tool}/lir${POOL}?a=1&b=2`);
    await heading(page, 'finch /login');
    const url = new URL(page.url());
    assert.equal(url.origin + url.pathname, `${tool}/login`);
    assert.equal(url.searchParams.get('next'), `/lir${POOL}?a=1&b=2`);
    assert.equal(state.log.length, 0, 'no request without a token');
    await done();
  },

  async 'standalone: refused token is refreshed and stored like finch'() {
    state.good = 'other';
    const { page, done } = await open({ token: 'token-1', allow: is401 });
    await page.goto(`${tool}/lir/requests`);
    await heading(page, 'My requests');
    assert.deepEqual(state.log.slice(0, 3).map((r) => `${r.method} ${r.path} ${r.auth}`), [
      'GET /api/v1/auth/me Bearer token-1',
      'POST /api/v1/auth/refresh Bearer token-1',
      'GET /api/v1/auth/me Bearer token-2',
    ]);
    assert.deepEqual(await storage(page), { 'dcim.token': 'token-2', 'dcim.id_token': 'id-2' });
    await done();
  },

  async 'standalone: a write with an expired token refreshes first'() {
    const { page, done } = await open({ token: 'token-1' });
    await page.goto(`${tool}/lir/gallery`);
    await page.getByText('Requests (731)').waitFor();
    await page.evaluate((t) => localStorage.setItem('dcim.token', t), jwt(Math.floor(Date.now() / 1000) - 60));
    state.log = [];
    await page.getByRole('button', { name: 'Submit', exact: true }).click();
    await page.getByText('submitted cancelled').waitFor();
    assert.deepEqual(state.log.map((r) => `${r.method} ${r.path}`), [
      'POST /api/v1/auth/refresh',
      'POST /api/v1/lir/requests',
    ]);
    await done();
  },

  async 'standalone: failed refresh signs out'() {
    Object.assign(state, { good: 'other', refresh: 'refused' });
    const { page, done } = await open({ token: 'token-1', allow: [...is401, 'status of 400'] });
    await page.goto(`${tool}/lir/requests`);
    await heading(page, 'finch /login');
    assert.equal(calls('/api/v1/auth/refresh').length, 1);
    // finch owns its keys; wren does not clear them.
    assert.equal((await storage(page))['dcim.token'], 'token-1');
    await done();
  },

  async 'standalone: unreachable refresh offers a retry'() {
    Object.assign(state, { good: 'other', refresh: 'down' });
    const { page, done } = await open({ token: 'token-1', allow: [...is401, 'status of 503'] });
    await page.goto(`${tool}/lir/requests`);
    await page.getByText('Your access could not be checked').waitFor();
    state.refresh = 'ok';
    await page.getByRole('button', { name: 'Try again' }).click();
    await heading(page, 'My requests');
    await done();
  },

  async 'standalone: sign-out in another tab ends this one'() {
    const { context, page, done } = await open({ token: 'token-1' });
    await page.goto(`${tool}/lir/requests`);
    await heading(page, 'My requests');
    const other = await context.newPage();
    await other.goto(`${tool}/`);
    await other.evaluate(() => localStorage.removeItem('dcim.token'));
    await heading(page, 'finch /login');
    await done();
  },

  async 'standalone: sign-out link leaves for finch'() {
    const { page, done } = await open({ token: 'token-1' });
    await page.goto(`${tool}/lir/requests`);
    await page.getByRole('link', { name: 'Sign out' }).click();
    await heading(page, 'finch /logout');
    await done();
  },

  async 'standalone: six 401s share one refresh'() {
    const { page, done } = await open({ token: 'token-1', allow: is401 });
    await page.goto(`${tool}/lir/gallery`);
    await page.getByText('Requests (731)').waitFor();
    Object.assign(state, { good: 'other', delay: 60, log: [] });
    await page.getByRole('button', { name: 'Load six' }).click();
    await page.getByText('6 of 6 loaded').waitFor();
    assert.equal(calls('/api/v1/auth/refresh').length, 1);
    assert.equal(calls('/api/v1/ipam/fabrics').length, 12);
    await done();
  },

  async 'standalone: a refused write is not sent again'() {
    const { page, done } = await open({ token: 'token-1', allow: is401 });
    await page.goto(`${tool}/lir/gallery`);
    await page.getByText('Requests (731)').waitFor();
    Object.assign(state, { good: 'other', log: [] });
    const submit = page.getByRole('button', { name: 'Submit', exact: true });
    await submit.click();
    await page.locator('section').first().getByRole('alert').filter({ hasText: /\w/ }).waitFor();
    assert.equal(calls('/api/v1/lir/requests').length, 1);
    await submit.click();
    await page.getByText('submitted cancelled').waitFor();
    assert.equal(calls('/api/v1/lir/requests').length, 2);
    await done();
  },

  async 'standalone: a failed load can be retried'() {
    const { page, done } = await open({ token: 'token-1', allow: ['status of 500'] });
    state.overrides['GET /api/v1/lir/requests'] = [500, '{"detail":"<b>boom</b>"}'];
    await page.goto(`${tool}/lir/gallery`);
    await page.getByText('Requests could not be loaded').waitFor();
    assert.equal(await page.locator('#requests b').count(), 0);
    state.overrides = {};
    await page.getByRole('button', { name: 'Try again' }).click();
    await page.getByText('Requests (731)').waitFor();
    // Markup in a justification is shown, not run.
    await page.getByText('<script>').first().waitFor();
    assert.equal(await page.locator('#requests script').count(), 0);
    await page.getByText('On hold').first().waitFor();
    await done();
  },

  async 'components: form errors'() {
    const { page, done } = await open({ token: 'token-1' });
    await page.goto(`${tool}/lir/gallery`);
    const submit = page.getByRole('button', { name: 'Submit form' });
    const summary = page.getByRole('group', { name: 'Problems in this form' });
    const focused = () => page.evaluate(() => document.activeElement.id || document.activeElement.ariaLabel);
    await submit.click();
    await summary.waitFor();
    assert.equal(await focused(), 'Problems in this form');
    await summary.getByRole('button', { name: 'Enter a prefix length, such as 28' }).click();
    assert.equal(await focused(), 'length');
    const length = page.getByLabel('Prefix length');
    assert.equal(await length.getAttribute('aria-invalid'), 'true');
    assert.equal(await length.getAttribute('aria-describedby'), 'length-hint length-error');
    await axe(page, 'form with errors');
    await submit.click();
    assert.equal(await focused(), 'Problems in this form', 'a second failed submit takes focus again');
    await length.fill('28');
    await page.getByLabel('Address family').selectOption('6');
    await page.getByLabel('Reason').fill('Lab');
    await submit.click();
    await page.getByRole('status').filter({ hasText: 'Request submitted' }).waitFor();
    assert.equal(await summary.count(), 0);
    assert.equal(await page.getByLabel('Address family').inputValue(), '6');
    await done();
  },

  async 'components: dialog and focus'() {
    const { page, done } = await open({ token: 'token-1' });
    await page.goto(`${tool}/lir/gallery`);
    const dialog = page.getByRole('dialog', { name: 'Return allocation' });
    const focused = () => page.evaluate(() => document.activeElement.innerText || document.activeElement.id);
    const opener = page.getByRole('button', { name: 'Return 198.51.100.0/28' });
    await opener.click();
    await dialog.waitFor();
    assert.equal(await focused(), 'Keep');
    await axe(page, 'dialog');
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/dialog.png` });

    // Work under way: Escape does nothing, however often.
    await dialog.getByLabel('Working').check();
    for (let i = 0; i < 3; i++) await page.keyboard.press('Escape');
    const stillOpen = await dialog.isVisible();
    if (stillOpen) await dialog.getByLabel('Working').uncheck();
    assert.ok(stillOpen, 'busy dialog stays open');

    await page.keyboard.press('Escape');
    await dialog.waitFor({ state: 'detached' });
    await page.waitForFunction(() => document.activeElement.innerText?.startsWith('Return'));

    await opener.click();
    await dialog.getByRole('button', { name: 'Return allocation' }).click();
    await page.getByRole('status').filter({ hasText: '198.51.100.0/28 returned' }).waitFor();
    await page.waitForFunction(() => document.activeElement.id === 'main');
    await page.getByRole('button', { name: 'Dismiss' }).click();
    assert.equal(await page.getByText('198.51.100.0/28 returned').count(), 0);
    await done();
  },

  async 'components: axe in light and dark, wide and narrow'() {
    for (const theme of ['light', 'dark']) {
      for (const mobile of [false, true]) {
        stub.reset();
        const { page, done } = await open({ token: 'token-1', theme, mobile });
        await page.goto(`${tool}/lir/gallery`);
        await page.getByText('Requests (731)').waitFor();
        await page.getByText('Loading pools').waitFor();
        await axe(page, `gallery ${theme} ${mobile ? 'narrow' : 'wide'}`);
        assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'no sideways scroll');
        assert.ok(!(await page.content()).includes('PLANTED'), 'no API key on screen');
        const table = page.getByRole('table', { name: 'Allocations (2)' });
        assert.equal(await table.getByRole('columnheader').count(), 3);
        assert.equal(await table.getByRole('rowheader').count(), 2);
        const row = await table.getByRole('row').nth(1).evaluate((e) => getComputedStyle(e).display);
        assert.equal(row, mobile ? 'block' : 'table-row');
        if (SHOTS) await page.screenshot({ path: `${SHOTS}/${theme}-${mobile ? 'narrow' : 'wide'}.png`, fullPage: true });
        await done();
      }
    }
  },

  async 'embedded: signed in, no tokens, title and breadcrumbs'() {
    state.me = 'me_console';
    // A finch token on the same origin must stay unread and unsent.
    const { page, done } = await open({ token: 'token-1', frameTheme: 'dark' });
    await page.goto(`${stub.console}/pools`);
    const app = page.frameLocator('iframe');
    await app.locator('h1').waitFor();
    assert.ok(state.log.length > 0 && state.log.every((r) => r.embedded && !r.auth));
    const frame = page.frames()[1];
    assert.deepEqual(await storage(frame), { 'dcim.token': 'token-1' });
    assert.equal(await app.locator('header').count(), 0);
    const got = await page.evaluate(() => window.got);
    assert.ok(got.some((m) => m.type === 'SetTitle' && m.title === 'Pools'));
    assert.ok(got.some((m) => m.type === 'SetBreadcrumbs' && m.items[0][0] === 'Pools'));
    assert.equal(await page.evaluate(() => document.activeElement.tagName), 'BODY');
    await axe(frame, 'embedded');
    await done();
  },

  async 'embedded: six 401s, one console refresh, CSRF on writes'() {
    state.me = 'me_console';
    const { page, done } = await open({ allow: is401 });
    await page.goto(`${stub.console}/gallery`);
    const app = page.frameLocator('iframe');
    await app.getByText('Requests (731)').waitFor();
    Object.assign(state, { gate: false, delay: 60, log: [] });
    await app.getByRole('button', { name: 'Load six' }).click();
    await app.getByText('6 of 6 loaded').waitFor();
    const asked = await page.evaluate(() => window.got.filter((m) => m.type === 'RequestSessionRefresh').length);
    assert.equal(asked, 1);
    await app.getByRole('button', { name: 'Submit', exact: true }).click();
    await app.getByText('submitted cancelled').waitFor();
    const written = state.log.find((r) => r.method === 'POST');
    assert.equal(written.csrf, '1');
    assert.ok(state.log.filter((r) => r.method === 'GET').every((r) => !r.csrf));
    assert.deepEqual(await storage(page.frames()[1]), {});
    await done();
  },

  async 'embedded: session ended, then signed in again'() {
    Object.assign(state, { me: 'me_console', gate: false, consoleRefresh: 'refused' });
    const { page, done } = await open({ token: 'token-1', allow: is401 });
    await page.goto(`${stub.console}/requests`);
    const app = page.frameLocator('iframe');
    await heading(app, 'Your session has ended');
    await axe(page.frames()[1], 'session ended');
    assert.ok(state.log.every((r) => r.embedded && !r.auth), 'no standalone credentials');
    assert.ok(page.frames()[1].url().startsWith(`${tool}/t/lir/`), 'no redirect');
    state.gate = true;
    await app.getByRole('button', { name: 'Try again' }).click();
    await app.locator('nav').first().waitFor();
    await done();
  },

  async 'embedded: what was typed outlives the session'() {
    state.me = 'me_console';
    const { page, done } = await open({ allow: [...is401, 'status of 404'] });
    await page.goto(`${stub.console}/request`);
    const app = page.frameLocator('iframe');
    const reason = app.getByLabel('Why you need it');
    await reason.waitFor();
    // Focus in the frame asks who the user is. The session must not end before
    // the answer, or the app says so before the click below.
    const asked = page.waitForResponse((r) => new URL(r.url()).pathname.endsWith('/auth/me'));
    await reason.focus();
    await asked;
    await app.getByLabel('Organization').selectOption({ index: 0 });
    await reason.fill('Half a page of reasons');
    Object.assign(state, { gate: false, consoleRefresh: 'refused' });
    await app.locator('nav').getByText('My requests').click();
    await heading(app, 'Your session has ended');
    state.gate = true;
    await app.getByRole('button', { name: 'Try again' }).click();
    await app.locator('nav').getByText('Request space').click();
    assert.equal(await reason.inputValue(), 'Half a page of reasons');
    const stored = await page.frames()[1].evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }]));
    assert.ok(!stored.includes('Half a page'), 'memory only');
    await done();
  },

  async 'embedded: console does not answer a refresh'() {
    Object.assign(state, { me: 'me_console', gate: false, consoleRefresh: 'silent' });
    const { page, done } = await open({ allow: is401 });
    await page.goto(`${stub.console}/requests`);
    await heading(page.frameLocator('iframe'), 'Your session has ended');
    await done();
  },

  async 'embedded: handshake fails, then works'() {
    for (const cause of [{ init: false }, { context: false }]) {
      stub.reset({ me: 'me_console', ...cause });
      const { page, done } = await open({ token: 'token-1', allow: is401 });
      await page.goto(`${stub.console}/requests`);
      const app = page.frameLocator('iframe');
      await heading(app, 'No connection to the console');
      assert.equal(state.log.length, 0, 'no API call');
      Object.assign(state, { init: true, context: true });
      await app.getByRole('button', { name: 'Try again' }).click();
      await app.locator('nav').first().waitFor();
      await done();
    }
  },

  async 'embedded: server does not see a console session'() {
    state.me = 'me_local';
    const { page, done } = await open();
    await page.goto(`${stub.console}/requests`);
    await heading(page.frameLocator('iframe'), 'Not a console session');
    await done();
  },

  async 'embedded: opened without the console'() {
    const { page, done } = await open({ token: 'token-1' });
    await page.goto(`${tool}/t/lir/requests`);
    await heading(page, 'Open LIR from the console');
    await axe(page, 'not framed');
    assert.equal(state.log.length, 0);
    await done();
  },
};

await run({ ...checks, ...flows(['standalone', 'embedded']) });
