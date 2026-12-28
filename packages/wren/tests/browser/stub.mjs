// The origins the checks run against: a tool origin (nginx, lir, otter-go and
// the console gateway in one) and a console on another origin.
import fs from 'node:fs';
import http from 'node:http';
import path from 'node:path';

const root = path.resolve(import.meta.dirname, '../..');
const fixture = (name) => fs.readFileSync(`${root}/tests/fixtures/api/${name}.json`, 'utf8');

/** Headers exactly as the image's nginx would send them. */
function nginxHeaders(name) {
  const conf = fs.readFileSync(`${root}/target/browser/nginx/headers-${name}.conf`, 'utf8');
  return Object.fromEntries(
    [...conf.matchAll(/^add_header (\S+) "(.*)" always;$/gm)].map((m) => [m[1], m[2]]),
  );
}

const TYPES = { css: 'text/css', js: 'text/javascript', svg: 'image/svg+xml', wasm: 'application/wasm' };

const gallery = (base) => `<!doctype html><html lang="en"><head><meta charset="utf-8">
<base href="${base}"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Gallery</title><link rel="icon" href="data:,">
<link rel="stylesheet" href="./gallery.css">
<script type="module" src="./gallery-boot.js"></script></head><body></body></html>`;

export function defaults() {
  return {
    good: 'token-1', // the token the API accepts
    refresh: 'ok', // ok | refused | down
    gate: true, // whether the console gateway has a session
    consoleRefresh: 'ok', // ok | refused | silent
    context: true, // whether /_console/context answers
    init: true, // whether the console answers Ready
    me: 'me_local',
    overrides: {}, // "METHOD path" -> [status, body], or a function that returns it
    delay: 0,
    log: [],
    // The API behind the tool origin: (user, method, url, body, embedded) ->
    // [status, body]. Without one, fixtures answer.
    backend: null,
    user: 'operator', // who the console says is signed in
    hold: null, // while a promise, writes wait for it
  };
}

// A gateway may allow caching. The app must ask the server all the same.
const API_HEADERS = { 'content-type': 'application/json', 'cache-control': 'private, max-age=600' };

