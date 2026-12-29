// The flows of flows.mjs against the real lir and otter-go services and a
// migrated database, instead of the in-memory API.
//
//   BIN=dir   lir and otter-go binaries
//   DSN=url   an empty, migrated, DISPOSABLE database: its data is deleted
//   PSQL=cmd  a command that runs SQL from standard input on it; split
//             at spaces and run without a shell
//
// run.sh must have run before: it renders the headers.
//
//   node tests/browser/real.mjs [filter]
import assert from 'node:assert/strict';
import { execFileSync, spawn } from 'node:child_process';
import crypto from 'node:crypto';
import http from 'node:http';
import net from 'node:net';
import { flows } from './flows.mjs';
import { run } from './harness.mjs';
import { seed } from './world.mjs';

const { BIN, DSN, PSQL } = process.env;
assert.ok(BIN && DSN && PSQL, 'set BIN, DSN and PSQL');
const secret = crypto.randomBytes(32).toString('hex');
const password = crypto.randomBytes(16).toString('hex');
const ACR = 'urn:test:cac';

const [psql, ...psqlArgs] = PSQL.trim().split(/\s+/);
const sql = (text) => execFileSync(psql, psqlArgs, { input: text, encoding: 'utf8', stdio: ['pipe', 'pipe', 'inherit'] });
const literal = (v) => (v === null ? 'NULL' : typeof v === 'number' || typeof v === 'boolean' ? String(v) : `'${String(v).replaceAll("'", "''")}'`);
const insert = (table, rows) => rows.map((r) => `INSERT INTO ${table} (${Object.keys(r).join(',')}) VALUES (${Object.values(r).map(literal).join(',')});`).join('\n');

/** Replaces the data. The landing fabric gets the id the flows know. */
function load(options) {
  const w = seed(options);
  const poc = { address_line1: '1 Test St', city: 'Testville', country: 'US', admin_poc_name: 'A', admin_poc_email: 'a@example.test', tech_poc_name: 'T', tech_poc_email: 't@example.test', abuse_poc_name: 'B', abuse_poc_email: 'b@example.test' };
  const users = w.users.map((u, n) => {
    const [scope, target] = u.org ? ['organization', u.org] : ['site', u.site];
    const role = crypto.randomUUID();
    const assignment = crypto.randomUUID();
    return [
      `INSERT INTO users (id, email, is_active, sso_subject, password_hash) VALUES ('${u.id}', '${u.name}@example.test', TRUE, 'sub-${u.name}', crypt('${password}', gen_salt('bf', 4)));`,
      `INSERT INTO roles (id, name, permission_codes, is_system) VALUES ('${role}', 'flow-${n}', '${JSON.stringify(u.caps)}'::json, FALSE);`,
      `INSERT INTO user_roles (id, user_id, role_id) VALUES ('${assignment}', '${u.id}', '${role}');`,
      target ? `INSERT INTO role_scopes (id, assignment_id, scope_type, target_id) VALUES (gen_random_uuid(), '${assignment}', '${scope}', '${target}');` : '',
    ].join('\n');
  });
  sql(`\\set ON_ERROR_STOP on
SET client_min_messages = warning;
CREATE EXTENSION IF NOT EXISTS pgcrypto;
BEGIN;
TRUNCATE lir_allocations, lir_requests, lir_pools, supernets, vrfs, fabrics, organizations, role_scopes, user_roles, users CASCADE;
DELETE FROM roles WHERE name LIKE 'flow-%';
${insert('organizations', w.organizations.map((o) => ({ ...o, ...poc })))}
${insert('fabrics', w.fabrics.map((f) => ({ ...f, recursive_engine: 'coredns' })))}
${insert('vrfs', w.vrfs)}
${users.join('\n')}
${insert('lir_pools', w.pools)}
${insert('supernets', w.supernets)}
${insert('lir_requests', w.requests)}
${insert('lir_allocations', w.allocations)}
COMMIT;`);
}

