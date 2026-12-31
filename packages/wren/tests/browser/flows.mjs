// Every task a user can do, in both modes. They run against the in-memory API
// (checks.mjs) and against the real services (real.mjs).
import assert from 'node:assert/strict';
import { SHOTS, axe, heading, open, state, stub, tool } from './harness.mjs';
import { ALLOC, FABRIC, NET, POOL, REQ, ORG, UNKNOWN, memory, sensor } from './world.mjs';

/** The in-memory API; the user comes from the token or from the console. */
export const inMemory = {
  token: (user) => `tok-${user}`,
  async reset(options) {
    const call = memory(options);
    return ({ embedded, user, method, path, headers, text }) => {
      const name = embedded ? user : headers.authorization?.replace('Bearer tok-', '');
      if (embedded && method !== 'GET' && headers['x-dcim-csrf'] !== '1') return [403, { detail: 'missing X-DCIM-CSRF header' }];
      const [status, body] = call(name, method, new URL(path, 'http://x'), text ? JSON.parse(text) : null);
      if (path === '/api/v1/auth/me' && embedded) body.auth_mode = 'console';
      return [status, body];
    };
  },
};

export function flows(modes, services = inMemory) {
  const checks = {};
  const flow = (name, check) => {
    for (const mode of modes) {
      checks[`${mode} flow: ${name}`] = async () => check(await setup(mode));
    }
  };

  async function setup(mode, options) {
    const embedded = mode === 'embedded';
    const start = async (seed) => (state.backend = await services.reset(seed));
    await start(options);
    /** Opens a screen as a user. */
    const as = async (user, path, more = {}) => {
      state.user = user;
      const opened = await open({ ...more, token: embedded ? undefined : await services.token(user), frameTheme: more.theme });
      const { page } = opened;
      await page.goto(embedded ? stub.console + path : `${tool}/lir${path}`);
      const frame = embedded ? await (await page.waitForSelector('iframe')).contentFrame() : page.mainFrame();
      await frame.locator('h1').first().waitFor();
      return { ...opened, ui: frame };
    };
    /** A call that does not come from the page. */
    const send = async (user, method, path, body) => fetch(tool + path, {
      method, body: body && JSON.stringify(body),
      headers: { authorization: `Bearer ${await services.token(user)}`, 'content-type': 'application/json' },
    });
    /** A change by someone else, behind the page's back. */
    const other = async (user, method, path, body) => {
      const r = await send(user, method, path, body);
      assert.ok(r.ok, `${method} ${path}: ${r.status}`);
      return r.status === 204 ? null : r.json();
    };
    return { mode, embedded, as, send, other, start };
  }

  const writes = (path = '') => state.log.filter((r) => r.method !== 'GET' && !r.path.includes('/auth/') && r.path.includes(path));
  const said = (ui, text) => ui.getByRole('status').filter({ hasText: text }).waitFor();
  const problem = (ui, text) => ui.getByRole('alert').filter({ hasText: text }).waitFor();
  const row = (ui, name) => ui.getByRole('row').filter({ has: ui.getByRole('rowheader').filter({ hasText: name }) });
  const button = (scope, name) => scope.getByRole('button', { name, exact: true });
  const focus = (ui, test, arg) => ui.waitForFunction(test, arg, { timeout: 3000 });
  const shot = (ui, name) => SHOTS && ui === ui.page().mainFrame() && ui.page().screenshot({ path: `${SHOTS}/${name}.png` });
  const onMain = (ui) => focus(ui, () => document.activeElement.id === 'main');
  const detail = (ui, name) => ui.getByRole('region', { name });
  const nav = (ui) => ui.locator('nav li');
  const option = (ui, text) => ui.locator('option', { hasText: text }).first().waitFor({ state: 'attached' });

  /** Waits until a screen shows all its data, names and choices included. */
  async function settled(ui, path) {
    await ({
      '/request': async () => (await option(ui, '192d Airlift Wing'), await option(ui, 'No preference')),
      '/requests': () => row(ui, '/27').first().getByText('192d Airlift Wing').waitFor(),
      '/allocations': () => row(ui, '198.51.100.0/27').getByText('192d Airlift Wing').waitFor(),
      '/approvals': async () => {
        await ui.locator('#request', { hasText: '192d Airlift Wing' }).waitFor();
        await option(ui, 'Enterprise');
      },
      '/pools': () => row(ui, 'Enterprise').waitFor(),
      '/unassigned': () => row(ui, '198.51.100.0/27').getByText('192d Airlift Wing').waitFor(),
    }[path] ?? (async () => (await row(ui, '203.0.113.0/24').waitFor(), await option(ui, 'Campus'))))();
    const approvals = nav(ui).filter({ hasText: 'Approvals' });
    // Folded away on narrow screens.
    if (await approvals.count()) await approvals.getByText('4 waiting').waitFor({ state: 'attached' });
    // No list is still being loaded, and none failed.
    await ui.waitForFunction(() => !document.querySelector('main [aria-disabled=true], main .animate-pulse'));
    assert.equal(await ui.locator('main [role=alert] p').count(), 0, `${path} shows an error`);
  }

  /** The number of times the screens asked how many requests wait. */
  const counted = () => state.log.filter((r) => r.path.endsWith('/lir/requests?status=pending_approval&limit=1')).length;

  const pause = (ms) => new Promise((ok) => setTimeout(ok, ms));

  /** Waits for something the server saw. */
  async function until(test) {
    for (let i = 0; i < 300 && !test(); i++) await pause(10);
    assert.ok(test(), String(test));
  }

  /** Clicks twice while the write is held back, then lets it go. */
  async function twice(target) {
    let release;
    state.hold = new Promise((ok) => (release = ok));
    const before = writes().length;
    await target.click();
    await target.click({ force: true, timeout: 1000 }).catch(() => {});
    await target.press('Enter', { timeout: 1000 }).catch(() => {});
    // Embedded, a question who is signed in goes first.
    await until(() => writes().length > before);
    await pause(150);
    assert.equal(writes().length, before + 1, 'sent once');
    state.hold = null;
    release();
  }

  flow('request space', async ({ as }) => {
    const { ui, done } = await as('tenant', '/request', { allow: ['status of 503', 'status of 413'] });
    await heading(ui, 'Request space');
    const field = (name) => ui.getByLabel(name, { exact: false });
    await ui.getByLabel('Organization').selectOption('');
    assert.equal(await field('IP version').inputValue(), '4');
    assert.equal(await field('Prefix length').inputValue(), '28');
    await ui.getByText('IPv4, 16 addresses').waitFor();
    // Enabled pools of the version, whatever their sizes.
    const pools = () => field('Preferred pool').locator('option').allInnerTexts();
    await field('Preferred pool').locator('option', { hasText: 'Enterprise' }).waitFor({ state: 'attached' });
    assert.deepEqual(await pools(), ['No preference, the registry picks', 'Enterprise (/24 to /29)', 'Point to point (/30 to /31)']);

    await button(ui, 'Send request').click();
    const summary = ui.getByRole('group', { name: 'Problems in this form' });
    await summary.waitFor();
    assert.equal(await summary.getByRole('button').count(), 2);
    assert.equal(writes().length, 0);
    await axe(ui, 'request errors');
    await shot(ui, 'request-errors');

    await field('Organization').selectOption({ label: '192d Airlift Wing' });
    await field('Preferred pool').selectOption({ label: 'Enterprise (/24 to /29)' });
    await field('IP version').selectOption('6');
    assert.equal(await field('Preferred pool').inputValue(), '', 'the version clears the pool');
    await field('Prefix length').fill('129');
    await field('Why you need it').fill('  Guest network trial  ');
    await button(ui, 'Send request').click();
    await ui.getByText('Enter a whole number from 0 to 128 for IPv6').first().waitFor();
    await field('IP version').selectOption('4');
    await field('Prefix length').fill('27');
    await field('Purpose').fill('data');
    await ui.getByText('IPv4, 32 addresses').waitFor();

    // A failure keeps every field.
    state.overrides['POST /api/v1/lir/requests'] = [503, { detail: 'try again soon' }];
    await button(ui, 'Send request').click();
    await problem(ui, 'try again soon');
    assert.equal(await field('Why you need it').inputValue(), '  Guest network trial  ');
    // A proxy may refuse more than 1 MiB with a page of its own.
    state.overrides['POST /api/v1/lir/requests'] = [413, '<html><title>413 Request Entity Too Large</title></html>'];
    await button(ui, 'Send request').click();
    await problem(ui, 'the limit is 1 MiB');
    state.overrides = {};

    await twice(button(ui, 'Send request'));
    await said(ui, 'Request sent');
    assert.deepEqual(
      await Promise.all(['Organization', 'Prefix length', 'Purpose', 'Why you need it'].map((n) => field(n).inputValue())),
      [ORG.wing, '27', '', ''],
      'keeps the size for the next one',
    );
    // What is typed survives a look at another screen.
    await field('Why you need it').fill('Half a thought');
    await nav(ui).getByText('My requests').click();
    await heading(ui, 'My requests');
    await ui.getByText('Guest network trial').waitFor();
    await row(ui, '/27').first().waitFor();
    await nav(ui).getByText('Request space').click();
    assert.equal(await field('Why you need it').inputValue(), 'Half a thought');
    await done();
  });

  flow('only permitted organizations can be chosen', async ({ as }) => {
    for (const [user, names] of [
      ['tenant', ['192d Airlift Wing']],
      ['operator', ['192d Airlift Wing', 'Harbor Logistics Group', 'Range Operations Center']],
    ]) {
      const { ui, done } = await as(user, '/request');
      await option(ui, '192d Airlift Wing');
      assert.deepEqual(await ui.getByLabel('Organization').locator('option').allInnerTexts(), ['Choose an organization', ...names]);
      await done();
    }
  });

  flow('request for an organization that is no longer permitted is refused', async ({ as, other }) => {
    // The form was loaded before the user lost this organization.
    state.overrides['GET /api/v1/organizations'] = [200, await other('operator', 'GET', '/api/v1/organizations?page_size=500')];
    const { ui, done } = await as('tenant', '/request', { allow: ['status of 403'] });
    await option(ui, 'Harbor Logistics Group');
    state.overrides = {};
    await ui.getByLabel('Organization').selectOption({ label: 'Harbor Logistics Group' });
    await ui.getByLabel('Why you need it').fill('Not ours');
    await button(ui, 'Send request').click();
    await problem(ui, 'outside your');
    assert.equal(await ui.getByLabel('Why you need it').inputValue(), 'Not ours');
    await done();
  });

  flow('no organization to request space for', async ({ as }) => {
    const limited = await as('nowhere', '/request');
    await heading(limited.ui, 'Request space');
    await limited.ui.getByText('Your account is not assigned to an organization.').waitFor();
    await limited.ui.getByText('Ask an administrator to assign you to one').waitFor();
    assert.equal(await limited.ui.locator('main form').count(), 0);
    await axe(limited.ui, 'no organization');
    await shot(limited.ui, 'request-no-organization');
    await limited.done();

    // Nobody has one yet: that is not a matter of this account.
    state.overrides['GET /api/v1/organizations'] = [200, { items: [], total: 0, limit: 500, offset: 0 }];
    const { ui, done } = await as('operator', '/request');
    await ui.getByText('No organizations yet.').waitFor();
    assert.equal(await ui.getByText('not assigned').count(), 0);
    await done();
  });

  flow('an organization without a known name shows the start of its id', async ({ as }) => {
    state.overrides['GET /api/v1/organizations'] = [200, { items: [], total: 0, limit: 500, offset: 0 }];
    const { ui, done } = await as('tenant', '/requests');
    await row(ui, '/27').first().getByText(`${ORG.wing.slice(0, 8)}…`).waitFor();
    await nav(ui).getByText('Allocations').click();
    await row(ui, '198.51.100.0/27').getByText(`${ORG.wing.slice(0, 8)}…`).waitFor();
    await done();
  });

  flow('my requests and cancel', async ({ as, other }) => {
    const { ui, done } = await as('tenant', '/requests', { allow: ['status of 409'] });
    await heading(ui, 'My requests');
    await row(ui, '/27').first().waitFor();
    // Only their own organization's.
    assert.equal(await ui.getByText('Harbor Logistics Group').count(), 0);
    await ui.getByText('Use the existing training network').waitFor();
    assert.equal(await ui.getByRole('button', { name: /^Cancel/ }).count(), 2, 'pending rows only');

    const open27 = button(ui, 'Cancel request for /27');
    await open27.click();
    const dialog = ui.getByRole('dialog', { name: /Cancel this request/ });
    await dialog.waitFor();
    await axe(ui, 'cancel dialog');
    await button(dialog, 'Keep request').click();
    await focus(ui, () => document.activeElement.innerText.startsWith('Cancel'));

    await open27.click();
    await dialog.getByLabel('Notes').fill('Found space');
    await twice(button(dialog, 'Cancel request'));
    await said(ui, 'Request for /27 cancelled');
    await dialog.waitFor({ state: 'detached' });
    await onMain(ui);
    await row(ui, '/27').first().getByText('Cancelled').waitFor();

    // Decided by someone else in the meantime.
    await button(ui, 'Cancel request for /64').click();
    await other('operator', 'POST', `/api/v1/lir/requests/${REQ.v6}/reject`, { reason: 'Later' });
    await button(dialog, 'Cancel request').click();
    await problem(ui, 'cannot cancel');
    await row(ui, '/64').first().getByText('Rejected').waitFor({ state: 'attached' });
    assert.ok(await dialog.isVisible(), 'the reason stays on screen');
    await button(dialog, 'Keep request').click();
    await onMain(ui);
    await done();
  });

  flow('allocations of a tenant', async ({ as }) => {
    const { ui, done } = await as('tenant', '/allocations');
    await ui.getByRole('table', { name: 'Allocations (3)' }).waitFor();
    // No retry or confirm without the capability, the error is still shown.
    assert.equal(await ui.getByRole('button', { name: /Retry|Confirm/ }).count(), 0);
    assert.equal(await ui.getByText('without a scope limit').count(), 0, 'nothing to explain');
    assert.equal(await nav(ui).filter({ hasText: 'Approvals' }).count(), 0);
    await row(ui, '198.51.100.32/28').getByText('check ARIN before retrying').waitFor();
    await button(ui, 'Request return 198.51.100.0/27').click();
    const dialog = ui.getByRole('dialog', { name: /Give this block back/ });
    await button(dialog, 'Request return').click();
    await dialog.getByText('Say why the block is no longer needed').first().waitFor();
    await dialog.getByText('Delete its subnets and child supernets, and stop using its addresses first.').waitFor();
    assert.equal(writes().length, 0);
    await axe(ui, 'return dialog');
    await dialog.getByLabel('Reason').fill('Moved to building 9');
    await twice(button(dialog, 'Request return'));
    await said(ui, 'Return of 198.51.100.0/27 requested');
    await onMain(ui);
    await row(ui, '198.51.100.0/27').getByText('Moved to building 9').waitFor();
    assert.equal(await button(ui, 'Request return 198.51.100.0/27').count(), 0);
    await done();
  });

  flow('confirm a return', async ({ as, other }) => {
    const { ui, done } = await as('operator', '/allocations', { allow: ['status of 409'] });
    const dialog = ui.getByRole('dialog', { name: /Confirm the return/ });
    await button(ui, 'Confirm return 198.51.100.176/28').click();
    await dialog.getByText('unfinished and is not sent again after the return').waitFor();
    await button(dialog, 'Not yet').click();
    await button(ui, 'Confirm return 198.51.100.64/26').click();
    await dialog.getByText('Harbor Logistics Group loses this block').waitFor();
    await dialog.getByText('The pier office has closed').waitFor();
    await dialog.getByText('ARIN is then asked to remove NET-198-51-100-64-1').waitFor();
    await axe(ui, 'confirm return');
    await shot(ui, 'dialog-confirm-return');
    await twice(button(dialog, 'Confirm return'));
    await said(ui, '198.51.100.64/26 returned');
    await row(ui, '198.51.100.64/26').getByText(/^\W*Returned$/).waitFor();

    await button(ui, 'Confirm return 198.51.100.176/28').click();
    await other('operator', 'POST', `/api/v1/lir/allocations/${ALLOC.returning2}/return-confirm`);
    await button(dialog, 'Confirm return').click();
    await problem(ui, "must be 'return_requested'");
    await row(ui, '198.51.100.176/28').getByText(/^\W*Returned$/).waitFor({ state: 'attached' });
    await done();
  });

  flow('a return is refused while the block is in use', async ({ as, send, other, start }) => {
    await start({ inUse: true });
    const block = `/api/v1/ipam/supernets/${NET.returning}`;
    const { ui, done } = await as('operator', '/allocations', { allow: ['status of 409'] });
    const dialog = ui.getByRole('dialog', { name: /Confirm the return/ });
    const returning = row(ui, '198.51.100.64/26');
    await button(ui, 'Confirm return 198.51.100.64/26').click();
    await button(dialog, 'Confirm return').click();
    await problem(dialog, 'the block is still in use; delete its subnets and child supernets, then confirm the return again');
    await axe(ui, 'return refused');
    await shot(ui, 'dialog-return-refused');
    await button(dialog, 'Not yet').click();
    await dialog.waitFor({ state: 'detached' });
    await returning.getByText('Return requested').waitFor();
    assert.equal((await send('operator', 'GET', block)).status, 200);

    // Cleared, it can be confirmed, and its range is free for someone else.
    await other('operator', 'DELETE', `/api/v1/ipam/supernets/${NET.child}`);
    await button(ui, 'Confirm return 198.51.100.64/26').click();
    await button(dialog, 'Confirm return').click();
    await said(ui, '198.51.100.64/26 returned');
    await returning.getByText(/^\W*Returned$/).waitFor();
    assert.equal((await send('operator', 'GET', block)).status, 404);
    const next = await other('tenant', 'POST', '/api/v1/lir/requests', { organization_id: ORG.wing, pool_id: POOL.enterprise, ip_family: 4, prefix_length: 26, justification: 'Hangar' });
    const { allocation } = await other('operator', 'POST', `/api/v1/lir/requests/${next.id}/approve`, {});
    assert.equal(allocation.prefix, '198.51.100.64/26');
    await done();
  });

  flow('ARIN retry asks first', async ({ as }) => {
    const { ui, done } = await as('operator', '/allocations', { allow: ['status of 503'] });
    const failed = row(ui, '198.51.100.32/28');
    await failed.getByText(UNKNOWN).waitFor();
    await failed.getByText('No automatic tries left').waitFor();
    // Not for a returned block that ARIN never registered.
    await row(ui, '198.51.100.224/28').getByText('it is not submitted again').waitFor();
    assert.equal(await ui.getByRole('button', { name: /^Retry ARIN/ }).count(), 2, 'failed rows only');
    await button(failed, 'Retry ARIN 198.51.100.32/28').click();
    const dialog = ui.getByRole('dialog', { name: /Try ARIN again/ });
    await dialog.getByText('a retry can register it a second time').waitFor();
    await dialog.getByText(UNKNOWN).waitFor();
    await focus(ui, () => document.activeElement.innerText === 'Do not retry');
    await axe(ui, 'retry dialog');
    await shot(ui, 'dialog-retry-arin');
    await ui.page().keyboard.press('Escape');
    await dialog.waitFor({ state: 'detached' });
    assert.equal(writes().length, 0);

    await button(failed, 'Retry ARIN 198.51.100.32/28').click();
    const path = `POST /api/v1/lir/allocations/${ALLOC.unknown}/arin/retry`;
    state.overrides[path] = [503, { detail: 'not now' }];
    await button(dialog, 'Retry ARIN').click();
    await problem(ui, 'not now');
    state.overrides = {};
    await twice(button(dialog, 'Retry ARIN'));
    await said(ui, 'ARIN retry for 198.51.100.32/28 queued');
    assert.equal(await button(failed, 'Retry ARIN 198.51.100.32/28').count(), 0);

    // With a handle, a retry asks for the removal again.
    await button(ui, 'Retry ARIN 198.51.100.160/28').click();
    await dialog.getByText('asked again to remove NET-198-51-100-160-1').waitFor();
    assert.equal(await dialog.getByText('second time').count(), 0);
    await button(dialog, 'Retry ARIN').click();
    await said(ui, 'ARIN retry for 198.51.100.160/28 queued');
    await done();
  });

  flow('ARIN retry refused: the new state, and a new decision', async ({ as, other }) => {
    const { ui, page, done } = await as('operator', '/allocations', { allow: ['status of 409', 'status of 503', 'ERR_'] });
    const name = 'Retry ARIN 198.51.100.32/28';
    const one = `/api/v1/lir/allocations/${ALLOC.unknown}`;
    const retries = () => writes(`${ALLOC.unknown}/arin/retry`).length;
    await button(ui, name).click();
    const dialog = ui.getByRole('dialog');
    await dialog.getByText('a retry can register it a second time').waitFor();
    await button(dialog, 'Retry ARIN').waitFor();

    // The state changes while the server handles the retry.
    const before = await other('operator', 'GET', one);
    state.overrides[`POST ${one}/arin/retry`] = () => {
      state.overrides[`GET ${one}`] = [200, { ...before, arin_last_error: 'arin http 400: net already exists' }];
      return [409, { detail: 'allocation changed while the retry was being queued; reload it and read arin_last_error before retrying' }];
    };
    await button(dialog, 'Retry ARIN').click();
    await problem(dialog, 'allocation changed while the retry was being queued');
    await dialog.getByText('net already exists').waitFor();
    await dialog.getByText('choose Retry ARIN in the list').waitFor();
    assert.equal(await dialog.getByText(UNKNOWN).count(), 0, 'the old error is gone');
    assert.equal(await button(dialog, 'Retry ARIN').count(), 0, 'no second retry from here');
    await focus(ui, () => document.activeElement.innerText === 'Close');
    await axe(ui, 'retry refused');
    await shot(ui, 'dialog-retry-refused');
    await page.keyboard.press('Enter');
    await dialog.waitFor({ state: 'detached' });
    assert.equal(retries(), 1);

    // A new decision starts from the new state. If it cannot be read, there is
    // nothing to decide on.
    state.overrides[`GET ${one}`] = [503, { detail: 'not now' }];
    await button(ui, name).click();
    await dialog.getByText('The current state could not be read').waitFor();
    assert.equal(await button(dialog, 'Retry ARIN').count(), 0);
    state.overrides = {};
    await button(dialog, 'Try again').click();
    await button(dialog, 'Retry ARIN').waitFor();

    // Someone else retries first.
    await other('operator', 'POST', `${one}/arin/retry`);
    await button(dialog, 'Retry ARIN').click();
    await problem(dialog, 'no retry was sent');
    await dialog.getByText('Current state').waitFor();
    assert.equal(await dialog.getByText('choose Retry ARIN').count(), 0);
    await button(dialog, 'Close').click();
    await dialog.waitFor({ state: 'detached' });
    await button(ui, name).waitFor({ state: 'detached' });
    assert.equal(retries(), 2, 'one from the dialog, one by someone else');
    await done();
  });

  flow('ARIN retry is not sent for a state the user has not seen', async ({ as, other }) => {
    const { ui, done } = await as('operator', '/allocations');
    const name = 'Retry ARIN 198.51.100.32/28';
    const one = `/api/v1/lir/allocations/${ALLOC.unknown}`;
    const dialog = ui.getByRole('dialog');
    const before = await other('operator', 'GET', one);
    // The worker tried again while the user was looking at ARIN's records.
    // Each of these alone must stop the retry.
    for (const change of [
      { arin_last_error: 'arin http 400: net already exists' },
      { arin_attempts: 4 },
      { arin_last_attempt_at: '2026-12-26T18:00:00Z' },
      { arin_net_handle: 'NET-198-51-100-32-1' },
      { status: 'return_requested' },
      { arin_status: 'pending' },
    ]) {
      const what = JSON.stringify(change);
      state.overrides = {};
      await button(ui, name).click();
      await button(dialog, 'Retry ARIN').waitFor();
      state.overrides[`GET ${one}`] = [200, { ...before, ...change }];
      await button(dialog, 'Retry ARIN').click();
      await problem(dialog, 'no retry was sent');
      await dialog.getByText('Current state').waitFor();
      if (change.arin_last_error) {
        await dialog.getByText('net already exists').waitFor();
        await axe(ui, 'retry on a changed block');
        await shot(ui, 'dialog-retry-changed');
      }
      assert.equal(await button(dialog, 'Retry ARIN').count(), 0, what);
      await focus(ui, () => document.activeElement.innerText === 'Close');
      await button(dialog, 'Close').click();
      await dialog.waitFor({ state: 'detached' });
      assert.equal(writes().length, 0, what);
    }
    await done();
  });

  flow('ARIN retry answered with a 500: the state is read again', async ({ as, other }) => {
    const { ui, done } = await as('operator', '/allocations', { allow: ['status of 500'] });
    const one = `/api/v1/lir/allocations/${ALLOC.unknown}`;
    const before = await other('operator', 'GET', one);
    const dialog = ui.getByRole('dialog');
    state.overrides[`POST ${one}/arin/retry`] = () => {
      state.overrides[`GET ${one}`] = [200, { ...before, arin_status: 'pending', arin_attempts: 0, arin_last_error: null }];
      return [500, { detail: 'internal error' }];
    };
    await button(ui, 'Retry ARIN 198.51.100.32/28').click();
    await button(dialog, 'Retry ARIN').click();
    await problem(dialog, 'internal error');
    await dialog.getByRole('heading', { name: /The retry may not have arrived/ }).waitFor();
    await dialog.getByText('Queued').waitFor();
    assert.equal(await dialog.getByText(UNKNOWN).count(), 0, 'the old state is gone');
    assert.equal(await button(dialog, 'Retry ARIN').count(), 0);
    await button(dialog, 'Close').click();
    assert.equal(writes().length, 1);
    await done();
  });

  flow('approve', async ({ as, other }) => {
    const { ui, done } = await as('operator', '/', { allow: ['status of 409'] });
    await heading(ui, 'Approvals');
    await nav(ui).filter({ hasText: 'Approvals' }).getByText('4 waiting').waitFor();
    assert.equal(counted(), 0, 'the list has the number');
    // The newest is open. Its organization named no pool, so one must be chosen.
    await detail(ui, /27 for 192d Airlift Wing/).waitFor();
    const pool = ui.getByLabel('Take the block from');
    await pool.locator('option', { hasText: 'Enterprise' }).waitFor({ state: 'attached' });
    assert.deepEqual(await pool.locator('option').allInnerTexts(), ['Choose a pool', 'Enterprise (/24 to /29)']);
    await button(ui, 'Approve').click();
    await ui.getByText('Choose a pool to take the block from').first().waitFor();
    assert.equal(writes().length, 0);
    await axe(ui, 'approve errors');

    // Notes on one request do not show up on another, and are kept.
    await ui.getByLabel('Notes').fill('Desk opens Monday');
    await ui.getByRole('button', { name: /Harbor Logistics Group/ }).click();
    await focus(ui, () => document.activeElement.id === 'request' && document.activeElement.innerText.includes('/31'));
    assert.equal(await ui.getByLabel('Notes').inputValue(), '');
    await ui.getByText('The preferred pool, Point to point').waitFor({ state: 'attached' });
    await ui.getByRole('button', { name: /27.*192d Airlift Wing/s }).click();
    assert.equal(await ui.getByLabel('Notes').inputValue(), 'Desk opens Monday');

    await pool.selectOption({ label: 'Enterprise (/24 to /29)' });
    await twice(button(ui, 'Approve'));
    // The lowest free /27 after the blocks already given out.
    await said(ui, 'Approved. 192d Airlift Wing gets 198.51.100.192/27.');
    await focus(ui, () => document.activeElement.id === 'request' && document.activeElement.innerText.includes('/31'));
    await nav(ui).filter({ hasText: 'Approvals' }).getByText('3 waiting').waitFor();

    // Someone else was faster.
    await other('operator', 'POST', `/api/v1/lir/requests/${REQ.links}/approve`, {});
    await button(ui, 'Approve').click();
    await nav(ui).filter({ hasText: 'Approvals' }).getByText('2 waiting').waitFor();
    await ui.getByText('/31 for Harbor Logistics Group is no longer on this page').waitFor();
    await problem(ui, 'cannot approve');
    await focus(ui, () => document.activeElement.id === 'request');
    await axe(ui, 'someone was faster');
    await shot(ui, 'approvals-conflict');
    await ui.getByRole('button', { name: /^Dismiss message about/ }).click();
    assert.equal(await ui.getByText('cannot approve').count(), 0);
    assert.equal(await ui.getByRole('button', { name: /Harbor Logistics Group/ }).count(), 0);
    await done();
  });

  flow('approve several at once', async ({ as }) => {
    const { ui, done } = await as('operator', '/approvals');
    let release;
    state.hold = new Promise((ok) => (release = ok));
    await ui.getByRole('button', { name: /Harbor Logistics Group/ }).click();
    await button(ui, 'Approve').click();
    await ui.getByRole('button', { name: /Harbor Logistics Group/ }).getByText('Approving').waitFor();
    // The next one can be worked on, and is sent after the first.
    await ui.getByRole('button', { name: /Range Operations Center/ }).click();
    await button(ui, 'Approve').click();
    await ui.getByRole('button', { name: /Range Operations Center/ }).getByText('Approving').waitFor();
    assert.equal(writes('/approve').length, 1);
    // A third one stays open and untouched while they finish.
    await ui.getByRole('button', { name: /27.*192d Airlift Wing/s }).click();
    await ui.getByLabel('Notes').fill('Still reading');
    state.hold = null;
    release();
    await ui.getByText('Waiting (2)').waitFor();
    assert.equal(writes('/approve').length, 2);
    assert.equal(await ui.getByLabel('Notes').inputValue(), 'Still reading');
    assert.equal(await ui.evaluate(() => document.activeElement.id), 'approve-notes', 'focus stays');
    await done();
  });

  flow('approval refused by the server', async ({ as, other }) => {
    // The only /30 of this pool is taken by two /31.
    for (let i = 0; i < 2; i++) {
      const r = await other('tenant', 'POST', '/api/v1/lir/requests', { organization_id: ORG.wing, pool_id: POOL.links, ip_family: 4, prefix_length: 31, justification: 'Link' });
      await other('operator', 'POST', `/api/v1/lir/requests/${r.id}/approve`, {});
    }
    state.log = [];
    const { ui, done } = await as('operator', '/approvals', { allow: ['status of 409'] });
    await ui.getByRole('button', { name: /Harbor Logistics Group/ }).click();
    await ui.getByLabel('Notes').fill('Pier link');
    await button(ui, 'Approve').click();
    await problem(ui, 'pool exhausted');
    assert.equal(await ui.getByLabel('Notes').inputValue(), 'Pier link');
    assert.ok(await button(ui, 'Approve').isEnabled());
    // Its failure stays with it.
    await ui.getByRole('button', { name: /27.*192d Airlift Wing/s }).click();
    assert.equal(await ui.getByText('pool exhausted').count(), 0);
    await done();
  });

  flow('reject', async ({ as }) => {
    const { ui, done } = await as('operator', '/approvals');
    await ui.getByRole('button', { name: /Range Operations Center/ }).click();
    await button(ui, 'Reject').click();
    const dialog = ui.getByRole('dialog', { name: /Reject this request/ });
    await dialog.getByText('This is final').waitFor();
    await button(dialog, 'Reject request').click();
    await dialog.getByText('Say why the request is rejected').first().waitFor();
    await axe(ui, 'reject dialog');
    await shot(ui, 'dialog-reject');
    await dialog.getByLabel('Reason').fill('Use the existing block');
    await twice(button(dialog, 'Reject request'));
    await said(ui, 'Request for /25 from Range Operations Center rejected');
    // It was the last in the list, so the one before it follows.
    await focus(ui, () => document.activeElement.id === 'request' && document.activeElement.innerText.includes('/64'));
    for (const length of ['/64', '/31', '/27']) {
      await detail(ui, new RegExp(`${length} for`)).waitFor();
      await button(ui, 'Reject').click();
      await dialog.getByLabel('Reason').fill('Not this year');
      await button(dialog, 'Reject request').click();
      await dialog.waitFor({ state: 'detached' });
    }
    await ui.getByText('Nothing to decide.').waitFor();
    await onMain(ui);
    assert.equal(await nav(ui).getByText('waiting').count(), 0);
    await done();
  });

  flow('nobody approves their own request', async ({ as, send, other, embedded }) => {
    const OWN = 'You made this request. Another person must approve it.';
    const made = await other('operator', 'POST', '/api/v1/lir/requests', { organization_id: ORG.wing, pool_id: POOL.enterprise, ip_family: 4, prefix_length: 28, justification: 'Cameras' });
    const approve = `/api/v1/lir/requests/${made.id}/approve`;
    const refused = await send('operator', 'POST', approve, {});
    assert.equal(refused.status, 403);
    assert.equal((await refused.json()).detail, 'you made this request; another person must approve it');
    state.log = [];

    const { ui, done } = await as('operator', '/approvals');
    const approvals = nav(ui).filter({ hasText: 'Approvals' });
    // Their own is the newest, so it is open. It counts as waiting.
    await detail(ui, /28 for 192d Airlift Wing/).getByText(OWN).waitFor();
    await approvals.getByText('5 waiting').waitFor();
    assert.equal(await button(ui, 'Approve').count(), 0);
    assert.equal(await ui.locator('main form').getByRole('textbox').count(), 0);
    assert.equal(await ui.getByLabel('Take the block from').count(), 0);
    assert.equal(await button(ui, 'Reject').count(), 1);
    await axe(ui, 'own request');
    await shot(ui, 'approvals-own');

    // Someone else's.
    await ui.getByRole('button', { name: /27.*192d Airlift Wing/s }).click();
    await detail(ui, /27 for 192d Airlift Wing/).waitFor();
    assert.equal(await button(ui, 'Approve').count(), 1);
    assert.equal(await ui.getByText(OWN).count(), 0);

    await ui.getByRole('button', { name: /28.*192d Airlift Wing/s }).click();
    await button(ui, 'Reject').click();
    const dialog = ui.getByRole('dialog', { name: /Reject this request/ });
    await dialog.getByLabel('Reason').fill('Sent by mistake');
    await button(dialog, 'Reject request').click();
    await said(ui, 'Request for /28 from 192d Airlift Wing rejected');
    await approvals.getByText('4 waiting').waitFor();
    assert.equal(writes('/approve').length, 0);
    await done();

    // Requester or user unknown: the button is there and the server decides.
    const again = await other('operator', 'POST', '/api/v1/lir/requests', { organization_id: ORG.wing, pool_id: POOL.enterprise, ip_family: 4, prefix_length: 28, justification: 'Cameras' });
    const { requester_user_id, ...anonymous } = again;
    const me = await other('operator', 'GET', '/api/v1/auth/me');
    const unknown = [{ 'GET /api/v1/lir/requests': [200, { items: [anonymous], total: 1, limit: 200, offset: 0 }] }];
    // The console always names the user.
    if (!embedded) unknown.push({ 'GET /api/v1/auth/me': [200, { ...me, user: null }] });
    for (const overrides of unknown) {
      state.overrides = overrides;
      const opened = await as('operator', '/approvals', { allow: ['status of 403'] });
      await detail(opened.ui, /28 for 192d Airlift Wing/).waitFor();
      assert.equal(await opened.ui.getByText(OWN).count(), 0);
      await button(opened.ui, 'Approve').click();
      await problem(opened.ui, /you made this request; another person must approve it/i);
      await opened.done();
    }
  });

  const only = (what) => `Only administrators without a scope limit can ${what}.`;

  flow('a limited administrator decides nothing', async ({ as }) => {
    const { ui, page, done } = await as('limited', '/');
    // Not on Approvals, and no number: nothing there waits for this user.
    await heading(ui, 'Request space');
    const field = (name) => ui.getByLabel(name, { exact: false });
    await ui.getByLabel('Organization').selectOption({ label: '192d Airlift Wing' });
    await field('Why you need it').fill('Cameras for the gate');
    await button(ui, 'Send request').click();
    await until(() => writes('/lir/requests').length === 1);

    await nav(ui).getByText('Approvals').click();
    await heading(ui, 'Approvals');
    await ui.getByText(only('approve or reject requests')).waitFor();
    // What they may read is all there, of their own organization.
    await ui.getByText('Waiting (3)').waitFor();
    await ui.getByRole('button', { name: /64.*192d Airlift Wing/s }).click();
    await detail(ui, /64 for 192d Airlift Wing/).getByText('Site IPv6').waitFor();
    assert.equal(await ui.getByRole('button', { name: /^(Approve|Reject)/ }).count(), 0);
    assert.equal(await ui.locator('main form').count(), 0);
    for (const width of [320, 1200]) {
      await page.setViewportSize({ width, height: 800 });
      await axe(ui, `approvals, limited, ${width}`);
      assert.ok(await ui.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `approvals at ${width}`);
    }
    await shot(ui, 'approvals-limited');

    await nav(ui).getByText('My requests').click();
    for (const length of ['/28', '/27', '/64']) {
      await button(ui, `Cancel request for ${length}`).click();
      await button(ui.getByRole('dialog', { name: /Cancel this request/ }), 'Cancel request').click();
      await said(ui, `Request for ${length} cancelled`);
    }
    await nav(ui).getByText('Approvals').click();
    await ui.getByText('No requests are waiting.').waitFor();

    await nav(ui).getByText('Allocations').click();
    await ui.getByText(only('confirm returns or retry ARIN')).waitFor();
    await row(ui, '198.51.100.32/28').getByText(UNKNOWN).waitFor();
    await button(ui, 'Request return 198.51.100.0/27').click();
    const dialog = ui.getByRole('dialog', { name: /Give this block back/ });
    await dialog.getByLabel('Reason').fill('Moved');
    await button(dialog, 'Request return').click();
    await said(ui, 'Return of 198.51.100.0/27 requested');
    await row(ui, '198.51.100.0/27').getByText('Moved').waitFor();
    assert.equal(await ui.getByRole('button', { name: /^(Retry|Confirm)/ }).count(), 0);
    for (const width of [320, 1200]) {
      await page.setViewportSize({ width, height: 800 });
      await axe(ui, `allocations, limited, ${width}`);
      assert.ok(await ui.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `allocations at ${width}`);
    }
    await shot(ui, 'allocations-limited');
    assert.equal(await nav(ui).getByText('waiting').count(), 0);
    assert.equal(counted(), 0, 'the number is not asked for');
    await done();
  });

  flow('each decision needs its own capability without a limit', async ({ as, other, embedded }) => {
    const me = await other('operator', 'GET', '/api/v1/auth/me');
    // [held without a limit, start page, notes on Approvals and Allocations]
    for (const [unlimited, start, onApprovals, onAllocations] of [
      ['lir:*:*', 'Approvals', null, null],
      ['lir:requests:approve', 'Approvals', 'reject requests', 'confirm returns or retry ARIN'],
      ['lir:requests:reject', 'Approvals', 'approve requests', 'confirm returns or retry ARIN'],
      ['lir:allocations:return-confirm', 'Request space', 'approve or reject requests', 'retry ARIN'],
      ['lir:allocations:arin-retry', 'Request space', 'approve or reject requests', 'confirm returns'],
    ]) {
      const may = (cap) => Number(unlimited === 'lir:*:*' || unlimited === cap);
      const notes = (ui) => ui.getByText('Only administrators without a scope limit').allInnerTexts();
      state.overrides['GET /api/v1/auth/me'] = [200, { ...me, unlimited_capabilities: [unlimited], auth_mode: embedded ? 'console' : 'local' }];
      const { ui, done } = await as('operator', '/');
      await heading(ui, start);
      await nav(ui).getByText('Approvals').click();
      await ui.getByText('Waiting (4)').waitFor();
      assert.equal(await button(ui, 'Approve').count(), may('lir:requests:approve'), unlimited);
      assert.equal(await button(ui, 'Reject').count(), may('lir:requests:reject'), unlimited);
      assert.deepEqual(await notes(ui), onApprovals ? [only(onApprovals)] : [], unlimited);
      const decides = start === 'Approvals';
      if (decides) await nav(ui).getByText('4 waiting').waitFor();
      else assert.equal(await nav(ui).getByText('waiting').count(), 0, unlimited);

      await nav(ui).getByText('Allocations').click();
      await row(ui, '198.51.100.64/26').waitFor();
      assert.equal(await ui.getByRole('button', { name: /^Confirm return/ }).count(), 2 * may('lir:allocations:return-confirm'), unlimited);
      assert.equal(await ui.getByRole('button', { name: /^Retry ARIN/ }).count(), 2 * may('lir:allocations:arin-retry'), unlimited);
      assert.deepEqual(await notes(ui), onAllocations ? [only(onAllocations)] : [], unlimited);
      await done();
    }
  });

  flow('the server refuses the decisions of a limited user', async ({ as, send, other, embedded }) => {
    // Their own organization's, another one's and an unknown one: one answer.
    const unknown = '00000000-0000-4000-8000-000000000000';
    for (const [paths, body, cap] of [
      [[REQ.noPool, REQ.links, unknown].map((r) => `requests/${r}/approve`), { approved_pool_id: POOL.enterprise }, 'lir:requests:approve'],
      [[REQ.noPool, REQ.links, unknown].map((r) => `requests/${r}/reject`), { reason: 'No' }, 'lir:requests:reject'],
      [[ALLOC.registered, ALLOC.returning, unknown].map((a) => `allocations/${a}/return-confirm`), undefined, 'lir:allocations:return-confirm'],
      [[ALLOC.unknown, ALLOC.returned, unknown].map((a) => `allocations/${a}/arin/retry`), undefined, 'lir:allocations:arin-retry'],
    ]) {
      for (const path of paths) {
        const r = await send('limited', 'POST', `/api/v1/lir/${path}`, body);
        assert.equal(r.status, 403, path);
        assert.equal((await r.json()).detail, `${cap} is limited by scope; this change needs it without a limit`);
      }
    }
    // An API that does not report limits: the buttons are there, the refusal is shown.
    const { unlimited_capabilities, ...me } = await other('limited', 'GET', '/api/v1/auth/me');
    state.overrides['GET /api/v1/auth/me'] = [200, { ...me, auth_mode: embedded ? 'console' : 'local' }];
    const { ui, done } = await as('limited', '/approvals', { allow: ['status of 403'] });
    await option(ui, 'Enterprise');
    await ui.getByLabel('Take the block from').selectOption({ label: 'Enterprise (/24 to /29)' });
    await button(ui, 'Approve').click();
    await problem(ui, 'needs it without a limit');
    await ui.getByText('Waiting (2)').waitFor();
    await done();
  });

  flow('pools', async ({ as }) => {
    const { ui, page, done } = await as('operator', '/pools', { allow: ['status of 409', 'status of 422', 'status of 404'] });
    await ui.getByRole('table', { name: 'Pools (4)' }).waitFor();
    await row(ui, 'Retired range').getByText('Disabled').waitFor();
    await row(ui, 'Site IPv6').getByText('Internal, not registered').waitFor();
    const link = await ui.getByRole('link', { name: 'Enterprise' }).getAttribute('href');
    assert.ok(link.endsWith(`/lir/pools/${POOL.enterprise}`), link);

    await button(ui, 'New pool').click();
    const dialog = ui.getByRole('dialog', { name: 'New pool' });
    const field = (name, options) => ui.getByLabel(name, options);
    assert.deepEqual(await Promise.all(['IP version', 'Largest block', 'Smallest block'].map((n) => field(n).inputValue())), ['4', '24', '29']);
    assert.ok(await field('Enabled').isChecked());
    await field('Largest block').fill('30');
    await button(dialog, 'Create pool').click();
    assert.equal(await ui.getByRole('group', { name: 'Problems in this form' }).getByRole('button').count(), 3);
    await axe(ui, 'new pool');
    await shot(ui, 'dialog-new-pool');
    await field('Largest block').fill('26');
    await field('Name', { exact: true }).fill(' Enterprise ');
    await field('Short name').fill('annex');
    await button(dialog, 'Create pool').click();
    await problem(dialog, /./);
    assert.equal(await field('Short name').inputValue(), 'annex');
    await field('Name', { exact: true }).fill('Annex');
    await twice(button(dialog, 'Create pool'));
    await said(ui, 'Pool Annex created');
    await heading(ui, /Annex/);
    await onMain(ui);
    await ui.getByText('No source blocks.').waitFor();

    // Source blocks.
    const attach = blockField(ui);
    await button(ui, 'Add source block').click();
    await ui.getByText('Choose a block from the list').waitFor();
    await focus(ui, () => document.activeElement.id === 'attach');
    // The text alone is no choice.
    await attach.fill('192.0.2.0/25');
    await ui.getByRole('listbox').getByRole('option').nth(1).waitFor();
    // The list covers the button.
    await attach.press('Escape');
    await button(ui, 'Add source block').click();
    await focus(ui, () => document.activeElement.id === 'attach');
    assert.equal(writes('/supernets').length, 0);
    await attach.click();
    await ui.getByRole('listbox').getByRole('option', { name: '192.0.2.0/25 Spare Fabric Campus, VRF main', exact: true }).click();
    assert.equal(await attach.inputValue(), '192.0.2.0/25');
    assert.equal(await ui.getByText('Choose a block from the list').count(), 0);
    state.overrides[`POST ${new URL(ui.url()).pathname.replace(/^.*\/pools/, '/api/v1/lir/pools')}/supernets`] = [409, { detail: 'supernet is already attached to a pool' }];
    await button(ui, 'Add source block').click();
    await problem(ui, 'already attached');
    assert.equal(await attach.inputValue(), '192.0.2.0/25');
    state.overrides = {};
    await twice(button(ui, 'Add source block'));
    await said(ui, 'Source block added to Annex');
    await row(ui, '192.0.2.0/25').waitFor();
    assert.equal(await attach.inputValue(), '');
    await button(ui, 'Detach 192.0.2.0/25').click();
    const detach = ui.getByRole('dialog', { name: /Detach from Annex/ });
    await axe(ui, 'detach');
    await twice(button(detach, 'Detach block'));
    await said(ui, '192.0.2.0/25 detached');
    await ui.getByText('No source blocks.').waitFor();

    await button(ui, 'Delete pool').click();
    await twice(button(ui.getByRole('dialog', { name: /Delete pool Annex/ }), 'Delete pool'));
    await said(ui, 'Pool Annex deleted');
    await heading(ui, 'Pools');
    await ui.getByRole('table', { name: 'Pools (4)' }).waitFor();
    assert.equal(page.isClosed(), false);
    await done();
  });

  const blockField = (ui) => ui.getByRole('combobox', { name: 'Add a source block' });
  const searches = () => state.log.filter((r) => r.path.includes('/available-supernets')).map((r) => new URL(r.path, 'http://x').searchParams.get('q'));
  const available = (pool) => `GET /api/v1/lir/pools/${pool}/available-supernets`;

  flow('a source block by keyboard only', async ({ as, start }) => {
    await start({ free: 30 });
    const { ui, page, done } = await as('operator', `/pools/${POOL.enterprise}`);
    const field = blockField(ui);
    const active = () => ui.evaluate(() => document.getElementById(document.activeElement.getAttribute('aria-activedescendant'))?.innerText ?? null);
    const on = (text) => ui.waitForFunction((t) => document.getElementById(document.activeElement.getAttribute('aria-activedescendant'))?.innerText.includes(t), text, { timeout: 3000 });
    const press = (key) => page.keyboard.press(key);
    await row(ui, '203.0.113.0/24').waitFor();
    await button(ui, 'Detach 203.0.113.0/24').focus();
    await press('Tab');
    await focus(ui, () => document.activeElement.id === 'attach');
    assert.equal(await field.getAttribute('aria-expanded'), 'false');
    await press('ArrowDown');
    await on('10.7.0.0/24');
    assert.equal(await field.getAttribute('aria-expanded'), 'true');
    assert.equal(await ui.getByRole('listbox').getByRole('option').count(), 20);
    await said(ui, 'Showing the first 20 of 32. Type more to narrow the list.');
    await axe(ui, 'source block list');
    await press('ArrowUp');
    await on('10.7.19.0/24');
    // The entry is in view.
    assert.ok(await ui.getByRole('listbox').getByRole('option', { selected: true }).evaluate((e) => {
      const [item, list] = [e, e.parentElement].map((x) => x.getBoundingClientRect());
      return item.top >= list.top - 1 && item.bottom <= list.bottom + 1 && item.bottom <= innerHeight;
    }));
    await press('ArrowDown');
    await on('10.7.0.0/24');
    await press('Home');
    assert.equal(await active(), null);
    await press('Escape');
    assert.equal(await ui.getByRole('listbox').count(), 0);
    // One search for quick typing.
    state.log = [];
    await page.keyboard.type('LAB', { delay: 20 });
    await said(ui, '1 block');
    assert.deepEqual(searches(), ['LAB']);
    await press('ArrowDown');
    await on('Fabric Lab, VRF main');
    await press('Enter');
    assert.equal(await field.inputValue(), '192.0.2.0/25');
    assert.equal(await ui.getByRole('listbox').count(), 0);
    assert.equal(writes().length, 0, 'choosing does not submit');
    // Editing clears the choice.
    await press('Backspace');
    await said(ui, '2 blocks');
    await press('Enter');
    await ui.getByText('Choose a block from the list').waitFor();
    assert.equal(writes().length, 0);
    await field.fill('lab');
    await said(ui, '1 block');
    await press('ArrowDown');
    await press('Enter');
    await press('Enter');
    await said(ui, 'Source block added to Enterprise');
    await row(ui, '192.0.2.0/25').waitFor();
    assert.equal(await field.inputValue(), '');
    await focus(ui, () => document.activeElement.id === 'attach');
    const sent = writes('/supernets');
    assert.equal(sent.length, 1);
    await press('ArrowDown');
    await said(ui, 'Showing the first 20 of 31');
    // The list scrolls, and still is no tab stop.
    await press('Tab');
    assert.equal(await ui.evaluate(() => document.activeElement.innerText), 'Add source block');
    assert.equal(await ui.getByRole('listbox').count(), 0);
    await done();
  });

  flow('nothing can be chosen from the answer to another search', async ({ as, start }) => {
    await start({ free: 30 });
    const { ui, page, done } = await as('operator', `/pools/${POOL.enterprise}`);
    const field = blockField(ui);
    const list = ui.getByRole('listbox');
    await field.press('ArrowDown');
    await said(ui, 'Showing the first 20 of 32');
    // Quicker than the pause before the search.
    await page.keyboard.type('192.0.2');
    for (const key of ['ArrowDown', 'Enter', 'Enter']) await page.keyboard.press(key);
    assert.equal(await field.inputValue(), '192.0.2');
    await said(ui, '2 blocks');
    assert.equal(await field.inputValue(), '192.0.2');
    assert.equal(writes().length, 0);
    assert.equal(await ui.getByText('Choose a block from the list').count(), 0, 'not submitted');

    // The search is running.
    const path = available(POOL.enterprise);
    let release;
    let asked = false;
    const slow = new Promise((ok) => (release = ok));
    state.overrides[path] = async () => {
      asked = true;
      await slow;
      return undefined;
    };
    await page.keyboard.type('.');
    await until(() => asked);
    assert.equal(await list.count(), 0, 'nothing to click');
    await ui.getByText('Searching…').waitFor();
    for (const key of ['ArrowDown', 'ArrowUp', 'Enter', 'Escape', 'Enter']) await page.keyboard.press(key);
    assert.equal(await field.inputValue(), '192.0.2.');
    assert.equal(await field.getAttribute('aria-activedescendant'), null);
    assert.equal(await ui.getByText('Choose a block from the list').count(), 0, 'not submitted');
    release();
    await said(ui, '2 blocks');
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('Enter');
    await page.keyboard.press('Enter');
    await said(ui, 'Source block added to Enterprise');
    await row(ui, '192.0.2.0/25').waitFor();
    assert.equal(writes('/supernets').length, 1);
    await done();
  });

  flow('a source block by id for someone who can read no fabric with free blocks', async ({ as, other, embedded }) => {
    const me = await other('operator', 'GET', '/api/v1/auth/me');
    const unlimited = me.capabilities.filter((c) => c !== 'ipam:supernets:read');
    state.overrides['GET /api/v1/auth/me'] = [200, { ...me, unlimited_capabilities: unlimited, auth_mode: embedded ? 'console' : 'local' }];
    state.overrides[available(POOL.enterprise)] = [200, { items: [], total: 0, limit: 20, offset: 0 }];
    const { ui, done } = await as('operator', `/pools/${POOL.enterprise}`);
    await blockField(ui).waitFor();
    assert.equal(await button(ui, 'Enter a supernet id instead').count(), 1);
    await blockField(ui).press('ArrowDown');
    await said(ui, 'No free block found. Only fabrics that you can read in IPAM are searched.');
    await blockField(ui).press('Escape');
    await button(ui, 'Enter a supernet id instead').click();
    await focus(ui, () => document.activeElement.id === 'attach');
    await ui.getByRole('textbox', { name: 'Add a source block by supernet id' }).fill(NET.spare4);
    await button(ui, 'Add source block').click();
    await said(ui, 'Source block added to Enterprise');
    await done();
  });

  flow('the way to the id field keeps focus while a search starts and fails', async ({ as }) => {
    const path = available(POOL.enterprise);
    state.overrides[path] = [500, { detail: 'not now' }];
    const { ui, done } = await as('operator', `/pools/${POOL.enterprise}`, { allow: ['status of 500'] });
    await problem(ui, 'not now');
    let release;
    const slow = new Promise((ok) => (release = ok));
    let asked = false;
    state.overrides[path] = async () => {
      asked = true;
      await slow;
      return [500, { detail: 'still not' }];
    };
    await blockField(ui).fill('x');
    const byId = button(ui, 'Enter a supernet id instead');
    await byId.focus();
    await until(() => asked);
    await ui.getByText('not now').waitFor({ state: 'detached' });
    const focused = () => ui.evaluate(() => document.activeElement.innerText);
    assert.equal(await focused(), 'Enter a supernet id instead');
    release();
    await problem(ui, 'still not');
    assert.equal(await focused(), 'Enter a supernet id instead');
    await done();
  });

  flow('the block search: nothing found, a late answer, a failure', async ({ as }) => {
    const path = available(POOL.enterprise);
    const { ui, done } = await as('operator', `/pools/${POOL.enterprise}`, { allow: ['status of 500'] });
    const field = blockField(ui);
    await field.fill('%');
    await said(ui, 'No free block found. Only fabrics that you can read in IPAM are searched.');
    await ui.getByText('not belong to an organization or a pool.').last().waitFor();
    assert.equal(await field.getAttribute('aria-expanded'), 'false');
    await axe(ui, 'no source block found');

    const block = (prefix) => [200, { items: [{ id: NET.spare4, prefix, name: null, fabric_id: FABRIC.campus, fabric_name: 'Campus', vrf_name: 'main' }], total: 1, limit: 20, offset: 0 }];
    let release;
    const slow = new Promise((ok) => (release = ok));
    let asked = 0;
    state.overrides[path] = async () => {
      if ((asked += 1) > 1) return block('10.2.0.0/16');
      await slow;
      return block('10.1.0.0/16');
    };
    await field.fill('10.1');
    await until(() => asked === 1);
    await field.fill('10.2');
    await ui.getByRole('listbox').getByRole('option', { name: '10.2.0.0/16' }).waitFor();
    release();
    await pause(200);
    assert.deepEqual(await ui.getByRole('listbox').getByRole('option').count(), 1);
    await ui.getByRole('listbox').getByRole('option', { name: '10.2.0.0/16' }).waitFor();

    state.overrides[path] = [500, { detail: 'not now' }];
    await field.fill('10.3');
    await problem(ui, 'not now');
    assert.equal(await ui.getByRole('listbox').count(), 0);
    await axe(ui, 'source blocks failed');
    state.overrides = {};
    await button(ui, 'Try again').click();
    await focus(ui, () => document.activeElement.id === 'attach');
    await ui.getByText('not now').waitFor({ state: 'detached' });
    await field.fill('spare');
    await ui.getByRole('listbox').getByRole('option', { name: /Spare/ }).waitFor();
    await done();
  });

  flow('a source block by id, without the list', async ({ as, other, embedded, start }) => {
    const me = await other('operator', 'GET', '/api/v1/auth/me');
    const caps = me.capabilities.filter((c) => c !== 'ipam:supernets:read');
    const path = available(POOL.enterprise);
    for (const [why, override] of [
      ['no capability', { 'GET /api/v1/auth/me': [200, { ...me, capabilities: caps, unlimited_capabilities: caps, auth_mode: embedded ? 'console' : 'local' }] }],
      ['403', { [path]: [403, { detail: 'no' }] }],
      ['404', { [path]: [404, { detail: 'no' }] }],
    ]) {
      await start();
      state.log = [];
      state.overrides = override;
      const { ui, done } = await as('operator', `/pools/${POOL.enterprise}`, { allow: ['status of 403', 'status of 404', 'status of 409', 'status of 422'] });
      const attach = ui.getByRole('textbox', { name: 'Add a source block by supernet id' });
      await attach.waitFor();
      assert.equal(await blockField(ui).count(), 0, why);
      assert.equal(searches().length, Number(why !== 'no capability'), why);
      assert.equal(await ui.getByText('Free blocks could not be loaded').count(), 0);
      assert.notEqual(await ui.evaluate(() => document.activeElement.id), 'attach', why);
      await button(ui, 'Add source block').click();
      await ui.getByText('Paste the full id').waitFor();
      await attach.fill(NET.spare6);
      await button(ui, 'Add source block').click();
      await problem(ui, 'family');
      assert.equal(await attach.inputValue(), NET.spare6);
      await attach.fill(NET.links);
      await button(ui, 'Add source block').click();
      await problem(ui, 'already attached');
      await attach.fill(` ${NET.spare4} `);
      await twice(button(ui, 'Add source block'));
      await said(ui, 'Source block added to Enterprise');
      await row(ui, '192.0.2.0/25').waitFor();
      assert.equal(await attach.inputValue(), '');
      await done();
    }
  });

  flow('a list that is refused while typing gives way to the id field', async ({ as }) => {
    const { ui, done } = await as('operator', `/pools/${POOL.enterprise}`, { allow: ['status of 403'] });
    await blockField(ui).fill('spare');
    await ui.getByRole('listbox').getByRole('option', { name: /Spare/ }).waitFor();
    state.overrides[available(POOL.enterprise)] = [403, { detail: 'no' }];
    await blockField(ui).fill('lab');
    const attach = ui.getByRole('textbox', { name: 'Add a source block by supernet id' });
    await attach.waitFor();
    await focus(ui, () => document.activeElement.id === 'attach');
    assert.equal(await attach.inputValue(), 'lab', 'the text is kept');
    await done();
  });

  flow('a source block by id when the list does not load', async ({ as }) => {
    const path = available(POOL.enterprise);
    state.overrides[path] = [500, { detail: 'permission denied for table fabrics' }];
    const { ui, done } = await as('operator', `/pools/${POOL.enterprise}`, { allow: ['status of 500'] });
    await problem(ui, 'Free blocks could not be loaded');
    await button(ui, 'Try again').waitFor();
    await blockField(ui).fill('spare');
    await until(() => searches().includes('spare'));
    await problem(ui, 'permission denied');
    assert.equal(await blockField(ui).inputValue(), 'spare', 'the text is kept');
    await shot(ui, 'source-block-failed');
    await button(ui, 'Enter a supernet id instead').click();
    const attach = ui.getByRole('textbox', { name: 'Add a source block by supernet id' });
    await focus(ui, () => document.activeElement.id === 'attach');
    assert.equal(await attach.inputValue(), 'spare', 'the text is kept');
    await ui.getByText('The id of an IPv4 supernet in IPAM.').waitFor();
    await axe(ui, 'source block by id');
    await shot(ui, 'source-block-by-id');
    // And back, once it works again.
    state.overrides = {};
    await button(ui, 'Choose from the list instead').click();
    await focus(ui, () => document.activeElement.id === 'attach');
    await blockField(ui).press('ArrowDown');
    await ui.getByRole('listbox').getByRole('option', { name: /Spare/ }).waitFor();
    state.overrides[path] = [500, { detail: 'not now' }];
    await blockField(ui).fill('lab');
    await button(ui, 'Enter a supernet id instead').click();
    await attach.fill(NET.spare4);
    await twice(button(ui, 'Add source block'));
    await said(ui, 'Source block added to Enterprise');
    await row(ui, '192.0.2.0/25').waitFor();
    assert.equal(await attach.inputValue(), '');
    await done();
  });

  flow('source block list: axe, light and dark, narrow and wide', async ({ as, mode, start }) => {
    await start({ free: 30 });
    for (const theme of ['light', 'dark']) {
      const { ui, page, done } = await as('operator', `/pools/${POOL.enterprise}`, { theme });
      await row(ui, '203.0.113.0/24').waitFor();
      // 600 wide is 200% zoom of a 1200 wide window.
      for (const [width, height] of [[320, 640], [600, 400], [1200, 800]]) {
        await page.setViewportSize({ width, height });
        for (const [what, text] of [['list', ''], ['none', 'zzz']]) {
          await blockField(ui).fill(text);
          await blockField(ui).press('ArrowDown');
          await said(ui, text ? 'No free block found' : 'Showing the first 20');
          const name = `source-block-${what}-${theme}-${width}`;
          await axe(ui, name);
          assert.ok(await ui.evaluate(() => document.documentElement.scrollWidth <= innerWidth), name);
          if (SHOTS && mode === 'standalone') await page.screenshot({ path: `${SHOTS}/${name}.png` });
        }
      }
      await done();
    }
  });

  flow('pool settings', async ({ as }) => {
    const { ui, done } = await as('operator', `/pools/${POOL.enterprise}`, { allow: ['status of 409', 'status of 503', 'status of 422'] });
    const field = (name) => ui.getByLabel(name);
    assert.ok(await field('IP version').isDisabled());
    await field('Fabric').locator('option', { hasText: 'Campus' }).waitFor({ state: 'attached' });
    await button(ui, 'Save changes').click();
    await said(ui, 'Nothing to save');
    assert.equal(writes().length, 0);
    await field('Description').fill('');
    await field('Smallest block').fill('28');
    let sent;
    const path = `PATCH /api/v1/lir/pools/${POOL.enterprise}`;
    ui.page().on('request', (r) => r.method() === 'PATCH' && (sent = r.postDataJSON()));
    state.overrides[path] = [503, { detail: 'not now' }];
    await button(ui, 'Save changes').click();
    await problem(ui, 'not now');
    assert.equal(await field('Smallest block').inputValue(), '28');
    state.overrides[path] = [422, { detail: 'a value is not allowed here' }];
    await button(ui, 'Save changes').click();
    await problem(ui, 'a value is not allowed here');
    assert.equal(await field('Smallest block').inputValue(), '28');
    state.overrides = {};
    await twice(button(ui, 'Save changes'));
    await said(ui, 'Pool Enterprise saved');
    // Only what changed.
    assert.deepEqual(sent, { description: null, max_prefix_length: 28 });
    await ui.getByRole('heading', { level: 1, name: /24 to .28/ }).waitFor();

    await button(ui, 'Detach 198.51.100.0/24').click();
    const detach = ui.getByRole('dialog', { name: /Detach from/ });
    await button(detach, 'Detach block').click();
    await problem(ui, 'live allocations');
    await button(detach, 'Keep block').click();
    await button(ui, 'Delete pool').click();
    const remove = ui.getByRole('dialog', { name: /Delete pool/ });
    await button(remove, 'Delete pool').click();
    await problem(ui, 'disable it instead');
    await button(remove, 'Keep pool').click();
    await focus(ui, () => document.activeElement.innerText === 'Delete pool');
    await done();
  });

  flow('a refused delete loads the pool and its source blocks again', async ({ as, other }) => {
    const { ui, done } = await as('operator', `/pools/${POOL.links}`, { allow: ['status of 409'] });
    await row(ui, '192.0.2.252/30').waitFor();
    await ui.getByText('Only possible if no request has ever named this pool').waitFor();
    await button(ui, 'Delete pool').click();
    const dialog = ui.getByRole('dialog', { name: /Delete pool/ });
    await dialog.getByText('even one that was cancelled or rejected').waitFor();
    // Someone else changes the pool in the meantime.
    await other('operator', 'DELETE', `/api/v1/lir/pools/${POOL.links}/supernets/${NET.links}`);
    await other('operator', 'PATCH', `/api/v1/lir/pools/${POOL.links}`, { description: 'Changed meanwhile' });
    state.overrides[`DELETE /api/v1/lir/pools/${POOL.links}`] = [409, { detail: 'pool cannot be deleted: requests or allocations refer to it; disable it instead' }];
    await button(dialog, 'Delete pool').click();
    await problem(ui, 'requests or allocations refer to it');
    await ui.getByText('No source blocks.').waitFor({ state: 'attached' });
    await button(dialog, 'Keep pool').click();
    await focus(ui, () => document.activeElement.innerText === 'Delete pool');
    await done();
  });

  flow('pools for a reader', async ({ as }) => {
    const { ui, done } = await as('reader', '/pools', { allow: ['status of 404'] });
    await ui.getByRole('table', { name: 'Pools (4)' }).waitFor();
    assert.equal(await button(ui, 'New pool').count(), 0);
    await ui.getByRole('link', { name: 'Enterprise' }).click();
    await heading(ui, /Enterprise/);
    await row(ui, '203.0.113.0/24').waitFor();
    assert.equal(await ui.locator('main button').count(), 0);
    assert.equal(await ui.getByRole('textbox').count(), 0);
    await ui.getByText('NET-198-51-100-0-1').waitFor();
    await axe(ui, 'pool, read only');
    assert.ok(!(await nav(ui).allInnerTexts()).some((t) => /Approvals|Request space/.test(t)));
    await done();
  });

  const LIMITED = only('change pools');

  flow('pools for a limited administrator', async ({ as }) => {
    const { ui, done } = await as('limited', '/pools');
    await ui.getByRole('table', { name: 'Pools (4)' }).waitFor();
    await ui.getByText(LIMITED).waitFor();
    assert.equal(await button(ui, 'New pool').count(), 0);
    await axe(ui, 'pools, limited');
    await shot(ui, 'pools-limited');
    await ui.getByRole('link', { name: 'Enterprise' }).click();
    await heading(ui, /Enterprise/);
    await row(ui, '203.0.113.0/24').waitFor();
    await ui.getByText(LIMITED).waitFor();
    await ui.getByText('NET-198-51-100-0-1').waitFor();
    assert.equal(await ui.locator('main button').count(), 0);
    assert.equal(await ui.getByRole('textbox').count(), 0);
    await axe(ui, 'pool, limited');
    await shot(ui, 'pool-limited');
    await done();
  });

  flow('each pool change needs its own capability without a limit', async ({ as, other, embedded }) => {
    const me = await other('operator', 'GET', '/api/v1/auth/me');
    // [held without a limit, New pool, change settings and blocks, Delete pool, the note on the pool]
    for (const [unlimited, create, update, remove, note] of [
      ['lir:pools:create', true, false, false, 'change'],
      ['lir:pools:update', false, true, false, 'delete'],
      ['lir:pools:delete', false, false, true, 'change'],
    ]) {
      state.overrides['GET /api/v1/auth/me'] = [200, { ...me, unlimited_capabilities: [unlimited], auth_mode: embedded ? 'console' : 'local' }];
      const { ui, done } = await as('operator', '/pools');
      await ui.getByRole('table', { name: 'Pools (4)' }).waitFor();
      assert.equal(await button(ui, 'New pool').count(), Number(create), unlimited);
      assert.equal(await ui.getByText(LIMITED).count(), Number(!create), unlimited);
      await ui.getByRole('link', { name: 'Enterprise' }).click();
      await row(ui, '203.0.113.0/24').waitFor();
      for (const name of ['Save changes', 'Add source block', 'Detach 203.0.113.0/24']) {
        assert.equal(await button(ui, name).count(), Number(update), `${unlimited}: ${name}`);
      }
      assert.equal(await button(ui, 'Delete pool').count(), Number(remove), unlimited);
      await ui.getByText(only(`${note} pools`)).waitFor();
      await done();
    }
  });

  flow('an API that does not report limits: the server refuses', async ({ as, other, embedded }) => {
    const { unlimited_capabilities, ...me } = await other('limited', 'GET', '/api/v1/auth/me');
    assert.deepEqual(unlimited_capabilities, []);
    state.overrides['GET /api/v1/auth/me'] = [200, { ...me, auth_mode: embedded ? 'console' : 'local' }];
    const { ui, done } = await as('limited', `/pools/${POOL.enterprise}`, { allow: ['status of 403'] });
    await ui.getByLabel('Description').fill('Changed');
    assert.equal(await ui.getByText(LIMITED).count(), 0);
    await button(ui, 'Save changes').click();
    await problem(ui, 'needs it without a limit');
    assert.equal(await ui.getByLabel('Description').inputValue(), 'Changed');
    await done();
  });

  flow('unknown pool', async ({ as }) => {
    const { ui, done } = await as('operator', '/pools/00000000-0000-4000-8000-000000000000', { allow: ['status of 404'] });
    await heading(ui, 'No such pool');
    await ui.getByRole('link', { name: 'All pools' }).click();
    await heading(ui, 'Pools');
    await done();
  });

  flow('move an unassigned block', async ({ as }) => {
    const { ui, done } = await as('operator', '/unassigned', { allow: ['status of 409'] });
    await ui.getByRole('table', { name: 'Active allocations (4)' }).waitFor();
    await button(ui, 'Move 198.51.100.0/27').click();
    const dialog = ui.getByRole('dialog', { name: /Move this block/ });
    const fabric = dialog.getByLabel('Fabric');
    const vrf = dialog.getByLabel('VRF');
    await fabric.locator('option', { hasText: 'Campus' }).waitFor({ state: 'attached' });
    assert.ok(!(await fabric.locator('option').allInnerTexts()).some((t) => /landing/i.test(t)), 'no system fabric');
    assert.ok(await vrf.isDisabled());
    await button(dialog, 'Move block').click();
    assert.equal(await dialog.getByRole('group', { name: 'Problems in this form' }).getByRole('button').count(), 2);
    assert.equal(writes().length, 0);
    await fabric.selectOption({ label: 'Campus (campus)' });
    await vrf.locator('option', { hasText: 'management' }).waitFor({ state: 'attached' });
    assert.deepEqual(await vrf.locator('option').allInnerTexts(), ['Choose a VRF', 'main (default)', 'management']);
    await vrf.selectOption({ label: 'management' });
    await fabric.selectOption({ label: 'Lab (lab)' });
    await vrf.locator('option', { hasText: 'management' }).waitFor({ state: 'detached' });
    assert.equal(await vrf.inputValue(), '', 'a new fabric clears the VRF');
    await axe(ui, 'move dialog');
    await shot(ui, 'dialog-move');
    await vrf.selectOption({ label: 'main (default)' });
    await twice(button(dialog, 'Move block'));
    await said(ui, '198.51.100.0/27 moved to Lab (lab)');
    await focus(ui, () => document.activeElement.innerText?.startsWith('Move'));

    // It stays listed (existing behaviour) and cannot move again.
    await button(ui, 'Move 198.51.100.0/27').click();
    await fabric.selectOption({ label: 'Campus (campus)' });
    await vrf.selectOption({ label: 'main (default)' });
    await button(dialog, 'Move block').click();
    await problem(ui, 'nothing to move');
    assert.equal(await vrf.locator('option:checked').innerText(), 'main (default)');
    await done();
  });

  flow('unassigned without the right to move', async ({ as }) => {
    const { ui, done } = await as('tenant', '/unassigned');
    await ui.getByRole('table', { name: 'Active allocations (3)' }).waitFor();
    assert.equal(await ui.getByRole('button', { name: /^Move/ }).count(), 0);
    await done();
  });

  /** The part of the list on screen, as its heading says. */
  const range = (ui, text) => ui.locator('caption, #queue').getByText(text, { exact: true }).waitFor();
  const pages = (ui) => ui.getByRole('navigation', { name: 'Pages', exact: true });

  flow('a long list has pages', async ({ as, start }) => {
    await start({ many: 387 });
    const { ui, done } = await as('operator', '/requests');
    const asked = () => state.log.filter((r) => r.path.startsWith('/api/v1/lir/requests?limit=200')).map((r) => r.path.split('?')[1]);
    const usable = async () => {
      const names = [];
      for (const b of await pages(ui).getByRole('button').all()) if (await b.isEnabled()) names.push(await b.innerText());
      return names;
    };
    const shows = async (part, first) => {
      await ui.getByRole('table', { name: 'Requests (401)' }).getByText(part).waitFor();
      await focus(ui, () => document.activeElement.tagName === 'TABLE');
      await said(ui, part);
      await row(ui, first).first().waitFor();
    };
    await range(ui, '1 to 200 of 401');
    assert.deepEqual(await usable(), ['Next', 'Last']);
    assert.notEqual(await ui.evaluate(() => document.activeElement.tagName), 'TABLE', 'no focus without a page change');
    await button(pages(ui), 'Next').click();
    await shows('201 to 400 of 401', '/29');
    assert.deepEqual(await usable(), ['First', 'Previous', 'Next', 'Last']);
    await button(pages(ui), 'Last').click();
    await shows('401 to 401 of 401', '/29');
    assert.equal(await ui.getByRole('rowheader').count(), 1);
    assert.deepEqual(await usable(), ['First', 'Previous']);
    // The same buttons after the table.
    await button(ui.getByRole('navigation', { name: 'Pages, end of the list' }), 'Previous').click();
    await shows('201 to 400 of 401', '/29');
    await button(pages(ui), 'First').click();
    await shows('1 to 200 of 401', '/27');
    assert.deepEqual(asked(), ['limit=200', 'limit=200&offset=200', 'limit=200&offset=400', 'limit=200&offset=200', 'limit=200']);
    await done();
  });

  flow('other long lists have pages, short ones have none', async ({ as, start }) => {
    const screens = [['/allocations', 'Allocations', 8], ['/unassigned', 'Active allocations', 4], [`/pools/${POOL.links}`, 'Source blocks', 1]];
    for (const blocks of [0, 230]) {
      await start({ blocks });
      for (const [path, name, few] of screens) {
        const { ui, done } = await as('operator', path);
        const total = few + blocks;
        const table = ui.getByRole('table', { name: `${name} (${total})` });
        await table.waitFor();
        assert.equal(await pages(ui).count(), blocks ? 1 : 0, path);
        if (blocks) {
          await button(pages(ui), 'Last').click();
          await table.getByText(`201 to ${total} of ${total}`).waitFor();
          assert.equal(await table.getByRole('rowheader').count(), total - 200);
          await focus(ui, () => document.activeElement.tagName === 'TABLE');
        }
        await done();
      }
    }
  });

  flow('the oldest request can be opened and approved', async ({ as, other, start }) => {
    await start({ many: 446 });
    const { ui, done } = await as('operator', '/approvals');
    await ui.getByText('Waiting (450)').waitFor();
    await range(ui, '1 to 200 of 450');
    await button(pages(ui), 'Oldest').click();
    await range(ui, '401 to 450 of 450');
    await said(ui, '401 to 450 of 450');
    await focus(ui, () => document.activeElement.id === 'queue');
    const open = ui.locator('section:has(#request)');
    await open.getByText('Sensor network 446', { exact: true }).waitFor();
    // Its place in the list is in view.
    const seen = await ui.locator('#queue + ul, #queue ~ ul').evaluate((list) => {
      const [box, item] = [list, list.querySelector('[aria-current]')].map((e) => e.getBoundingClientRect());
      return item.top >= box.top - 1 && item.bottom <= box.bottom + 1;
    });
    assert.ok(seen, 'the open request is in view');
    await option(ui, 'Enterprise');
    await button(ui, 'Approve').click();
    await said(ui, 'Approved. Range Operations Center gets');
    assert.deepEqual(writes().map((r) => r.path), [`/api/v1/lir/requests/${sensor(446)}/approve`]);
    const all = await other('operator', 'GET', '/api/v1/lir/requests?status=pending_approval&limit=200&offset=400');
    assert.equal(all.total, 449);
    assert.equal(all.items.at(-1).id, sensor(445));
    // On to the next oldest.
    await range(ui, '401 to 449 of 449');
    await open.getByText('Sensor network 445', { exact: true }).waitFor();
    await focus(ui, () => document.activeElement.id === 'request');
    await nav(ui).filter({ hasText: 'Approvals' }).getByText('449 waiting').waitFor();
    await done();
  });

  flow('drafts survive a change of page', async ({ as, start }) => {
    await start({ many: 205 });
    const { ui, done } = await as('operator', '/approvals', { allow: ['status of 409'] });
    await range(ui, '1 to 200 of 209');
    const notes = ui.getByLabel('Notes');
    await notes.fill('Desk opens Monday');
    await option(ui, 'Enterprise');
    await button(ui, 'Approve').click();
    await ui.getByText('Choose a pool to take the block from').first().waitFor();

    // This one is refused while another page is on screen.
    await ui.getByRole('button', { name: /Harbor Logistics Group/ }).click();
    await notes.fill('Pier link');
    let release;
    state.hold = new Promise((ok) => (release = ok));
    state.overrides[`POST /api/v1/lir/requests/${REQ.links}/approve`] = [409, { detail: 'pool exhausted' }];
    await button(ui, 'Approve').click();
    await until(() => writes('/approve').length === 1);
    await button(pages(ui), 'Next').click();
    await range(ui, '201 to 209 of 209');
    assert.equal(await notes.inputValue(), '');
    state.hold = null;
    release();
    await ui.getByText('/31 for Harbor Logistics Group is no longer on this page').waitFor();
    await problem(ui, 'pool exhausted');

    await button(pages(ui), 'First').click();
    await range(ui, '1 to 200 of 209');
    assert.equal(await ui.getByText('pool exhausted').count(), 0, 'old refusals are gone');
    assert.equal(await notes.inputValue(), 'Desk opens Monday');
    assert.equal(await ui.getByText('Choose a pool to take the block from').count(), 0);
    await ui.getByRole('button', { name: /Harbor Logistics Group/ }).click();
    assert.equal(await notes.inputValue(), 'Pier link');
    assert.equal(writes().length, 1);
    await done();
  });

  flow('a page that has become empty gives way to the last one', async ({ as, other, start }) => {
    await start({ many: 197 });
    const { ui, done } = await as('operator', '/approvals');
    await button(pages(ui), 'Oldest').click();
    await range(ui, '201 to 201 of 201');
    await other('operator', 'POST', `/api/v1/lir/requests/${sensor(197)}/reject`, { reason: 'Found elsewhere' });
    await button(ui, 'Refresh').click();
    await ui.getByText('Waiting (200)').waitFor();
    await detail(ui, /27 for 192d Airlift Wing/).waitFor();
    assert.equal(await pages(ui).count(), 0);
    await done();
  });

  flow('fields take no more than the database', async ({ as }) => {
    const { ui, done } = await as('operator', '/request');
    const limits = async (wanted) => {
      for (const [field, limit] of Object.entries(wanted)) {
        assert.equal(await ui.locator(`[id="${field}"]`).getAttribute('maxlength'), limit, field);
      }
    };
    await limits({ purpose: '32', justification: null });
    await nav(ui).getByText('My requests').click();
    await button(ui, 'Cancel request for /27').click();
    await limits({ 'cancel-notes': '2048' });
    await button(ui, 'Keep request').click();
    await nav(ui).getByText('Allocations').click();
    await button(ui, 'Request return 198.51.100.0/27').click();
    await limits({ 'return-reason': '2048' });
    await ui.page().keyboard.press('Escape');
    await nav(ui).getByText('Approvals').click();
    await ui.getByLabel('Notes').waitFor();
    await limits({ 'approve-notes': '2048' });
    await button(ui, 'Reject').click();
    await limits({ 'reject-reason': '2048' });
    await ui.page().keyboard.press('Escape');
    await nav(ui).getByText('Pools').click();
    await button(ui, 'New pool').click();
    await limits({ 'pool-name': '128', 'pool-slug': '64', 'pool-description': '512', 'pool-classification': '32', 'pool-purpose': '32', 'pool-arin': '64' });
    await done();
  });

  flow('pages: axe, light and dark, narrow and wide', async ({ as, mode, start }) => {
    await start({ many: 446 });
    for (const theme of ['light', 'dark']) {
      for (const [path, last] of [['/requests', 'Last'], ['/approvals', 'Oldest']]) {
        const { ui, page, done } = await as('operator', path, { theme });
        await pages(ui).waitFor();
        await button(pages(ui), 'Next').click();
        await ui.getByText(/^201 to 400 of/).first().waitFor();
        await ui.waitForFunction(() => !document.querySelector('main [aria-disabled=true]'));
        for (const width of [320, 1200]) {
          await page.setViewportSize({ width, height: 800 });
          const what = `pages-${path.slice(1)}-${theme}-${width}`;
          await axe(ui, what);
          assert.ok(await ui.evaluate(() => document.documentElement.scrollWidth <= innerWidth), what);
          assert.equal(await button(pages(ui), last).count(), 1);
          if (SHOTS && mode === 'standalone') await page.screenshot({ path: `${SHOTS}/${what}.png` });
        }
        await done();
      }
    }
  });

  // Only the console can change the user without the app being told.
  if (modes.includes('embedded')) {
    const console_ = (name, check) => {
      checks[`embedded user: ${name}`] = async () => {
        const at = await setup('embedded');
        const opened = await at.as('operator', '/approvals', { allow: ['status of 401', 'status of 503', 'ERR_ABORTED'] });
        const { ui } = opened;
        // The first click gives the frame focus, and with it a check.
        await ui.getByRole('button', { name: /Harbor Logistics Group/ }).click();
        await ui.getByLabel('Notes').fill('Typed by the operator');
        await option(ui, 'Point to point');
        await pause(200);
        await ui.evaluate(() => { window.before = true; });
        state.log = [];
        await check({ ...at, ...opened });
        await opened.done();
      };
    };
    const asked = () => state.log.filter((r) => r.path === '/api/v1/auth/me').length;
    /** The frame was loaded again, for the reader. */
    const replaced = async (ui) => {
      await ui.waitForFunction(() => !window.before);
      await ui.getByText('lir:requests:approve or lir:requests:reject').waitFor();
      assert.equal(await ui.getByText('Harbor Logistics Group').count(), 0);
      assert.equal(writes().length, 0, 'no write reached the server');
    };

    console_('a change is found when the frame gets focus', async ({ ui, page }) => {
      await page.locator('#shell').click();
      state.user = 'reader';
      await ui.locator('h1').click();
      await replaced(ui);
    });

    console_('a change is found when the tab is shown again', async ({ ui }) => {
      state.user = 'reader';
      await ui.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
      await replaced(ui);
    });

    console_('a change is found after a refresh, and the read is not repeated', async ({ ui }) => {
      state.user = 'reader';
      state.overrides['GET /api/v1/lir/requests'] = () => {
        state.overrides = {};
        return [401, { detail: 'expired' }];
      };
      await button(ui, 'Refresh').click();
      await replaced(ui);
      assert.equal(state.log.filter((r) => r.path.startsWith('/api/v1/lir/requests')).length, 1);
    });

    for (const [what, click] of [
      ['approve', (ui) => button(ui, 'Approve').click()],
      ['reject', async (ui) => {
        await button(ui, 'Reject').click();
        await ui.getByRole('dialog').getByLabel('Reason').fill('No');
        await button(ui.getByRole('dialog'), 'Reject request').click();
      }],
    ]) {
      console_(`${what} finds a change without any event, and is not sent`, async ({ ui }) => {
        state.user = 'reader';
        await click(ui);
        await replaced(ui);
      });
    }

    console_('a write waits for the answer', async ({ ui }) => {
      let release;
      const answer = new Promise((ok) => (release = ok));
      state.overrides['GET /api/v1/auth/me'] = () => answer;
      await button(ui, 'Approve').click();
      await until(() => asked() === 1);
      await pause(200);
      assert.equal(writes().length, 0, 'nothing before the answer');
      release(null);
      await said(ui, 'Approved. Harbor Logistics Group gets');
      assert.equal(writes().length, 1);
    });

    console_('no answer, no write; the text stays', async ({ ui }) => {
      state.overrides['GET /api/v1/auth/me'] = [503, { detail: 'not now' }];
      await button(ui, 'Approve').click();
      await problem(ui, 'The server could not be reached');
      assert.equal(writes().length, 0);
      assert.equal(await ui.getByLabel('Notes').inputValue(), 'Typed by the operator');
      // Coming back to the tab does not disturb either.
      await ui.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
      await until(() => asked() === 2);
      state.overrides = {};
      await button(ui, 'Approve').click();
      await said(ui, 'Approved. Harbor Logistics Group gets');
      assert.equal(writes().length, 1);
    });

    console_('events that come together ask once, and the same user is left alone', async ({ ui }) => {
      await ui.evaluate(() => {
        document.dispatchEvent(new Event('visibilitychange'));
        window.dispatchEvent(new Event('focus'));
        window.dispatchEvent(new Event('focus'));
      });
      await until(() => asked() > 0);
      await pause(300);
      assert.equal(asked(), 1);
      assert.equal(await ui.getByLabel('Notes').inputValue(), 'Typed by the operator');
      assert.ok(await ui.evaluate(() => window.before), 'not loaded again');
    });
  }

  flow('a choice list that is cut off says so', async ({ as, other }) => {
    const cut = async (path) => {
      const all = await other('operator', 'GET', path);
      state.overrides[`GET ${path.split('?')[0]}`] = [200, { ...all, total: 900 }];
      return `Showing the first ${all.items.length} of 900`;
    };
    const pools = await cut('/api/v1/lir/pools');
    const fabrics = await cut('/api/v1/ipam/fabrics');
    const vrfs = await cut(`/api/v1/ipam/vrfs?fabric_id=${FABRIC.campus}`);
    const { ui, done } = await as('operator', '/request');
    await ui.getByText(`${pools}. The registry may use a different pool`).waitFor();
    await nav(ui).getByText('Approvals').click();
    await ui.getByText(`${pools}. The organization has no preference`).waitFor();
    await nav(ui).getByText('Pools').click();
    await button(ui, 'New pool').click();
    await ui.getByText(`${fabrics}. For information`).waitFor();
    await ui.page().keyboard.press('Escape');
    await nav(ui).getByText('Unassigned').click();
    await button(ui, 'Move 198.51.100.0/27').click();
    await ui.getByText(`${fabrics}. Fabrics that the system manages`).waitFor();
    await option(ui, 'Campus');
    await ui.getByLabel('Fabric').selectOption({ label: 'Campus (campus)' });
    await ui.getByText(`${vrfs}. VRFs of the chosen fabric`).waitFor();
    await done();
  });

  flow('the number of waiting requests is asked for once', async ({ as }) => {
    const waiting = (ui) => nav(ui).filter({ hasText: 'Approvals' }).getByText('4 waiting').waitFor();
    const first = await as('operator', '/pools');
    await waiting(first.ui);
    await nav(first.ui).getByText('Unassigned').click();
    await nav(first.ui).getByText('Approvals').click();
    await detail(first.ui, /27 for 192d Airlift Wing/).waitFor();
    assert.equal(counted(), 1);
    await first.done();

    // Without the list, the number is asked for on the next screen.
    state.log = [];
    state.overrides['GET /api/v1/lir/requests'] = [503, { detail: 'not now' }];
    const { ui, done } = await as('operator', '/approvals', { allow: ['status of 503'] });
    await ui.getByText('not now').waitFor();
    assert.equal(counted(), 0);
    state.overrides = {};
    await nav(ui).getByText('Pools').click();
    await waiting(ui);
    assert.equal(counted(), 1);
    await done();
  });

  flow('one failed list leaves the rest usable', async ({ as }) => {
    state.overrides['GET /api/v1/lir/pools'] = [503, { detail: 'pools are down' }];
    const { ui, done } = await as('operator', '/approvals', { allow: ['status of 503'] });
    await ui.getByText('Pools could not be loaded').waitFor();
    await ui.getByRole('button', { name: /Harbor Logistics Group/ }).click();
    await button(ui, 'Approve').click();
    await said(ui, 'Approved. Harbor Logistics Group gets 192.0.2.252/31.');
    await done();
  });

  flow('tables fit at every width', async ({ as }) => {
    for (const path of ['/requests', '/allocations', '/pools', '/unassigned', `/pools/${POOL.enterprise}`, '/approvals']) {
      const { ui, page, done } = await as('operator', path);
      await settled(ui, path);
      // Fonts and scroll bars differ between systems: leave room for wider ones.
      await ui.evaluate(() => { document.documentElement.style.letterSpacing = '0.06em'; });
      for (let width = 320; width <= 1300; width += 20) {
        await page.setViewportSize({ width, height: 800 });
        const wide = await ui.evaluate(() =>
          [document.documentElement, ...document.querySelectorAll('main, div:has(> table)')]
            .filter((e) => e.scrollWidth > e.clientWidth + 1)
            .map((e) => `${e.tagName} ${e.scrollWidth} > ${e.clientWidth}: ${e.innerText.slice(0, 60)}`));
        assert.deepEqual(wide, [], `${path} at ${width}`);
      }
      await done();
    }
  });

  flow('every screen: axe, light and dark, wide and narrow', async ({ as, mode }) => {
    const screens = [
      ['tenant', '/request', 'Request space'], ['tenant', '/requests', 'My requests'], ['operator', '/allocations', 'Allocations'],
      ['operator', '/approvals', 'Approvals'], ['operator', '/pools', 'Pools'], ['operator', `/pools/${POOL.enterprise}`, /Enterprise/],
      ['operator', '/unassigned', 'Unassigned'],
    ];
    for (const theme of ['light', 'dark']) {
      for (const mobile of [false, true]) {
        for (const [user, path, title] of screens) {
          const { ui, page, done } = await as(user, path, { theme, mobile });
          const what = `${path.split('/')[1]}${path.split('/').length > 2 ? '-detail' : ''}-${theme}-${mobile ? 'narrow' : 'wide'}`;
          await heading(ui, title);
          await settled(ui, path);
          if (path === '/request') {
            await ui.getByLabel('Organization').selectOption({ label: '192d Airlift Wing' });
            await ui.getByLabel('Why you need it').fill('Cameras and badge readers for the new gate house');
          }
          const background = await ui.evaluate(() => getComputedStyle(document.body).backgroundColor);
          assert.equal(background, theme === 'light' ? 'rgb(245, 247, 248)' : 'rgb(16, 23, 28)', what);
          await axe(ui, what);
          assert.ok(await ui.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `${what}: no sideways scroll`);
          if (SHOTS && mode === 'standalone') await page.screenshot({ path: `${SHOTS}/${what}.png`, fullPage: true });
          await done();
        }
      }
    }
  });
  return checks;
}