export async function start() {
  const state = defaults();
  const origins = {};

  const api = (req, res, url, embedded) => {
    const p = url.pathname.replace(/^\/t\/lir/, '');
    const entry = { method: req.method, path: p + url.search, auth: req.headers.authorization, csrf: req.headers['x-dcim-csrf'], embedded };
    state.log.push(entry);
    const chunks = [];
    if (state.backend) {
      req.on('data', (c) => chunks.push(c)).on('end', async () => {
        if (req.method !== 'GET') await state.hold;
        const text = Buffer.concat(chunks).toString();
        const override = state.overrides[`${req.method} ${p}`];
        const [status, body] = (typeof override === 'function' ? await override() : override) ??
          (await state.backend({ embedded, user: state.user, method: req.method, path: p + url.search, headers: req.headers, text }));
        res.writeHead(status, API_HEADERS);
        res.end(typeof body === 'string' ? body : body && JSON.stringify(body));
      });
      return;
    }
    const send = (status, body) =>
      setTimeout(() => {
        res.writeHead(status, API_HEADERS);
        res.end(body);
      }, state.delay);
    const bearer = entry.auth?.replace(/^Bearer /, '');
    if (p === '/api/v1/auth/refresh' && !embedded) {
      if (state.refresh === 'down') return send(503, '{"detail":"unavailable"}');
      if (state.refresh === 'refused') return send(400, fixture('error_refresh_not_oidc'));
      state.good = 'token-2';
      return send(200, '{"access_token":"token-2","expires_in":300,"id_token":"id-2"}');
    }
    if (embedded ? !state.gate : bearer !== state.good) return send(401, fixture('error_expired'));
    if (embedded && req.method !== 'GET' && entry.csrf !== '1') return send(403, fixture('error_missing_csrf'));
    const override = state.overrides[`${req.method} ${p}`];
    if (override) return send(...override);
    const name = {
      'GET /api/v1/auth/me': state.me,
      'GET /api/v1/ipam/fabrics': 'fabrics',
      'GET /api/v1/lir/requests': 'requests',
      'GET /api/v1/lir/allocations': 'allocations',
      'GET /api/v1/lir/pools': 'pools',
      'GET /api/v1/organizations': 'organizations',
      'POST /api/v1/lir/requests': 'request_cancelled',
    }[`${req.method} ${p}`];
    return name ? send(200, fixture(name)) : send(404, '{"detail":"no stub"}');
  };

  const tool = http.createServer((req, res) => {
    const url = new URL(req.url, 'http://x');
    const p = url.pathname;
    const html = (body, headers = {}) => {
      res.writeHead(200, { 'content-type': 'text/html', ...headers });
      res.end(body);
    };
    if (p === '/_console/context') {
      res.writeHead(state.context ? 200 : 401, { 'content-type': 'application/json' });
      return res.end(state.context ? JSON.stringify({ tool_id: 'lir', console_origin: origins.console, protocol: 1 }) : '{}');
    }
    if (p.startsWith('/t/lir/api/')) return api(req, res, url, true);
    if (p.startsWith('/api/')) return api(req, res, url, false);
    // Stands in for finch.
    if (p === '/login' || p === '/logout' || p === '/') return html(`<title>finch</title><h1>finch ${p}</h1><link rel="icon" href="data:,">`);
    const asset = p.match(/^\/(?:t\/)?lir\/(.+\.(css|js|svg|wasm))$/);
    if (asset) {
      if (asset[1] === 'gallery-boot.js') {
        res.writeHead(200, { 'content-type': TYPES.js });
        return res.end("import init from './wren-gallery.js'; init();");
      }
      // The app's own style sheet, whose real name has a hash.
      const name = asset[1] === 'gallery.css' ? fs.readdirSync(`${root}/dist`).find((f) => f.endsWith('.css')) : asset[1];
      const file = [`${root}/dist/${name}`, `${root}/target/browser/gallery/${name}`].find((f) => fs.existsSync(f));
      res.writeHead(file ? 200 : 404, { 'content-type': TYPES[asset[2]] });
      return res.end(file && fs.readFileSync(file));
    }
    if (p.startsWith('/t/lir/')) {
      const headers = nginxHeaders('embedded');
      // Added by the console gateway.
      headers['Content-Security-Policy'] = [headers['Content-Security-Policy'], `frame-ancestors ${origins.console}`];
      return html(p === '/t/lir/gallery' ? gallery('/t/lir/') : fs.readFileSync(`${root}/dist/index.console.html`), headers);
    }
    if (p.startsWith('/lir/')) {
      return html(p === '/lir/gallery' ? gallery('/lir/') : fs.readFileSync(`${root}/dist/index.html`), nginxHeaders('standalone'));
    }
    res.writeHead(404).end();
  });

  const consoleApp = http.createServer((_req, res) => {
    res.writeHead(200, { 'content-type': 'text/html' });
    res.end(`<!doctype html><html lang="en"><title>console</title><link rel="icon" href="data:,"><style>iframe{width:100%;height:85vh}</style>
<button id="shell">Shell</button><iframe title="LIR"></iframe><script>
window.got = [];
const frame = document.querySelector('iframe');
window.send = (m) => frame.contentWindow.postMessage(JSON.stringify(m), '${origins.tool}');
addEventListener('message', async (e) => {
  if (e.origin !== '${origins.tool}' || e.source !== frame.contentWindow) return;
  const m = JSON.parse(e.data);
  got.push(m);
  const plan = await window.plan();
  if (m.type === 'Ready' && plan.init) send({ type: 'Init', protocol: 1, theme: plan.theme, locale: 'en-US',
    scope: { site: null, tenant: null, environment: null }, user: { id: 'u1', display_name: 'Test', roles: [] },
    path: location.pathname, tool_id: 'lir' });
  if (m.type === 'RequestSessionRefresh' && plan.refresh !== 'silent') {
    await window.refreshed(plan.refresh === 'ok');
    send({ type: 'SessionRefreshed', ok: plan.refresh === 'ok' });
  }
});
frame.src = '${origins.tool}/t/lir' + location.pathname + location.search;</script></html>`);
  });

  const listen = (server, host) =>
    new Promise((ok) => server.listen(0, '127.0.0.1', () => ok(`http://${host}:${server.address().port}`)));
  origins.tool = await listen(tool, '127.0.0.1');
  origins.console = await listen(consoleApp, 'localhost');
  return {
    state,
    ...origins,
    reset: (over = {}) => Object.assign(state, defaults(), over),
    close: () => [tool, consoleApp].forEach((s) => (s.close(), s.closeAllConnections())),
  };
}