const freePort = () =>
  new Promise((ok) => {
    const s = net.createServer().listen(0, '127.0.0.1', () => {
      const { port } = s.address();
      s.close(() => ok(port));
    });
  });

// The console's part: it signs who the user is on every request.
const { publicKey, privateKey } = crypto.generateKeyPairSync('ec', { namedCurve: 'P-256' });
const jwks = http.createServer((_, res) =>
  res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({ keys: [{ ...publicKey.export({ format: 'jwk' }), kid: 'k1', use: 'sig', alg: 'ES256' }] })),
);
await new Promise((ok) => jwks.listen(0, '127.0.0.1', ok));
function assertion(user) {
  const part = (o) => Buffer.from(JSON.stringify(o)).toString('base64url');
  const now = Math.floor(Date.now() / 1000);
  const text = `${part({ alg: 'ES256', typ: 'console-assertion+jwt', kid: 'k1' })}.${part({
    iss: 'https://console.test', aud: 'lir', sub: `sub-${user}`, acr: ACR, preferred_username: user, name: user, roles: [],
    ctx: { site: null, tenant: null, environment: null }, sid: 's', jti: crypto.randomUUID(), iat: now, nbf: now, exp: now + 60,
  })}`;
  return `${text}.${crypto.sign('sha256', Buffer.from(text), { key: privateKey, dsaEncoding: 'ieee-p1363' }).toString('base64url')}`;
}

const children = [];
async function service(name, addressVariable) {
  const port = await freePort();
  const child = spawn(`${BIN}/${name}`, [], {
    stdio: ['ignore', process.env.SERVICE_LOG ? 'inherit' : 'ignore', 'inherit'],
    env: {
      PATH: process.env.PATH, HOME: process.env.HOME, DCIM_POSTGRES_DSN_RAW: DSN, DCIM_JWT_SECRET: secret, [addressVariable]: `127.0.0.1:${port}`,
      OTTER_AUTH_MODE: 'both', OTTER_CONSOLE_ISSUER: 'https://console.test', OTTER_CONSOLE_REQUIRED_ACR: ACR, OTTER_CONSOLE_LIR_TOOL_ID: name === 'lir' ? '' : 'lir',
      OTTER_CONSOLE_JWKS_URL: `http://127.0.0.1:${jwks.address().port}/jwks`, OTTER_CONSOLE_JWKS_ALLOW_HTTP: 'true',
    },
  });
  children.push(child);
  const url = `http://127.0.0.1:${port}`;
  for (let i = 0; i < 100; i++) {
    if (await fetch(`${url}/healthz`).then((r) => r.ok, () => false)) return url;
    await new Promise((ok) => setTimeout(ok, 100));
  }
  throw new Error(`${name} did not start`);
}

const lir = await service('lir', 'LIR_ADDR');
const api = await service('otter-go', 'OTTER_GO_ADDR');
const tokens = {};

const services = {
  /** Signs in through otter-go, as finch does. */
  async token(user) {
    tokens[user] ??= fetch(`${api}/api/v1/auth/login`, {
      method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ email: `${user}@example.test`, password }),
    }).then(async (r) => (assert.equal(r.status, 200, await r.clone().text()), (await r.json()).access_token));
    return tokens[user];
  },
  async reset(options) {
    load(options);
    // nginx: the LIR API goes to lir, the rest to otter-go.
    return async ({ embedded, user, method, path, headers, text }) => {
      const send = { 'content-type': 'application/json' };
      if (headers['x-dcim-csrf']) send['x-dcim-csrf'] = headers['x-dcim-csrf'];
      if (embedded) send['x-console-assertion'] = assertion(user);
      else if (headers.authorization) send.authorization = headers.authorization;
      const r = await fetch((path.startsWith('/api/v1/lir/') ? lir : api) + path, { method, headers: send, body: text || undefined });
      return [r.status, r.status === 204 ? undefined : await r.text()];
    };
  },
};

try {
  await run(flows(['standalone', 'embedded'], services));
} finally {
  for (const child of children) child.kill();
  jwks.close();
}
