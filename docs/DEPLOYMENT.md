# Deployment

> [!IMPORTANT]
> Upgrading an existing installation? Read [Before you upgrade](#before-you-upgrade)
> first.

## Local development

Requires Podman with Compose, Go, and Node.

```bash
podman compose -f deploy/docker/docker-compose.yml up -d postgres redis
cd packages/otter-go
export DCIM_POSTGRES_DSN=postgres://dcim:dcim@localhost:5432/dcim
go run ./cmd/otter-go-migrate -cmd up
```

Then [create the first administrator](#first-administrator) and, from
`packages/otter-go`, start the API (compose does not run it):

```bash
DCIM_POSTGRES_DSN_RAW=postgres://dcim:dcim@localhost:5432/dcim \
DCIM_REDIS_DSN=redis://localhost:6379/0 \
DCIM_JWT_SECRET=local-dev-only \
go run ./cmd/otter-go        # http://localhost:8000
```

Run `make finch` from the repository root for the frontend. LIR needs two more
processes; see [The LIR app](dev/getting-started.md#the-lir-app).

> [!NOTE]
> To run the API and frontend in containers instead, use the `app` profile. It
> applies the migrations and serves the frontend on <http://localhost:8081>. The API
> image needs `podman login registry1.dso.mil` (Iron Bank).
>
> ```bash
> podman compose -f deploy/docker/docker-compose.yml --profile app up -d --build
> ```
>
> The profile also starts the [LIR service and web app](#lir-service-and-web-app).
> Open the app at <http://localhost:8081/lir/>. Its own port, `127.0.0.1:8082`,
> loads the page, but you cannot sign in there.

Access:
- API: http://localhost:8000
- Frontend: http://localhost:5173
- Postgres: localhost:5432 (user: dcim, db: dcim, TimescaleDB extension preinstalled)

There is no demo data: create sites, racks and devices in the UI or through the
API.

## First administrator

Migrations create no roles, users or role mappings, so on a new database nobody
can administer DCIM, not even through SSO. After the migrations have run, an
operator with database access runs `otter-go-migrate -cmd bootstrap-admin` once.
Nothing runs it automatically. It creates the `EnterpriseAdmin` role, which has
every capability (`*`), and grants it in the ways you ask for:

| Flag | Effect |
|---|---|
| `-idp-role NAME` | Everyone who holds this identity provider role becomes a DCIM administrator. Repeatable. |
| `-local-email ADDRESS` | Creates a local account with the password read from stdin. |

> [!WARNING]
> `-idp-role` hands control of DCIM administration to the identity provider:
> whoever can assign that role there can make anyone a full DCIM administrator,
> now or later. Check who holds the role, and who can grant it, before you map
> it. The usual names are `dcim-admin` (direct SSO) and `dcim:admin`
> (usg-ops-console, `OTTER_AUTH_MODE=console` or `both`). Map only the ones you
> use.
>
> The name counts as a realm role, as a role of DCIM's own client, or in the
> `roles` claim. If `DCIM_OIDC_GROUPS_AS_ROLES` is on, a group with that name
> counts too.
>
> The development realm in this repository ships users with published passwords
> (`demo` / `demo`, `dcim_admin` / `dcim_admin`) that already hold `dcim-admin`.
> Never map that role on an install that uses this realm and that others can
> reach.

> [!WARNING]
> A local administrator has full rights and signs in with only a password. Use a
> long random one and an address that is hard to guess. Do not use an address
> that someone signs in to SSO with: DCIM never links SSO to an account that has
> a password, so that person's SSO sign-in would be refused. The account cannot
> sign in while `DCIM_LOCAL_LOGIN_DISABLED` is on. See
> [Local login](dev/sso-roles.md#local-login) for the attempt limits.

**From source**, in `packages/otter-go` with `DCIM_POSTGRES_DSN` set:

```bash
go run ./cmd/otter-go-migrate -cmd bootstrap-admin -idp-role dcim-admin
```

**On Kubernetes** (Helm chart), in the running API pod, which already has the
database address:

```bash
kubectl -n dcim exec deploy/dcim-otter-go -- /otter-go-migrate -cmd bootstrap-admin -idp-role dcim-admin
```

**For a local account**, pipe the password in so that it stays out of the shell
history and process list. It must be at least 12 characters and at most 72
bytes. There is no default.

```bash
printf 'New admin password: '; read -rs PW; echo
printf '%s' "$PW" | go run ./cmd/otter-go-migrate -cmd bootstrap-admin -local-email you@example.mil
unset PW
```

On Kubernetes, replace the `go run` part with
`kubectl -n dcim exec -i deploy/dcim-otter-go -- /otter-go-migrate` (note `-i`).

The command only adds rows, all or none, and records each one in the audit log.
Running it again changes nothing, and an existing password is kept. It stops
with an error, changing nothing, if:

- `EnterpriseAdmin` exists but lacks `*`;
- the identity provider role is already mapped to another role or a limited
  scope; or
- the email belongs to an account that is not already an active local
  administrator.

To undo a grant, an administrator deletes the mapping or disables the user on
the Admin page. Either takes effect on that person's next request.

## Site collector (lab)

The site collector is `packages/badger`. These steps run it from source against
the local API, polling a throwaway SNMP agent.

**1. Create the records.** In the UI, create a site and an asset, then use
**Collectors → Enroll collector**. Note the IDs of the site, the asset and the
collector, and copy the `enroll_...` token, which is shown once. The collector
signs in with it. It must be used within an hour; after that it works until you
disable or decommission the collector.

**2. Write the config.** `data/` is ignored by Git:

```bash
cd packages/badger
mkdir -p data
cp sample-config.yaml data/collector.yaml
(umask 077; cat > data/token)      # paste the token, Enter, then Ctrl-D
```

In `data/collector.yaml`, fill in `collector_id`, `site_id` and `asset_id`,
delete the `telemetry_url` line so that telemetry also goes to the API, and set:

```yaml
ingest_url: http://localhost:8000
buffer_path: data/buffer.db
api_token_file: data/token
```

Under `snmp:`, change `host` to `localhost`.

**3. Start an SNMP agent** on UDP 1161 with the community `public`, from the
repository root:

```bash
podman compose -f deploy/docker/docker-compose.yml --profile collector up -d snmp-agent
```

**4. Run the collector**, in `packages/badger`:

```bash
go run . -config data/collector.yaml
```

It logs `snmp_poll_ok` and `batch_sent` every 30 seconds, and the collector turns
**healthy** in the UI after its first heartbeat. To see the stored samples, from
the repository root:

```bash
podman compose -f deploy/docker/docker-compose.yml exec postgres \
  psql -U dcim -d dcim -c 'SELECT count(*), max(ts) FROM telemetry_samples'
```

To run the collector in a container instead, fill in
[`collector-config.yaml`](../deploy/docker/collector-config.yaml), save the token
as `deploy/docker/collector-token` (ignored by Git, and readable by the
container's user, so `chmod 644`), and start the whole profile. It also needs the
Iron Bank login.

```bash
podman compose -f deploy/docker/docker-compose.yml --profile collector up -d --build
```

### In production

Collectors deploy as either:
- A **systemd unit** on a hardened RHEL/Ubuntu jump host inside the site, or
- A **container** on a small Kubernetes/k3s cluster at the site.

Each collector has:
- Its own token from enrollment. It can only send that collector's heartbeat and
  readings for assets at its site; readings for other assets are dropped. A
  collector that also runs the site's DNS agent needs an
  [API token](../deploy/docker/site-dns/README.md) instead
- A persistent SQLite buffer at `/var/lib/dcim-collector/buffer.db`

### Client certificates (mTLS)

Collectors can send telemetry straight to `heron`, which requires a client
certificate by default in the Helm chart. Without this, leave `telemetry_url`
unset and telemetry goes through the API.

Give each collector a certificate from a CA of your choice, with the *client
authentication* extended key usage, and put that CA in the `ca.crt` key of the
`dcim-collector-ca` Secret that `heron` reads. Then, in the collector's config:

```yaml
telemetry_url: https://heron.example.mil:8443
mtls:
  enabled: true
  client_cert: /etc/dcim-mtls/tls.crt   # with any intermediate certificates
  client_key: /etc/dcim-mtls/tls.key
  ca_bundle: /etc/dcim-mtls/ca.crt      # optional
```

- `ca_bundle` lists the CAs that issued the **server** certificates. It replaces
  the system's CAs, so it must cover both `ingest_url` and `telemetry_url`. Leave
  it out if the system already trusts them.
- The collector still needs its token; the certificate is checked in addition to
  it.
- The collector user must be able to read the files. The container image runs as
  UID 65532.
- To renew, replace the certificate and key files. The collector reads them
  whenever it opens a new connection, so it needs no restart. A change to
  `ca_bundle` does need one. It logs `client_cert_expiring` when it connects with
  a certificate that has less than 14 days left.
- The collector does not start if `mtls.enabled` is `true` and a file is missing
  or the telemetry URL is not `https`. Older versions ignored this block, so check
  it before you upgrade.

By default only pods in the cluster can reach `heron`. To let sites reach it,
expose the Service and list the networks their collectors connect from:

```yaml
heron:
  service:
    type: LoadBalancer
    externalTrafficPolicy: Local   # keeps the collector's address
networkPolicy:
  heronAllowedCIDRs: ["203.0.113.0/24"]
```

If the sites are behind NAT, list the translated addresses. To advertise the
Service's address, see [Cilium BGP exposure](#cilium-bgp-exposure-optional). TLS
must end at `heron` itself, not at a proxy in front of it.

## Production (Kubernetes)

Helm chart lives at `deploy/helm/dcim/`. Provides:

- `otter-go` (API) Deployment + Service + PodDisruptionBudget, and a Service named
  `api` that points at the same pods
- `otter-go-scheduler` (periodic jobs) Deployment + Service
- `finch` (frontend) Deployment + Service
- `lir` (LIR API) and `wren` (LIR web app) Deployments + Services +
  PodDisruptionBudgets; see [LIR service and web app](#lir-service-and-web-app)
- `lir-worker` (ARIN registration) Deployment, off by default
- `heron` (telemetry ingest) Deployment + Service (mTLS terminated here)
- `magpie` (alerts) and `beagle` (DNS probes) Deployments + Services
- `badger` (site collector) Deployment, off by default
- A migrations Job, run before each install and upgrade
- Ingress with TLS
- ServiceMonitors for Prometheus (`global.monitoring.serviceMonitor.enabled`,
  off by default)
- NetworkPolicies restricting traffic to the application ports, with narrower
  ones for `lir`, `lir-worker` and `wren`

The chart does not deploy PostgreSQL or Redis. Provide both and set
`global.postgresql.dsn` and `global.redis.dsn`. PostgreSQL needs the TimescaleDB
extension preloaded via `shared_preload_libraries = 'timescaledb'`. The
`timescale/timescaledb-ha` image sets this on first init; if you are upgrading an
existing Postgres volume that did NOT have the extension preloaded, run
`ALTER SYSTEM SET shared_preload_libraries = 'timescaledb'` and restart the
cluster BEFORE applying migration `00046`, or the CREATE EXTENSION call dies
mid-statement.

```bash
helm upgrade --install dcim deploy/helm/dcim \
  --namespace dcim --create-namespace \
  -f my-values.yaml
```

See `deploy/helm/dcim/values.yaml` for the full surface.

> [!IMPORTANT]
> Set your own `global.config.jwtSecret`, `global.config.collectorTokenSecret`
> and database password before the first install. The values in the chart are
> examples only.

### Before you upgrade

`helm list -n dcim` shows the chart version you run. Read every note that is newer.

| Chart version | Note |
|---|---|
| 0.7.0; **newer images also affect older charts** | [Only `lir` serves the LIR API](#upgrading-to-chart-070-only-lir-serves-the-lir-api) |
| Images newer than 0.7.0's first ones | [Only unlimited grants decide, and a scope needs a target](#upgrading-only-unlimited-grants-decide-and-a-scope-needs-a-target). **Can lock out administrators** |
| Images newer than 0.7.0's first ones, only with the database role `dcim_lir` | Run [`lir-role.sql`](#restricted-database-roles) again before the new images; without that, the LIR app cannot list the blocks a pool can use, and refuses requests of limited users that name a site |
| Images newer than 0.7.0's first ones | [A returned block no longer belongs to the tenant](#upgrading-a-returned-block-no-longer-belongs-to-the-tenant). **Approve no LIR requests during the upgrade**; two queries to run afterwards |
| Images newer than 0.7.0's first ones | [Racks and assets must be at the same site; acknowledging alerts works](#upgrading-racks-and-assets-must-be-at-the-same-site) |
| 0.6.1, and later images for 0.6.0 | [Limited users see only their organizations and cannot change pools](#upgrading-to-chart-061-limited-users-see-only-their-organizations) |
| 0.6.1, and later images for 0.6.0 | [Role assignments need a valid target](#upgrading-role-assignments-need-a-valid-target) |
| 0.6.0 | [LIR has its own service and web app](#upgrading-to-chart-060-lir-has-its-own-service-and-web-app) |
| 0.5.0 | [Source addresses and API answers](#upgrading-to-chart-050-source-addresses-and-api-answers) |
| 0.5.0, and later images for 0.4.0 | [Limited administrators can no longer change admin records](#upgrading-limited-administrators-can-no-longer-change-admin-records) |
| 0.4.0, and later images for 0.3.0 | [Scoped role mappings now apply](#upgrading-scoped-role-mappings-now-apply) |

### Upgrading: a returned block no longer belongs to the tenant

Until now, a confirmed return left the block in IPAM under the former tenant, while its
range could already be given to someone else. These images change that:

- **Confirming a return deletes the tenant's supernet.** If it still has subnets or child
  supernets, the answer is 409 and nothing changes. Tell tenants to clear a block
  before they return it.
- **A range stays taken while the former tenant's supernet exists.** This also covers
  blocks returned before the upgrade. The upgrade only leaves them as they are; it
  deletes nothing.
- **Approvals run one at a time**, so two of them cannot give out the same range.
- **API clients:** the `tenant_supernet_id` of a returned allocation now normally names a
  supernet that is gone (404).

#### Before: pause approvals and dumps

- **Approve no LIR requests during the upgrade.** Old pods can still give out a range that
  is taken. Wait until all of them are replaced:

  ```bash
  kubectl -n dcim rollout status deploy/dcim-lir
  ```

  With the raw manifests, wait for `deploy/api` and `deploy/lir`. There `lir` can start
  before `api` has migrated the database; that is safe, but a return confirmed then keeps
  its supernet.

  If you still run chart 0.6.1 or older, `otter-go` can answer LIR calls too. Upgrade as in
  [the two steps for 0.7.0](#upgrade-in-two-steps), chart first and images second, and
  approve nothing until step 2 is finished.
- **Do not upgrade during a database dump** or another long transaction. Migration `00072`
  is short, but needs `supernets` and `lir_allocations` for itself for a moment. It waits
  for such a transaction to end, and IPAM and LIR calls then wait behind it: up to 5
  minutes for each try, and the migration job tries again.
- If the ARIN worker is on, turn it off before you change the image tag, as in
  [The ARIN worker](#the-arin-worker).
- This change does not need [`lir-role.sql`](#restricted-database-roles) again. If a note
  that you have not done yet asks for it, it still applies.

#### After: find returned blocks that are still there

When all pods are new, run both queries as the table owner. They only read. This one lists blocks that were
returned, but still belong to the former tenant in IPAM:

```sql
-- Returned, but the block is still there. LATERAL with OFFSET 0 looks each
-- supernet up by its ID, also when the statistics are wrong.
SELECT a.id AS allocation, o.name AS organization, a.prefix, a.returned_at, s.id AS supernet,
       f.name AS fabric,
       (SELECT count(*) FROM subnets n WHERE n.supernet_id = s.id) AS subnets,
       (SELECT count(*) FROM supernets c WHERE c.parent_supernet_id = s.id) AS child_supernets
FROM lir_allocations a
JOIN organizations o ON o.id = a.organization_id
CROSS JOIN LATERAL (SELECT id, fabric_id FROM supernets WHERE id = a.tenant_supernet_id OFFSET 0) s
JOIN fabrics f ON f.id = s.fabric_id
WHERE a.status = 'returned' ORDER BY a.returned_at;
```

DCIM cannot tell whether such a block is still used, so a person has to decide. For each
row:

1. If the [second query](#after-find-ranges-held-twice) also shows the range, read that
   section first.
2. Check that nothing uses the range: routing, DHCP scopes, DNS records and BGP
   announcements. DCIM does not check these when a block is deleted.
3. Delete the block's subnets and child supernets.
4. Delete the supernet, with the ID from the column `supernet`. finch has no button for
   this. It needs `ipam:supernets:delete` for the block's fabric, and is in the audit log
   as `supernet.delete`:

   ```text
   DELETE /api/v1/ipam/supernets/{id}
   ```

The answer is 204, and the range can be given out again. Until then it stays taken, and
the former tenant is shown as its owner.

#### After: find ranges held twice

This lists pairs of allocations whose ranges overlap. Where one range is larger, it is
`prefix_2`:

```sql
-- Ranges held twice. Two ranges overlap only if one contains the other, so
-- each range is listed under its own prefix and every shorter length in use,
-- and sorting brings it together with the ranges that contain it. There is no
-- join between ranges: right after an upgrade or a bulk load the statistics
-- can be wrong, and such a join then takes minutes.
WITH lengths AS MATERIALIZED (
    SELECT DISTINCT family(prefix) AS family, masklen(prefix) AS length FROM lir_allocations),
ranges AS (
    SELECT a, l.length = masklen(a.prefix) AS own,
           array_agg(a) FILTER (WHERE l.length = masklen(a.prefix))
               OVER (PARTITION BY src.vrf_id, set_masklen(a.prefix, l.length)) AS holders
    FROM lir_allocations a
    JOIN supernets src ON src.id = a.pool_supernet_id
    JOIN lengths l ON l.family = family(a.prefix) AND l.length <= masklen(a.prefix)
    WHERE a.status <> 'returned'
       OR EXISTS (SELECT 1 FROM supernets t WHERE t.id = a.tenant_supernet_id))
SELECT (x.a).id AS allocation_1, (x.a).organization_id AS organization_1, (x.a).prefix AS prefix_1, (x.a).status AS status_1,
       y.id AS allocation_2, y.organization_id AS organization_2, y.prefix AS prefix_2, y.status AS status_2
FROM ranges x CROSS JOIN LATERAL unnest(x.holders) AS y
WHERE NOT x.own OR y.id < (x.a).id;
```

It should be empty. It compares ranges within a VRF only, so it does not show a public
range that was given out in two VRFs. DCIM does not choose who keeps a range. For each pair:

1. Find out with both organizations who uses the range, and look it up at ARIN if it was
   registered.
2. Agree on who keeps it. Do not delete anything that is still in use.
3. The other side gives its block up. If its status is `returned`, delete its supernet as
   above. Otherwise it returns the block in `/lir/`, and the registry confirms.

Run both queries again until they are empty.

#### Going back after this upgrade

Turn the ARIN worker off first if it is on; see [Rolling back](#rolling-back). Going back
with Helm changes the images, not the schema:

- Deleted supernets do not come back. The allocations keep organization, prefix, dates and
  the old supernet ID.
- Migration `00072` stays, so a confirmed return still deletes the supernet. For a block in
  use, older images give a more general 409.
- Older images ignore returned blocks that are still there, and approvals at the same time
  can overlap again. Approve nothing until both lists above are empty, and then one request
  at a time.

Undoing the migration itself does not bring deleted supernets back either.

### Upgrading: only unlimited grants decide, and a scope needs a target

**Security fix; some users lose access, possibly your last administrator, and a few can
gain some.** Run the queries below before you upgrade. There is no schema change. "Limited" means that a role
was given with a scope: an organization, site, region, site group, fabric, enclave or
classification.

- **A scope without a target now gives access to nothing.** Until now, a directly assigned
  role with such a scope was unlimited. Other scopes of the assignment and the user's
  other roles still count. A role without any scope stays unlimited. Role mappings
  already worked this way. A directly assigned scope whose target is not a valid ID gave
  access to nothing before too, but it also hid the user's wider roles. It no longer does,
  so these users can **gain** access. API tokens and collectors that send with an API token follow
  the directly assigned roles of the token's owner.
- **Only the registry decides.** Approving and rejecting LIR requests and NIC forms,
  confirming a return and retrying ARIN need the capability without a scope. Limited
  users get 403, also for their own organization. They can still submit, cancel, ask
  to return a block and read their own. One role without a scope is enough. Someone who
  also has a limited role for the same decision was held to that limit until now, and can
  **gain** decisions on all organizations.
- **Nobody approves what they asked for.** Approving a LIR request or NIC form gives 403 to
  the person who made it, also to an administrator. For a NIC form, that is the person who
  created it and the one who submitted it. There is no setting to turn this off, so you need
  [at least two people who can approve](#before-make-sure-that-two-people-can-approve).
  Rejecting one's own is still allowed.
- **Name and ARIN handle of an organization, and the organization of a site,** change only
  with `inventory:organizations:update` or `inventory:sites:update` without a scope.
  Sending the current value is allowed.
- **New sites:** limited users create sites only in regions that their role names as a
  scope, and cannot set the organization.
- **LIR requests:** limited users can name only a site in their scope. If you use the
  database role `dcim_lir`, run [`lir-role.sql`](#restricted-database-roles) again before
  the new images. Until then, a limited user's request that names a site gives 500.
- **API tokens:** creating a token with a `scope_json` gives 400. It was stored but never
  applied. Leave it out, or send `{}`.

#### Before: make sure an administrator remains

This lists who has every capability (`*`) after the upgrade: active users with a directly
assigned role, and identity provider roles. It only reads:

```sql
SELECT 'user ' || u.email AS who, u.last_login_at
FROM user_roles ur
JOIN users u ON u.id = ur.user_id AND u.is_active
JOIN roles r ON r.id = ur.role_id
WHERE r.permission_codes::jsonb ? '*'
  AND (NOT EXISTS (SELECT 1 FROM role_scopes s WHERE s.assignment_id = ur.id)
       OR EXISTS (SELECT 1 FROM role_scopes s WHERE s.assignment_id = ur.id AND s.scope_type::text = 'global'))
UNION
SELECT 'identity provider role ' || m.idp_role, NULL
FROM oidc_role_mappings m
JOIN roles r ON r.id = m.dcim_role_id
WHERE r.permission_codes::jsonb ? '*'
  AND (m.scope_dimension::text = 'global' OR (m.scope_dimension IS NULL AND COALESCE(m.scope_target, '') = ''))
ORDER BY who;
```

At least one row must be someone who can sign in now. DCIM does not know who holds an
identity provider role; check there. If you are not sure, or if the result is empty, add
an administrator with [`bootstrap-admin`](#first-administrator). It also works after the
upgrade, when nobody can sign in as an administrator anymore. Use an identity provider
role that has no mapping yet, or the email address of a new local account: the command
does not change existing mappings or accounts.

#### Before: make sure that two people can approve

Every installation that uses LIR requests or NIC forms needs at least two people who can
approve. If a NIC form is created by one of them and submitted by the other, it needs a third.

Run the [query for administrators](#before-make-sure-an-administrator-remains) again: everyone
it lists can approve. You are ready if it shows two different people who can sign in. Count
people, not rows: one person can have two accounts, or an account and an identity provider
role. For an identity provider role, look up its members there.

The query shows only roles with every capability. People with a narrower role count too, if it
has `lir:requests:approve` for LIR requests, or `nicreg:requests:approve` for NIC forms, and is
assigned or mapped without a scope. Check these on the Admin page.

If there is only one person, give a second one such a role before you upgrade. Do not give the
first person another account: the rule is there so that two people look at each request.

Requests and forms that a sole approver made and that are still waiting stay as they are after
the upgrade. The second person can approve them. If the first person rejects or cancels one
instead, someone else can make it again. What was approved before stays approved.

#### Before: find people with two accounts

The rule compares accounts, not people. One person can end up with two: a local account and
one for SSO or the console.

- **SSO** links to an existing account with the same email only if the provider confirms the
  email and the account has no password and no other identity. With another email, it creates
  a second account. With the same email but a password on the account, sign-in is refused.
- **The console** never links by email. It uses the account that SSO already linked to the
  same identity, and otherwise creates a new one at the first sign-in. Its email ends in
  `@users.invalid`.

Compare the names on the Admin page. If someone has only a local account so far, link it to their
SSO sign-in **before** they first use the console:

1. Check that another administrator can sign in.
2. Check that the account's email is exactly the one the provider confirms, also in upper and
   lower case. If it is not, leave the password as it is: SSO would create a second account, and
   the first could no longer be used. This is usual for an account made with `bootstrap-admin`.
   Use the steps for two accounts below.
3. Clear the password as described in
   [Which account an SSO login uses](dev/sso-roles.md#which-account-an-sso-login-uses), and have
   the person sign in with SSO right away. Until then, the account goes to the first identity for
   which the provider confirms this email.
4. Check that `sso_subject` of the account is set and is theirs.

Without direct SSO, DCIM cannot link the accounts. It cannot merge two existing accounts either.

If there are two accounts, keep the one for SSO or the console:

1. Check that the person can sign in with it and has the roles they need.
2. Check that another administrator can still get in.
3. Replace the API tokens of the local account that collectors or scripts use. Then sign in with
   that account and revoke its tokens: the page lists only one's own.
4. Disable the local account on the Admin page. This also stops its sessions, and any token that
   is left for as long as the account stays disabled.

Nobody should approve a request that they made with their other account.

**Keep a way back in.** Someone with database access can always add an administrator with
[`bootstrap-admin`](#first-administrator): through an identity provider role without a mapping, or
as a local account with a new email address. It does not enable a disabled account. A local
account helps only where local sign-in works, so not with `DCIM_LOCAL_LOGIN_DISABLED` or
`OTTER_AUTH_MODE=console`. If you keep a local account for emergencies, do not use it for requests.

#### Before: find NIC forms that nobody can approve

A form that was saved as a draft and submitted later can be approved only if the audit log says
who submitted it. In older versions, that row could be missing. Approving such a form gives 409.
Reject it and make it again. This lists the waiting ones. It only reads:

```sql
SELECT n.id, n.template_type, o.name AS organization, u.email AS created_by, n.created_at, n.submitted_at
FROM nic_registrations n
JOIN organizations o ON o.id = n.organization_id
JOIN users u ON u.id = n.requester_user_id
WHERE n.status = 'submitted'
  AND n.submitted_at IS DISTINCT FROM n.created_at
  AND NOT EXISTS (SELECT 1 FROM audit_log a
                  WHERE a.target_type = 'nic_registration' AND a.target_id = n.id::text
                    AND a.action = 'nicreg.submit' AND a.actor_user_id IS NOT NULL)
ORDER BY n.submitted_at;
```

Run it again when all old pods are gone. Do not empty `audit_log` while forms are waiting, or
those that were submitted later can no longer be approved.

#### Before: find who loses access

This query only reads:

```sql
WITH needed(code, kind) AS (VALUES
    ('lir:requests:approve', 'decision'),
    ('lir:requests:reject', 'decision'),
    ('lir:allocations:return-confirm', 'decision'),
    ('lir:allocations:arin-retry', 'decision'),
    ('nicreg:requests:approve', 'decision'),
    ('nicreg:requests:reject', 'decision'),
    ('inventory:organizations:update', 'change'),
    ('inventory:sites:update', 'change'),
    -- Here a limited role for exactly this capability comes before a wider one.
    ('inventory:sites:create', 'exact first'),
    ('lir:requests:create', 'exact first')
),
scopes AS (
    SELECT assignment_id,
           bool_or(scope_type::text = 'global') AS is_global,
           bool_or(scope_type::text <> 'global' AND COALESCE(target_id, '') = '') AS no_target,
           bool_or(CASE WHEN scope_type::text IN ('organization', 'enclave', 'classification') THEN COALESCE(target_id, '') <> ''
                        ELSE COALESCE(target_id, '') ~* '^([0-9a-f]{32}|(urn:uuid:)?[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|\{[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\})$' END) AS counts
    FROM role_scopes GROUP BY assignment_id
),
grants(who, user_id, role_id, unlimited, counts, broken) AS (
    SELECT 'user ' || u.email, u.id, ur.role_id, COALESCE(s.is_global, true), COALESCE(s.is_global OR s.counts, true),
           CASE WHEN s.no_target AND NOT s.is_global THEN
                r.name || CASE WHEN s.counts THEN ': only its other limits' ELSE ': nothing left' END END
    FROM user_roles ur
    JOIN users u ON u.id = ur.user_id AND u.is_active
    JOIN roles r ON r.id = ur.role_id
    LEFT JOIN scopes s ON s.assignment_id = ur.id
    UNION ALL
    SELECT 'identity provider role ' || m.idp_role, NULL, m.dcim_role_id,
           COALESCE(m.scope_dimension::text = 'global', COALESCE(m.scope_target, '') = ''), true, NULL
    FROM oidc_role_mappings m
),
role_codes AS (
    SELECT DISTINCT r.id AS role_id, n.*, CASE c.pattern WHEN n.code THEN 1 WHEN '*' THEN 2 ELSE 3 END AS place
    FROM roles r
    CROSS JOIN LATERAL jsonb_array_elements_text(r.permission_codes::jsonb) c(pattern)
    CROSS JOIN LATERAL string_to_array(c.pattern, ':') p(part)
    JOIN needed n ON c.pattern = '*'
        OR (cardinality(p.part) = 3 AND p.part[1] IN ('*', split_part(n.code, ':', 1))
            AND p.part[2] IN ('*', split_part(n.code, ':', 2)) AND p.part[3] IN ('*', split_part(n.code, ':', 3)))
),
ranked AS (
    SELECT g.who, c.code, c.kind, g.unlimited, x.place, min(x.place) OVER (PARTITION BY g.who, c.code) AS first_place
    FROM grants g JOIN role_codes c USING (role_id)
    CROSS JOIN LATERAL (SELECT CASE WHEN c.kind <> 'exact first' OR g.user_id IS NULL THEN 0
                                    WHEN g.counts THEN c.place ELSE 9 END) x(place)
),
limited AS (
    SELECT who, code, kind FROM ranked
    WHERE place = first_place
    GROUP BY who, code, kind
    HAVING NOT bool_or(unlimited)
),
result AS (
    SELECT w.who, w.roles_without_target,
           (SELECT string_agg(code, ', ' ORDER BY code) FROM limited l WHERE l.who = w.who AND kind = 'decision') AS decisions_lost,
           (SELECT string_agg(code, ', ' ORDER BY code) FROM limited l WHERE l.who = w.who AND kind <> 'decision') AS changes_limited,
           (SELECT string_agg(t.name, ', ' ORDER BY t.name) FROM api_tokens t
            WHERE t.owner_user_id = w.user_id AND NOT t.revoked
              AND (t.expires_at IS NULL OR t.expires_at > now())) AS api_tokens
    FROM (SELECT who, user_id, string_agg(broken, ', ' ORDER BY broken) AS roles_without_target
          FROM grants GROUP BY who, user_id) w
)
SELECT * FROM result
WHERE roles_without_target IS NOT NULL OR decisions_lost IS NOT NULL OR changes_limited IS NOT NULL
ORDER BY who;
```

Each row is an active user with directly assigned roles, or an identity provider role
that is mapped to DCIM roles. Everyone who creates API tokens with a `scope_json` is
affected too; the query cannot show that.

| Column | Meaning |
|---|---|
| `roles_without_target` | Assigned roles that have a scope without a target. `nothing left`: the role gives no access anymore. `only its other limits`: it is limited to the scopes that have a target, which [must be valid](#assignments-to-correct) |
| `decisions_lost` | Decisions that this user can no longer make |
| `changes_limited` | `inventory:organizations:update`: no longer the name and ARIN handle. `inventory:sites:update`: no longer the organization of a site. `inventory:sites:create`: only in regions of the scope, without an organization. `lir:requests:create`: names only sites in the scope |
| `api_tokens` | Usable API tokens of this user. They lose the same, as far as they have the capabilities |

- `decisions_lost` and `changes_limited` also show what was limited before. If a tenant
  has a decision capability, take it out of the role: it does nothing there anymore.
- Someone with directly assigned and identity provider roles gets the access of both
  rows together.
- For `inventory:sites:create` and `lir:requests:create`, a directly assigned limited role
  counts even if the user also has a wider role without a scope, such as `*`. Remove the
  limited role if it is not wanted.
- Every organization that requests space is normally listed with `lir:requests:create`.
  That is as intended. Look for people who request space for sites outside their scope.

For everyone who must keep access:

1. **NIC staff who decide:** have an unlimited administrator assign them a role with the
   capabilities and no scope.
2. **Roles without a target:** remove the assignment and create it again with the right
   target, or without a scope if it is meant to be unlimited. See
   [Assignments to correct](#assignments-to-correct).
3. Run both queries again.

#### Before: find who gains access

This query only reads:

```sql
WITH decisions(code) AS (VALUES
    ('lir:requests:approve'), ('lir:requests:reject'),
    ('lir:allocations:return-confirm'), ('lir:allocations:arin-retry'),
    ('nicreg:requests:approve'), ('nicreg:requests:reject')
),
scopes AS (
    SELECT assignment_id,
           bool_or(scope_type::text = 'global') AS is_global,
           bool_or(scope_type::text <> 'global' AND COALESCE(target_id, '') = '') AS no_target,
           bool_or(CASE WHEN scope_type::text IN ('organization', 'enclave', 'classification') THEN COALESCE(target_id, '') <> ''
                        ELSE COALESCE(target_id, '') ~* '^([0-9a-f]{32}|(urn:uuid:)?[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|\{[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\})$' END) AS counts
    FROM role_scopes GROUP BY assignment_id
),
held AS (
    SELECT ur.user_id, c.pattern, string_to_array(c.pattern, ':') AS parts,
           bool_or(COALESCE(s.is_global OR s.no_target, true)) AS was_unlimited,
           bool_or(COALESCE(s.is_global, true)) AS unlimited,
           bool_or(COALESCE(s.is_global OR s.counts, true)) AS counts,
           string_agg(DISTINCT r.name, ', ') AS roles
    FROM user_roles ur
    JOIN roles r ON r.id = ur.role_id
    CROSS JOIN LATERAL jsonb_array_elements_text(r.permission_codes::jsonb) c(pattern)
    LEFT JOIN scopes s ON s.assignment_id = ur.id
    GROUP BY ur.user_id, c.pattern
),
gained AS (
    -- A limit without a valid target hid every wider role.
    SELECT n.user_id, CASE n.pattern WHEN '*' THEN w.pattern ELSE n.pattern END AS code, n.roles AS limited_by, w.roles AS wider
    FROM held n
    JOIN held w ON w.user_id = n.user_id AND w.pattern <> n.pattern AND w.counts
    WHERE NOT n.was_unlimited AND NOT n.counts
      AND n.pattern NOT IN (SELECT code FROM decisions)
      AND CASE WHEN n.pattern = '*' THEN w.pattern LIKE '%*%'
               ELSE n.pattern NOT LIKE '%*%' AND (w.pattern = '*' OR (cardinality(w.parts) = cardinality(n.parts)
                    AND NOT EXISTS (SELECT 1 FROM unnest(w.parts, n.parts) p(wide, narrow) WHERE wide NOT IN ('*', narrow)))) END
    UNION ALL
    -- Decisions: a limited role, of the capability itself or else of *, came before an unlimited one.
    SELECT n.user_id, d.code, n.roles, w.roles
    FROM decisions d
    JOIN held n ON n.pattern IN (d.code, '*') AND NOT n.was_unlimited
    JOIN held w ON w.user_id = n.user_id AND w.pattern <> n.pattern AND w.unlimited
        AND (w.pattern = '*' OR (cardinality(w.parts) = 3
             AND NOT EXISTS (SELECT 1 FROM unnest(w.parts, string_to_array(d.code, ':')) p(wide, narrow) WHERE wide NOT IN ('*', narrow))))
    WHERE n.pattern = d.code
       OR NOT EXISTS (SELECT 1 FROM held x WHERE x.user_id = n.user_id AND x.pattern = d.code)
)
SELECT 'user ' || u.email AS who,
       string_agg(DISTINCT g.code, ', ') AS capabilities,
       string_agg(DISTINCT g.limited_by, ', ') AS limited_roles,
       string_agg(DISTINCT g.wider, ', ') AS wider_roles,
       (SELECT string_agg(t.name, ', ' ORDER BY t.name) FROM api_tokens t
        WHERE t.owner_user_id = u.id AND NOT t.revoked
          AND (t.expires_at IS NULL OR t.expires_at > now())) AS api_tokens
FROM gained g
JOIN users u ON u.id = g.user_id AND u.is_active
GROUP BY u.id, u.email
ORDER BY who;
```

Each row is an active user with directly assigned roles. Identity provider roles never hid
one another, so none is listed. Someone who already has the wider access through an
identity provider role gains nothing.

| Column | Meaning |
|---|---|
| `capabilities` | What the user can do more widely after the upgrade. A pattern such as `inventory:*:*` stands for all its capabilities |
| `limited_roles` | The roles whose limit hid the wider access until now |
| `wider_roles` | The roles that apply after the upgrade, with their own limits if they have any |
| `api_tokens` | Usable API tokens of this user. They gain the same, as far as they have the capabilities |

If someone is meant to have only the narrow access, take the wider role away before you
upgrade. For a role with an invalid target, also
[correct the assignment](#assignments-to-correct).

#### Before: find API tokens with a `scope_json`

This lists API tokens that have a `scope_json`. They keep working, with all the access of
their owner that their capabilities allow. If a token was meant to be narrower, create a
new one for an owner whose roles are limited, and revoke the old one. It only reads:

```sql
SELECT t.name, u.email AS owner, t.scope_json::text AS scope_json, t.created_at, t.expires_at, t.last_used_at
FROM api_tokens t
JOIN users u ON u.id = t.owner_user_id
WHERE t.scope_json::jsonb NOT IN ('{}', '[]', 'null') AND NOT t.revoked
ORDER BY u.email, t.name;
```

#### After: check

1. Sign in as an administrator and open the Admin page.
2. Sign in as someone who decides on requests, and approve or reject one that
   someone else made, in `/lir/`.
3. If limited users could approve before, review `audit_log` for `lir.request.approve`,
   `lir.request.reject`, `lir.allocation.return-confirm`, `lir.allocation.arin.retry`,
   `nicreg.approve` and `nicreg.reject`.

Ask users to reload pages that were open during the upgrade; until then they show the old
buttons. After that, finch and wren show the decisions only to people with an unlimited role for them,
and do not offer to approve what the user made.
In finch, limited users no longer see **New site**, and see the name and ARIN handle of an
organization read-only. Three cases are left where finch offers an action that the API refuses:

- **New site**, for someone with an unlimited role and also a directly assigned limited
  role for exactly `inventory:sites:create`: 403.
- **Edit** of an organization or site that the user can see, but that their role for
  changes does not cover: 404 for an organization, 403 for a site.
- **Approve**, for a NIC form that the user submitted but someone else created: 403.

In finch, the buttons under **IPAM > Organizations** now follow
`inventory:organizations:create`, `inventory:organizations:update` and
`inventory:organizations:delete`, as the API does. Before, they followed
`ipam:subnets:create`. Some users therefore lose buttons that never worked for them, and
others get buttons for rights they already had.

Rolling back brings the wider access back.

### Upgrading to chart 0.7.0: only `lir` serves the LIR API

> [!WARNING]
> **Upgrade the chart first and the images second.** They have separate versions, and
> `global.image.tag` chooses the images. New images under chart 0.6.1 or older lose the
> LIR API wherever its calls go to `otter-go`, also through finch, and no check of the
> chart warns you. With the tag `latest`, a new pod can already pull the new images: set
> a fixed tag from before this change first.

`otter-go` no longer serves `/api/v1/lir`; it answers `404 page not found` there. There
is no schema change, and roles, sign-in and the LIR app stay the same. The chart refuses
to render if it sees that its values would lose the LIR API, and then nothing changes
on the cluster.

No site has run this version yet. The upgrade from 0.6.1, the way back and a refusal were
tried on a single-node k3s test cluster with Traefik and network policies on, but not
with ingress-nginx, in console mode or from an older chart.

Expect about 2 seconds of failed calls through finch in every Helm upgrade, also in each
of the two steps below. This is not new: finch has no readiness probe yet.

Find your case:

| Your installation | What happens | What to do |
|---|---|---|
| Default `ingress.hosts`, `allowFrom` set | Works | Nothing |
| Default `ingress.hosts`, network policies on, no `allowFrom` | Refused, as since 0.6.0 | [Set `allowFrom`](#name-the-ingress-controller) |
| Your own `ingress.hosts`, `/api/v1/lir` leads to `lir` | Works | Nothing |
| Your own `ingress.hosts`, any LIR route leads to `otter-go`, also through a wider path such as `/api` | Refused: "ingress.hosts sends /api/v1/lir to otter-go" | Change the lines as the message says; see [Your own ingress paths](#your-own-ingress-paths) |
| Your own `ingress.hosts`, only `/` to `finch` | Works: finch now passes the LIR API to `lir`. No `allowFrom` needed | Nothing |
| A path to `otter-go` that is not a valid Go regular expression, such as one with `(?!...)` | **Not refused.** After the upgrade, Helm prints a warning that names the path | [Check the route](#check-routes-that-the-chart-does-not-see) |
| Such a path to `lir` or finch, beside a path like `/api` to `otter-go` | Refused, even if LIR works there, because the chart cannot read the path | Add the line that the message names |
| `ingress.enabled=false`, or a proxy of your own | **The chart does not see your routes.** One that leads to `otter-go` or the Service `api` gives 404 | [Check the route](#check-routes-that-the-chart-does-not-see) |
| `lir.enabled=false`, LIR in use | Refused: "lir.enabled is false" | Set `lir.enabled=true`, and make sure the `dcim-lir` image can be pulled |
| `lir.enabled=false`, LIR not in use | Refused: "lir.enabled is false" | [Set `noLIR`](#installations-without-lir) |
| `lir` runs in another Helm release | Refused: "lir.enabled is false" | [Set `noLIR` and route to that release](#lir-in-another-helm-release) |
| `wren.upstreams.lir` names `otter-go` or `api` | Refused: "wren.upstreams.lir leads to otter-go" | Leave it empty |
| Scripts that call `<release>-otter-go` or `api` directly | 404 for `/api/v1/lir` | [Change the address](#scripts-that-call-otter-go-directly) |
| DCIM runs inside usg-ops-console | The LIR tool works as before. API clients that use `/t/dcim/api/v1/lir` get 404 | Give these clients another address, such as the DCIM one |
| Chart older than 0.6.0 | Mostly refused. `lir` and `wren` may start for the first time | Read the [notes for 0.6.0](#upgrading-to-chart-060-lir-has-its-own-service-and-web-app) too, then use the two steps below |
| Compose or raw manifests | Since the version with chart 0.6.0, finch there sends the LIR API to `lir` | Upgrade all images together. From an older version, LIR can give 404 or 502 until everything is replaced |

Use `-f` with your values file, not `--reuse-values`: that keeps the old chart's default
paths, which can lead to `otter-go`.

#### Upgrade in two steps

Step 1 moves all LIR calls to `lir` while `otter-go` can still answer them. Step 2 then
removes LIR from `otter-go`. In a single upgrade, new `otter-go` pods can run beside old
finch pods or ingress rules, and LIR calls can get 404 until those are replaced. Nothing
is saved then; the user repeats the action.

If the ARIN worker is on, set `arin.regrws.enabled` to `false` first and wait for the
current round to finish, as in [The ARIN worker](#the-arin-worker).

1. Upgrade to chart 0.7.0 with **the images you run now**, if they are from chart 0.6.0
   or newer:

   ```bash
   helm upgrade dcim deploy/helm/dcim -n dcim -f my-values.yaml \
     --set global.image.tag=<current tag>
   kubectl -n dcim rollout status deploy/dcim-lir
   kubectl -n dcim rollout status deploy/dcim-finch
   ```

   From an older version, including v0.3.0, use the images of
   [v0.6.1](https://github.com/192d-Wing/usg-dcim/releases/tag/v0.6.1), the last release
   in which `otter-go` serves the LIR API. Its image tag is the full commit,
   `bc18763b0ee09d3ff21378b88c705a282ae72f23`.
2. Open `/lir/` and look at **Pools** or **My requests**. Then
   [check the route](#before-find-out-which-service-answers): `lir` must be the service
   that logs the refused call. Do not go on while it is `otter-go`.
3. Upgrade again with the new tag, and make the
   [check for afterwards](#after-check-that-lir-answers):

   ```bash
   helm upgrade dcim deploy/helm/dcim -n dcim -f my-values.yaml \
     --set global.image.tag=<new tag>
   kubectl -n dcim rollout status deploy/dcim-otter-go
   ```

   Put the new tag into your values file too.
4. If you turned the ARIN worker off, set `arin.regrws.enabled` to `true` again.

#### Check routes that the chart does not see

Do this for every address that users or scripts use for LIR, and for paths that the chart
warns about. If such a path covers only some LIR calls, test one of those.

##### Before: find out which service answers

This needs images from chart 0.5.0 or newer, and a token whose user may create LIR pools
without a scope. The call tries to create a pool with a name that is one character too
long. The answer is 422, and nothing is saved:

```bash
curl -i https://<address>/api/v1/lir/pools \
  -H "Authorization: Bearer <token>" -H "Content-Type: application/json" \
  -d "{\"name\":\"$(printf '%0129d' 0)\",\"slug\":\"route-check\",\"ip_family\":4,\"min_prefix_length\":25,\"max_prefix_length\":30}"
for name in lir otter-go; do
  echo "== $name"
  kubectl -n dcim logs -l app.kubernetes.io/name=$name --since=5m --tail=-1 | grep request_failed
done
```

The service that logs `request_failed` with the route `/api/v1/lir/pools` is the one that
your route leads to. If it is `otter-go`, send `/api/v1/lir` to `<release>-lir`, port 8000,
or to finch. A route straight to `lir` also needs
[`allowFrom`](#name-the-ingress-controller) if network policies are on.

##### After: check that `lir` answers

Call the address without signing in:

```bash
curl -i https://<address>/api/v1/lir/pools
```

| Answer | Meaning |
|---|---|
| 401 | Right |
| 404 with the text `404 page not found` | The route still leads to `otter-go` |
| 502, 503 or 504 | `lir` is not ready, or a network policy blocks the way to it |

This says nothing while old images run: the old `otter-go` also answers 401.

#### Installations without LIR

The chart cannot tell whether `lir.enabled=false` means that LIR is not used, or that
`otter-go` served it. Look first whether there is LIR data:

```sql
SELECT (SELECT count(*) FROM lir_pools) AS pools,
       (SELECT count(*) FROM lir_requests) AS requests,
       (SELECT count(*) FROM lir_allocations) AS allocations;
```

Any number above 0 means that LIR was used here. Ask its users before you go on. If
nobody needs it, set:

```yaml
noLIR: true
lir:
  enabled: false
wren:
  enabled: false
```

The chart then leaves out the ingress paths to `lir` and `wren`, so you can keep the
default `ingress.hosts`. It refuses `noLIR` while `lir`, `wren` or `lir.worker` is
enabled. Data in the database stays.

#### LIR in another Helm release

The chart does not see other releases. If `lir` runs in one of its own:

1. In the release with `otter-go`, set `noLIR` as above, with `wren` off too. `wren`
   must then also run in the other release. The notes that Helm prints say that this
   installation has no LIR; they mean this release.
2. Send `/api/v1/lir` and `/lir` to the Services of the other release, with the
   ingress of that release or one of your own. The chart leads only to Services of its own
   release, and finch here no longer passes these paths on. If `otter-go` is off in the
   other release, its `ingress.hosts` must not name `otter-go`, as the default does.
3. In the other release, set `allowFrom` for `lir` and `wren` if network policies are on.
4. [Check the route](#check-routes-that-the-chart-does-not-see) before and after.

#### Scripts that call `otter-go` directly

Scripts and proxies inside the cluster that call `/api/v1/lir` on `<release>-otter-go` or
on the Service `api` must call `<release>-lir`, port 8000, instead. The credentials stay
the same. If network policies are on, add their pods to `lir.allowFrom`. Everything
else, including `/api/v1/organizations`, stays on `otter-go`.

#### Going back to chart 0.6.1 or older

**Go back with the images first and the chart second.** In the wrong order, the old chart
runs with the new images, and LIR gives 404 wherever its calls go to `otter-go`. This
lasts until the old images are back.

1. If the ARIN worker is on, turn it off as in [Rolling back](#rolling-back).
2. Go back to the old images and keep chart 0.7.0. After an upgrade in two steps, this is
   the revision of step 1:

   ```bash
   helm history -n dcim dcim
   helm rollback -n dcim dcim <revision of step 1>
   kubectl -n dcim rollout status deploy/dcim-otter-go
   ```

   After an upgrade in one step, run `helm upgrade` with chart 0.7.0 and the old tag
   instead. The old images must be from chart 0.6.0 or newer.
3. Go back to the last revision before chart 0.7.0:
   `helm rollback -n dcim dcim <revision>`.

If you go straight to the old revision, LIR calls can get 404 until all pods are
replaced. On the test cluster, with LIR reached through finch, this took about 20 seconds
each time. With the images first there were no 404s, only about 2 seconds of other errors
in each step. A rollback brings back old images only if each release had its own tag. If
both used `latest`, you get the old chart with the new images, as in the wrong order: set
the old tag with `helm upgrade`.

Chart 0.7.0 has no schema change to undo, and data entered with the new version stays. Newer
images do have one; see
[A returned block no longer belongs to the tenant](#going-back-after-this-upgrade).

### Upgrading to chart 0.6.1: limited users see only their organizations

**Security fix; some users lose access.** Until this release, every signed-in user
could read all organizations with their contacts, and limited administrators could
change LIR pools, which all organizations share. There is no schema change.

"Limited" means that the role was given with a scope: an organization, site, region,
site group, fabric, enclave or classification. A directly assigned role whose scope has
no target gives access to nothing in current images; in older ones it was
[unlimited](#upgrading-only-unlimited-grants-decide-and-a-scope-needs-a-target). The
queries below show what applies in current images. From this release:

- **LIR pools:** creating, changing or deleting a pool, and attaching or detaching its
  supernets, needs the capability without a scope. Limited administrators can still
  view pools, but their changes get 403.
- **Seeing organizations:** users see an organization only if one of their roles has a
  capability from the list below and covers that organization. Others are missing from
  lists and totals, and opening one by its ID gives 404.
- **Changing organizations:** limited administrators can change only their own.
  Creating or deleting one needs the capability without a scope.

Any one of these capabilities is enough. Without a scope it shows all organizations;
limited to organizations, it shows those:

- `inventory:organizations:read`, `inventory:organizations:update`
- `lir:requests:create`, `lir:requests:read`, `lir:allocations:read`
- `nicreg:requests:create`, `nicreg:requests:read`
- `routing:asns:read`
- `admin:users:update`

Users who have none of them, or who are limited only by something other than an
organization, see no organizations. An API token follows the same rules, with its own
capabilities and the scopes of its owner's directly assigned roles.

#### Before: find who is affected

Run this query on the DCIM database. It only reads:

<!-- limited-access-query:start -->
```sql
WITH needed(code, is_pool, is_view, is_org_change) AS (VALUES
    ('lir:pools:create', true, false, false),
    ('lir:pools:update', true, false, false),
    ('lir:pools:delete', true, false, false),
    ('inventory:organizations:create', false, false, true),
    ('inventory:organizations:update', false, true, true),
    ('inventory:organizations:delete', false, false, true),
    ('inventory:organizations:read', false, true, false),
    ('lir:requests:create', false, true, false),
    ('lir:requests:read', false, true, false),
    ('lir:allocations:read', false, true, false),
    ('nicreg:requests:create', false, true, false),
    ('nicreg:requests:read', false, true, false),
    ('routing:asns:read', false, true, false),
    ('admin:users:update', false, true, false)
),
scopes AS (
    SELECT s.assignment_id,
           bool_or(s.scope_type::text = 'global') AS is_global,
           array_agg(o.name::text) FILTER (WHERE o.id IS NOT NULL) AS own
    FROM role_scopes s
    LEFT JOIN organizations o ON s.scope_type::text = 'organization' AND o.id =
        CASE WHEN s.target_id ~* '^([0-9a-f]{32}|(urn:uuid:)?[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|\{[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\})$'
             THEN replace(lower(s.target_id), 'urn:uuid:', '')::uuid END
    GROUP BY s.assignment_id
),
grants(who, role_id, unlimited, own) AS (
    SELECT 'user ' || u.email, ur.role_id, COALESCE(s.is_global, true), s.own
    FROM user_roles ur
    JOIN users u ON u.id = ur.user_id AND u.is_active
    LEFT JOIN scopes s ON s.assignment_id = ur.id
    UNION ALL
    SELECT 'identity provider role ' || m.idp_role, m.dcim_role_id,
           COALESCE(m.scope_dimension::text = 'global', COALESCE(m.scope_target, '') = ''),
           ARRAY(SELECT min(o.name)::text FROM organizations o
                 WHERE m.scope_dimension::text = 'organization'
                   AND (o.name = m.scope_target OR o.id::text = lower(m.scope_target))
                 HAVING count(*) = 1)
    FROM oidc_role_mappings m
),
role_codes AS (
    SELECT DISTINCT r.id AS role_id, n.*
    FROM roles r
    CROSS JOIN LATERAL jsonb_array_elements_text(r.permission_codes::jsonb) c(pattern)
    CROSS JOIN LATERAL string_to_array(c.pattern, ':') p(part)
    JOIN needed n ON c.pattern = '*'
        OR (cardinality(p.part) = 3 AND p.part[1] IN ('*', split_part(n.code, ':', 1))
            AND p.part[2] IN ('*', split_part(n.code, ':', 2)) AND p.part[3] IN ('*', split_part(n.code, ':', 3)))
    WHERE r.id IN (SELECT role_id FROM grants)
),
held AS (
    SELECT g.who, c.code, c.is_pool, c.is_view, c.is_org_change,
           bool_or(g.unlimited) AS unlimited
    FROM grants g JOIN role_codes c USING (role_id)
    GROUP BY g.who, c.code, c.is_pool, c.is_view, c.is_org_change
),
summary AS (
    SELECT who,
           string_agg(code, ', ' ORDER BY code) FILTER (WHERE is_pool AND NOT unlimited) AS pools_lost,
           string_agg(code, ', ' ORDER BY code) FILTER (WHERE is_org_change AND NOT unlimited) AS org_changes_limited,
           bool_or(is_view AND unlimited) AS sees_all
    FROM held GROUP BY who
),
visible AS (
    SELECT g.who, 'only: ' || string_agg(DISTINCT o.name, ', ') AS names
    FROM grants g CROSS JOIN LATERAL unnest(g.own) o(name)
    WHERE g.role_id IN (SELECT role_id FROM role_codes WHERE is_view)
    GROUP BY g.who
),
result AS (
    SELECT w.who, s.pools_lost AS pool_changes_lost, s.org_changes_limited AS organization_changes_limited,
           CASE WHEN s.sees_all THEN 'all' ELSE COALESCE(v.names, 'NONE') END AS organizations_seen
    FROM (SELECT DISTINCT who FROM grants) w
    LEFT JOIN summary s USING (who)
    LEFT JOIN visible v USING (who)
)
SELECT * FROM result
WHERE pool_changes_lost IS NOT NULL OR organization_changes_limited IS NOT NULL OR organizations_seen <> 'all'
ORDER BY who;
```
<!-- limited-access-query:end -->

Each row is an active user with directly assigned roles, or an identity provider role
that is mapped to DCIM roles. It means that they lose access.

| Column | Meaning |
|---|---|
| `pool_changes_lost` | Pool changes that stop working. Empty: none |
| `organization_changes_limited` | `update` works only for their own organizations; `create` and `delete` stop working. Empty: no change |
| `organizations_seen` | `all`, `only:` with names, or `NONE` |

- `NONE` is right for users who do not work with organizations. If someone should see
  one, [check how their role is limited](#assignments-to-correct).
- Whoever has any one of the nine capabilities without a scope still sees every
  organization with its contacts. If they lose nothing, they are not in the result.
  Check who has `routing:asns:read`, and limit those roles if that is not wanted.
- DCIM does not store who holds an identity provider role. Someone with both kinds of
  role gets the access of both rows together.
- Users without any role are not listed. They see no organizations.
- Someone whose roles are limited to different organizations can see fewer than the
  query lists. Sign in as such a user after the upgrade to check.
- API tokens are not listed. Check the ones that read organizations or change pools.

Before you upgrade:

1. Make sure that at least one active administrator can change pools without a scope,
   for example with `*`. The query does not list administrators who lose nothing; the
   one for [admin records](#upgrading-limited-administrators-can-no-longer-change-admin-records)
   shows who holds `*`, and whether it is limited.
2. For everyone who must keep changing pools, have an unlimited administrator assign a
   role with the `lir:pools` capabilities and no scope.
3. Correct assignments as described next, then run the query again.

#### Assignments to correct

This lists directly assigned roles whose scope does not work as intended, also those of
inactive users. It only reads:

```sql
SELECT u.email, r.name AS dcim_role, s.scope_type, s.target_id AS current_target, o.id AS organization_id,
       CASE WHEN COALESCE(s.target_id, '') = '' THEN 'no target: matches nothing'
            ELSE 'not the ID of an organization: matches nothing' END AS problem
FROM role_scopes s
JOIN user_roles ur ON ur.id = s.assignment_id
JOIN users u ON u.id = ur.user_id
JOIN roles r ON r.id = ur.role_id
LEFT JOIN organizations o ON s.scope_type::text = 'organization' AND o.name = s.target_id
WHERE (s.scope_type::text <> 'global' AND COALESCE(s.target_id, '') = '')
   OR (s.scope_type::text = 'organization' AND NOT EXISTS (
       SELECT 1 FROM organizations x WHERE x.id =
           CASE WHEN s.target_id ~* '^([0-9a-f]{32}|(urn:uuid:)?[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|\{[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\})$'
                THEN replace(lower(s.target_id), 'urn:uuid:', '')::uuid END))
ORDER BY u.email, r.name;
```

The column `problem` shows one of two things:

- **Not the ID of an organization.** The scope matches nothing, so it shows no
  organizations and allows no LIR requests. Often it holds the name instead of the ID;
  `organization_id` is then the right one. If that column is empty, no organization has
  exactly that name: find the right one first.
- **No target.** The scope matches nothing, whatever its type. If the assignment has no
  other scope, the role gives no access. Decide what it should be limited to.

You can correct assignments before the upgrade:

1. Note the role and all its scopes. A user can hold a role only once, so the old
   assignment has to go first.
2. On the Admin page, under **Users**, choose **Roles** for the user and remove the
   assignment. The user is without that role until the next step is done.
3. Assign the role again with all its scopes, each with a target. For an organization,
   the target must be the ID, not the name.
4. Check that the new assignment shows its scopes. Without one it is unlimited.

IDs in braces, with `urn:uuid:` in front or without hyphens work and need no correction.
The query for [role assignments](#upgrading-role-assignments-need-a-valid-target) also
finds limits to a region, site, site group or fabric that match nothing.

The ID also covers the sites linked to that organization, for whatever else the role
allows. Identity provider role mappings accept a name or an ID, so they need no change.

#### Upgrade and check

1. Save the current owners of ASNs. The audit log does not record old values:

   ```sql
   SELECT id, asn, name, organization_id FROM bgp_asns WHERE organization_id IS NOT NULL ORDER BY asn;
   ```

2. If the ARIN worker is on, set `arin.regrws.enabled` to `false` and wait for the current
   round to finish, as in [The ARIN worker](#the-arin-worker). Only the Helm chart
   installs this worker.
3. Upgrade all DCIM images together:

   - **Helm:** also set `global.image.tag` to the new images; the chart version does not
     choose them. Then wait until all API pods are new:

     ```bash
     kubectl -n dcim rollout status deploy/dcim-otter-go
     ```

   - **Compose:** run this from the new source. The second command is needed because
     finch's nginx keeps the address of the old `api` container:

     ```bash
     podman compose -f deploy/docker/docker-compose.yml --profile app up -d --build
     podman compose -f deploy/docker/docker-compose.yml --profile app exec finch nginx -s reload
     ```

   - **Raw manifests:** build and load the images as in
     [deploy/k8s/README.md](../deploy/k8s/README.md#2-build-the-images), then restart:

     ```bash
     kubectl -n dcim rollout restart deploy/api deploy/lir deploy/wren deploy/finch
     kubectl -n dcim rollout status deploy/api
     ```

4. When the API is new everywhere, ask users to reload open DCIM pages. The ASN form of
   an older page tries to clear an owner that the user cannot see. The new API refuses
   that with 409 and saves nothing. An old API pod that is still running does not refuse
   it.
5. Run the query of step 1 again and compare. If an owner is missing by mistake, an
   unlimited administrator can set it again in the ASN form.
6. If you turned the ARIN worker off in step 2, set `arin.regrws.enabled` to `true` again.

A limited user cannot clear an owner they cannot see on purpose either. An unlimited
administrator can. The same holds for a user or token that can edit ASNs but has none of
the nine capabilities: to clear an owner, it also needs one of them, such as
`routing:asns:read`, without a scope or for that organization. Only clearing is refused:
replacing such an owner, or deleting the ASN, still works.

Then check:

1. Sign in as an unlimited administrator. All organizations are listed, and `/lir/`
   offers **New pool** under **Pools**.
2. Sign in as a user limited to one organization who may request space. **Request
   space** in `/lir/` offers only that organization.
3. If limited administrators could change pools or organizations before, review
   `audit_log` for their `lir.pool.*` and `organization.*` actions.

#### Changed answers for API clients

"Hidden" is an organization that the caller may not see. Paths are under `/api/v1`.

| Call | Before | Now |
|---|---|---|
| `GET /organizations` | All organizations; `items` is `null` if there are none | Only those the caller may see, and `total` counts only them. If there are none: 200, `items` is `[]` and `total` is 0 |
| `GET /organizations/{id}`, hidden | 200 | 404, as for one that does not exist |
| `PATCH /organizations/{id}`, outside the caller's scope | 200 | 404, as for one that does not exist |
| `POST /organizations`, `DELETE /organizations/{id}`, limited caller | Allowed | 403, also for their own organization |
| Changing LIR pools, limited caller | Allowed | 403 |
| `PATCH /bgp/asns/{id}` that clears a hidden owner | 200 | 409; nothing is saved |
| `GET /auth/me` | | New field `unlimited_capabilities`: the entries of `capabilities` held without a scope |

**An empty list does not mean that no organizations exist.** A token without any of the
nine capabilities gets 200 and an empty list, not 403. A job that copies the list must
not delete its copies because of that. In the same way, 404 does not prove that an
organization was deleted.

#### Going back to chart 0.6.0

If the ARIN worker is on, first turn it off as in [Rolling back](#rolling-back). Then run
`helm history -n dcim dcim` and `helm rollback -n dcim dcim <revision>`. This brings back
the old images only if each release has its own image tag, not `latest`. With Compose or
the raw manifests, build the old version again and repeat step 3 of the upgrade.

There is no schema change to undo, and corrected assignments keep working. The wider
access returns.

A rollback does not bring back ASN owners that were cleared through an old page. The
older API does not refuse such a change, so ask users to reload open pages again, and
compare the owners as in the upgrade.

### Upgrading to chart 0.6.0: LIR has its own service and web app

The LIR screens are no longer part of finch. LIR is now a web app of its own,
`wren`, at `/lir/`. By default the ingress also sends the LIR API to the `lir`
service. There is no schema change. Find your case:

| Your installation | What happens | What to do |
|---|---|---|
| Default `ingress.hosts`, `networkPolicy.enabled` is true | The chart refuses to render until it knows your ingress controller. Nothing changes on the cluster | [Set `allowFrom`](#name-the-ingress-controller) |
| `wren.enabled=false` | **Users have no LIR screens.** The API still works | Set `wren.enabled=true`, and make sure the `dcim-wren` image can be pulled |
| Default `ingress.hosts`, `lir` or `wren` disabled | The chart refuses to render | Enable it. To leave one out, see [Your own ingress paths](#your-own-ingress-paths) |
| Your own `ingress.hosts` | Works without a change in 0.6.0 and 0.6.1: finch passes `/lir` on to `wren` | [Change the paths](#your-own-ingress-paths). Chart 0.7.0 refuses paths that send the LIR API to `otter-go` |
| `ingress.enabled=false` | The chart does not know your routes. `/lir` works if your route leads to finch | Send `/api/v1/lir` to `<release>-lir` and `/lir` to `<release>-wren`, port 8000, and [set `allowFrom`](#name-the-ingress-controller). Never send `/t/lir` there |
| DCIM runs inside usg-ops-console | **finch there has no LIR screens.** Its "Open LIR" button opens the console tool `lir`, and does nothing until the console has one | Before you upgrade, read [LIR in the console](#lir-in-the-console) |
| Chart older than 0.4.0 | `lir` and `wren` start for the first time. LIR gives 502 or 503 until they are ready | Upgrade to 0.4.0 or 0.5.0 first. If you go to 0.7.0, use [its two steps](#upgrade-in-two-steps) instead |

Also read the [notes for 0.5.0](#upgrading-to-chart-050-source-addresses-and-api-answers)
if you skip that version: they cover sites behind two proxies and changed answers of
the API.

Afterwards, sign in, open `/lir/` and look at **Pools** or **My requests**. A few
requests can fail while pods are replaced. A finch page that was open during the
upgrade may need a reload.

#### Name the ingress controller

With network policies on, `lir` and `wren` accept direct connections only from this
release's own pods that need them and from the peers you name. Set the namespace your
ingress controller runs in:

```yaml
lir:
  allowFrom:
    - namespaceSelector:
        matchLabels: { kubernetes.io/metadata.name: ingress-nginx }
wren:
  allowFrom:
    - namespaceSelector:
        matchLabels: { kubernetes.io/metadata.name: ingress-nginx }
```

- If your values file already has a `lir:` or `wren:` block, put `allowFrom` inside
  it. A second block replaces the first, with all its settings.
- If you do not know the namespace, use `- namespaceSelector: {}`. It admits every
  pod in the cluster, as the policy of `otter-go` does.
- `allowFrom` limits direct connections only. finch accepts every pod in the cluster and
  passes LIR calls on, since chart 0.7.0 also those of the API. `lir` checks the
  credentials and rights of every call.
- The chart checks only that a peer is named, not that it is the right one. With a
  wrong namespace, LIR does not answer.

#### Your own ingress paths

Helm replaces lists, so if you set `ingress.hosts`, you do not get new default paths.
Only `lir` serves the LIR API since chart 0.7.0. If a host sends `/api` to `otter-go`, it
also needs these two lines, in place of older ones for the same paths, and `allowFrom` as
above:

```yaml
        - { path: /api/v1/lir, pathType: Prefix, backend: lir }
        - { path: /lir,        pathType: Prefix, backend: wren }
```

If a longer regular expression leads to `otter-go`, such as `/api(/|$)(.*)`, the first line
is not enough. Use the one that the chart prints when it refuses. It assumes that the
longest path wins, as in ingress-nginx; another controller may need another line.

A host that sends everything to finch needs neither line: finch passes both paths on.

To disable only `wren`, copy the whole `ingress.hosts` list from the chart's
`values.yaml` and remove `/lir`. Without `lir` there is no LIR API; to run without LIR,
set [`noLIR`](#installations-without-lir).

#### LIR in the console

Users who open DCIM inside usg-ops-console have no LIR screens until the console has
a tool named `lir`. If they need LIR there, keep them on the previous version until
that is done, or have them open `/lir/` on the DCIM address, if they can sign in to
DCIM itself.

To set it up:

1. In the console, add a tool with the id `lir` that leads to `/t/lir/` on `wren`.
   Its gateway must set the framing policy ([LIR-15](compliance/POAM.md#open-entries)).
2. Add the gateway to `wren.allowFrom`, if network policies are on.
3. Set `global.config.console.lirToolId: lir` and upgrade.
4. Test it, including a change of user. It has only been tested against a stand-in
   for the console.

#### Going back to chart 0.5.0 or older

1. If you set `global.config.console.lirToolId` and go back to 0.4.0, clear it and
   upgrade first. The LIR app of 0.4.0 does not check for a change of user.
2. If the ARIN worker is on, turn it off as in [Rolling back](#rolling-back).
3. Run `helm history -n dcim dcim`, then `helm rollback -n dcim dcim <revision>`. Always name the
   revision.

This also restores the old values and paths, and finch has its LIR screens again.
Data entered with the new version stays. Users with `/lir/...` open should load
`/lir/` again.

### Upgrading to chart 0.5.0: source addresses and API answers

There is no schema change.

#### Sites behind two proxies: check the source address

`otter-go` and `lir` use the source address of a request to limit sign-in attempts
and to fill `actor_ip` in `audit_log`. They now take it from the last entry of
`X-Forwarded-For`, which is what the nearest proxy saw. They no longer read
`True-Client-IP` and `X-Real-IP`.

Behind one ingress controller, nothing needs to be set. If another load balancer or
proxy stands in front of it, every user may now appear with that proxy's address.
Everyone who tries to sign in to the same account then shares one limit of 10
attempts in 15 minutes, and audit rows do not show who tried.

**After the upgrade, check it.** From a normal client, sign in once with a wrong
password, then run:

```sql
SELECT occurred_at, actor_ip FROM audit_log
WHERE action = 'auth.login' AND NOT success
ORDER BY occurred_at DESC LIMIT 5;
```

If `actor_ip` is the address of a proxy and not of that client, list your proxies
and upgrade again:

```yaml
global:
  config:
    trustedProxies: ["192.0.2.10/32", "192.0.2.11/32"]
```

| Value | Source address used |
|---|---|
| `[]` (default) | The last entry of `X-Forwarded-For`; without a valid one, the TCP peer |
| A list of networks | The TCP peer, if it is not in the list. Otherwise the first entry of `X-Forwarded-For`, from the right, that is not in the list |
| `["none"]` | Always the TCP peer |

- **List only the proxies' own addresses**, as the next one sees them, starting with
  the ingress controller. Never list a network that carries other traffic, such as
  the pod network: a listed address is skipped, and the client may have written the
  entry before it.
- If the ingress controller has no fixed address, leave the list empty and set up
  the controller so that the last entry it sends is the client.
- Write each entry as a network, such as `192.0.2.10/32`. With an invalid entry the
  new pods log `trusted_proxies_invalid` and do not start; the old ones keep running.
- At startup both services log `client_address` with the rule in use.
- Without a list, callers inside the cluster that reach the API directly are trusted
  to name their address ([LIR-08](compliance/POAM.md#open-entries)).

#### API clients: changed answers

These apply to the whole API of `otter-go` and to `lir`. Clients should go by the
status, not the text.

| Case | Before | Now |
|---|---|---|
| A value is longer than its field allows | 500 | 422 `a value is longer than allowed` |
| A text contains a character that cannot be stored, such as NUL | 500 | 422 `a value contains a character that cannot be stored` |
| The database refuses a value for another reason | 500 | 422 `a value is not allowed here` |
| A record with the same values exists | 409 with database text | 409 `a record with these values already exists` |
| A related record is missing or still in use | 409 with database text | 409 `a related record is missing, or other records still refer to this one` |
| Request body over the limit, in `otter-go` | No limit | 413 `request body is larger than 1 MiB`, or `16 MiB`; see below |
| Optional body sent without a length (chunked) | Ignored | Used. If it is not valid JSON: 400 `bad request body` |
| Deleting a LIR pool that requests or allocations refer to | 409; its source blocks could be detached all the same | 409 `pool cannot be deleted: requests or allocations refer to it; disable it instead`; nothing changes |

- **The limit is 1 MiB, and 16 MiB for these calls:** `POST` to
  `/ingest/telemetry`, `/inventory/assets/bulk`, `/ipam/subnets/bulk`,
  `/ipam/addresses/bulk`, `/dns/zones/{id}/import`,
  `/dns/blocklists/{id}/entries/bulk` and `/ipam/dhcp/servers/{id}/scopes`, and
  `PATCH /ipam/dhcp/scopes/{id}`, all under `/api/v1`. A proxy in front can have a
  lower limit; finch's nginx accepts 1 MiB. Split larger imports.
- Optional bodies are those of LIR approve, cancel and return-confirm, and of the
  approve, reject and cancel calls for NIC registrations.
- `otter-go` now closes a connection if the whole request has not arrived within 40
  seconds, as `lir` already did. A request already ended after 30 seconds before, so
  no upload that used to work is cut off.
- Import calls still report errors per row, with their old texts.
- LIR lists have a fixed order for rows with the same time, so paging neither
  repeats nor skips them.

#### Logs

`otter-go` and `lir` now write all their log lines as JSON to stdout. Some went to
stderr as plain text before. The database error behind a fixed answer is in the line
`request_failed`, with the request id, method and route, but without the refused
values. A client can choose the id by sending `X-Request-Id`.

#### Going back to chart 0.4.0

Use the revision number, as in [Rolling back](#rolling-back). Older versions ignore
`trustedProxies` and find the source address the old way. If you had set
`global.config.console.lirToolId`, clear it before you go back to chart 0.4.0, whose
LIR app does not check for a change of user.

### LIR service and web app

`lir` serves the LIR API, and `wren` the LIR web app at `/lir/`. The default ingress
sends `/api/v1/lir` to `lir` and `/lir` to `wren`. Where `/lir` leads to finch
instead, finch passes it on to `wren`, and the LIR API to `lir`. No other service has
the LIR API; [chart 0.7.0](#upgrading-to-chart-070-only-lir-serves-the-lir-api) removed it
from `otter-go`. See
[ARCHITECTURE.md](ARCHITECTURE.md#lir-service-and-web-app).

Both are on by default, so the images `dcim-lir` and `dcim-wren` must be in your
registry under the tag you deploy. **Without `lir` there is no LIR API, and without `wren` there
are no LIR screens.** To leave out both, set [`noLIR`](#installations-without-lir); to
leave out only `wren`, see [Your own ingress paths](#your-own-ingress-paths).

| Value | Default | Meaning |
|---|---|---|
| `noLIR` | `false` | This installation does not use LIR. Needs `lir`, `wren` and `lir.worker` off; see [Installations without LIR](#installations-without-lir) |
| `lir.postgresql.dsn`, `lir.postgresql.existingSecret` | empty | Database login for `lir`. Empty uses `global.postgresql.dsn` |
| `lir.postgresql.maxConns` | 5 | Connections per pod for requests; the readiness check uses one more |
| `lir.allowFrom`, `wren.allowFrom` | `[]` | NetworkPolicy peers that may connect directly. `lir` always accepts this release's `wren` and finch, and `wren` its finch. finch accepts every pod in the cluster, so this does not limit who can reach them through finch. **Required** for an ingress path to `lir` or `wren` while network policies are on; see [Name the ingress controller](#name-the-ingress-controller) |
| `lir.worker.*` | off | See [The ARIN worker](#the-arin-worker) |
| `global.config.trustedProxies` | `[]` | Which proxies may name the source address, for `otter-go` and `lir` together. See [above](#sites-behind-two-proxies-check-the-source-address) |
| `global.config.console.*` | mode `standalone` | Sign-in through usg-ops-console, for `otter-go` and `lir` together |
| `global.config.console.lirToolId` | empty | The LIR app's tool id in the console. Set, `otter-go` accepts it on the five calls the app needs. Use `lir`: the button in finch opens the tool with that id. **Leave empty until the console is ready**, see below |

- `lir` needs `global.config.jwtSecret`, unless the console mode is `console`.
  The chart refuses to render without it.
- **Never expose `/t/lir/`.** That page is for the console gateway, which must set
  the framing policy. The chart refuses ingress paths to `wren` other than `/lir`.
- **The LIR app inside the console needs preparation**; see
  [LIR in the console](#lir-in-the-console) and the known limits in the
  [wren README](../packages/wren/README.md#known-limits). Signing in to DCIM itself
  through the console is not affected.

To check `lir` after an upgrade, call it directly. It must answer 200:

```bash
kubectl -n dcim port-forward svc/dcim-lir 8002:8000
curl -H "Authorization: Bearer <token>" http://localhost:8002/api/v1/lir/pools
```

#### Database connections

At the defaults, `lir` adds up to 12 connections, 18 during a rolling update, and
4 more with the ARIN worker. A pod that is still stopping can add up to 6 for a
few seconds.

`maxConns` applies only to a `postgres://` or `postgresql://` URL that does not
set `pool_max_conns` itself. For a DSN from `existingSecret`, or one in the form
`host=... user=...`, add `pool_max_conns` to the DSN. Otherwise each pod may open
as many connections as its node has CPUs, and at least 4.

#### Restricted database roles

By default `lir` and `lir-worker` use the same database login as `otter-go`, which
owns the tables. To give each only the rights it needs, create the roles
`dcim_lir` and `dcim_lir_worker`. The chart never does this.

1. After the migrations, as the table owner with the right to create roles, using
   a `postgres://` DSN:

   ```bash
   psql "$DCIM_POSTGRES_DSN" -v ON_ERROR_STOP=1 -f packages/otter-go/db/roles/lir-role.sql
   ```

2. In `psql`, set the passwords with `\password dcim_lir` and
   `\password dcim_lir_worker`.
3. Put each DSN, with `pool_max_conns`, in a Secret under the key `dsn`. Name the
   Secrets in `lir.postgresql.existingSecret` and
   `lir.worker.postgresql.existingSecret`, and upgrade. If you later change only
   the Secret, restart the pods.

Run the script again after an upgrade that changes it. A warning means that a role
can do more than the script says, although `psql` still reports success.

#### The ARIN worker

`lir-worker` registers and removes networks at ARIN for every queued allocation.
Before you set `lir.worker.enabled=true`:

- If an older worker (`otter-go-worker`) ever ran, first follow
  [Upgrading from an older ARIN worker](lir.md#upgrading-from-an-older-arin-worker).
  It stops the old worker and holds its unfinished submissions, so that they are
  not sent twice. If one of its calls to ARIN ever failed while a key was set, or
  you are not sure, use the key-exposure procedure in the description of
  [PR 477](https://github.com/192d-Wing/usg-dcim/pull/477) instead. The
  `dcim-otter-go` image no longer contains that worker.
- Set `arin.regrws.endpoint` and the API key; see
  [lir.md](lir.md#arin-reg-rws-feed-up). The default endpoint is ARIN's test
  system; allocations sent there are not registered in production.
- Look at the queue. The worker sends all of it, up to 10 rows every 30 seconds:

  ```sql
  SELECT arin_status, count(*) FROM lir_allocations
  WHERE arin_status IN ('pending', 'failed', 'removing') GROUP BY 1;
  ```

- Set `lir.worker.egressCIDRs` to ARIN's networks. It is required while
  `networkPolicy.enabled` is true.
- For the first run, set `lir.worker.maxPerTick=1` and `lir.worker.tickSeconds=600`.
  Turn the worker off again after the first row, as below, and check it at ARIN.

The worker does nothing until `arin.regrws.enabled` is true in `system_settings`.
Set that to `false`, and wait for the current round to finish (up to about 5
minutes with the default settings), before you change the image tag, roll back or turn the worker off. A submission that is interrupted is
held until someone checks it at ARIN.

An upgrade does not restart the worker unless its own settings change. After you
change its database login, restart it with
`kubectl -n dcim rollout restart deploy/dcim-lir-worker`.

#### Rolling back

If the ARIN worker is on, turn off `arin.regrws.enabled` first, as above. Then run
`helm history -n dcim dcim` and name the revision: `helm rollback -n dcim dcim <revision>`.
Without a number, Helm goes back only one step, which can turn the worker on
again. Never go back to an older `otter-go-worker`.

### Upgrading: scoped role mappings now apply

**Security fix; some users lose access.** Identity provider (OIDC) role mappings
can be limited to a region, site, site group, organization, fabric, enclave or
classification. Until this release otter-go stored that limit but ignored it, so
everyone with such a mapping had the mapped role everywhere. The limit now applies
to SSO and console sign-ins alike, from the first request after the upgrade.

- Users keep access only inside the scope of their mappings, plus whatever their
  directly assigned roles allow.
- A mapping whose target can't be found, or matches several items, now gives
  access to nothing.
- An `enclave` or `classification` mapping gives no access to site or fabric
  lists.
- Mappings without a scope, directly assigned roles and API tokens are unchanged.
- The API now refuses to save a mapping with an unknown or ambiguous target, or
  with a target but no dimension.

Before upgrading, list the affected mappings and correct any that would leave users
without the access they need. It only reads:

```sql
SELECT m.idp_role, r.name AS dcim_role, m.scope_dimension, m.scope_target,
       CASE WHEN m.scope_dimension IS NULL THEN 'NO ACCESS: target without a dimension'
            WHEN COALESCE(m.scope_target, '') = '' THEN 'NO ACCESS: no target'
            WHEN t.matches = 0 THEN 'NO ACCESS: target not found'
            WHEN t.matches > 1 THEN 'NO ACCESS: target matches ' || t.matches || ' items, use an ID'
            WHEN m.scope_dimension::text IN ('enclave', 'classification') THEN 'label checks only, no lists'
            ELSE 'limited to the target' END AS after_upgrade
FROM oidc_role_mappings m
JOIN roles r ON r.id = m.dcim_role_id
CROSS JOIN LATERAL (SELECT CASE m.scope_dimension::text
    WHEN 'region' THEN (SELECT count(*) FROM regions x
        WHERE x.code = m.scope_target OR x.id::text = lower(m.scope_target))
    WHEN 'site' THEN (SELECT count(*) FROM sites x
        WHERE x.code = m.scope_target OR x.id::text = lower(m.scope_target))
    WHEN 'site_group' THEN (SELECT count(*) FROM site_groups x
        WHERE x.name = m.scope_target OR x.id::text = lower(m.scope_target))
    WHEN 'organization' THEN (SELECT count(*) FROM organizations x
        WHERE x.name = m.scope_target OR x.id::text = lower(m.scope_target))
    WHEN 'fabric' THEN (SELECT count(*) FROM fabrics x
        WHERE x.slug = m.scope_target OR x.id::text = lower(m.scope_target))
    ELSE 1 END AS matches) t
WHERE m.scope_dimension::text <> 'global'
   OR (m.scope_dimension IS NULL AND m.scope_target <> '')
ORDER BY m.idp_role;
```

No rows means nobody is affected. Otherwise, treat everyone who held one of those
roles as having had the DCIM role without a limit since the mapping was created
(`oidc_role_mappings.created_at`), and review `audit_log` for their changes. DCIM
does not store who holds which identity provider role; get that from the identity
provider. There is no schema change. Rolling back removes the limits again.

### Upgrading: limited administrators can no longer change admin records

**Security fix; some administrators lose access.** An administrator whose role was
limited to a site, organization or other scope could still make every change on the
Admin page, including giving themselves a role without the limit. An administrator
could also hand out roles with capabilities they did not hold. From this release:

- Creating, changing or deleting users, roles, assignments, role mappings and system
  settings needs the capability **without a scope**. Limited administrators can still
  view all of them, but their changes get 403.
- Assigning or mapping a role, or changing which role or scope a mapping has, also
  needs every capability in that role without a scope. So does creating a role or
  changing its capabilities.
- Setting a user's password needs every capability of that user's assigned roles
  without a scope, because it allows signing in as them.
- Limited users can still create, list and revoke their own API tokens. Revoking
  someone else's needs `admin:api-tokens:delete` without a scope.

Before upgrading, make sure at least one active administrator holds `*` without a
scope. This lists the directly assigned roles with admin capabilities. It only reads:

```sql
SELECT u.email, u.is_active, r.name AS dcim_role, ur.created_at AS assigned_at,
       CASE WHEN count(s.id) = 0 OR bool_or(s.scope_type::text = 'global')
            THEN 'unlimited' ELSE 'LIMITED: view only after upgrade' END AS admin_access
FROM user_roles ur
JOIN users u ON u.id = ur.user_id
JOIN roles r ON r.id = ur.role_id
LEFT JOIN role_scopes s ON s.assignment_id = ur.id
WHERE EXISTS (SELECT 1 FROM jsonb_array_elements_text(r.permission_codes::jsonb) c
              WHERE c = '*' OR c LIKE 'admin:%' OR c LIKE '*:%')
GROUP BY ur.id, u.email, u.is_active, r.name
ORDER BY u.email, r.name;
```

For role mappings, check `scope_dimension` in `oidc_role_mappings`: empty means
unlimited. To let someone keep making admin changes, have an unlimited administrator
assign them an admin role without a scope.

If any administrator was limited, or held admin capabilities without `*`, review
`audit_log` for `role_assignment.create`, `oidc_role_mapping.create`,
`oidc_role_mapping.update`, `role.create`, `role.update` and
`admin.user.password_set`, and undo any grant that should not exist. There is no
schema change. Rolling back removes the checks again.

### Upgrading: role assignments need a valid target

When you give a user a role, you can limit it to a region, site, site group,
organization, fabric, enclave or classification. From this release:

- The role and its limits are saved together or not at all. Removing an assignment
  works the same way.
- The API answers 400 to a limit without a target, or with one longer than 255
  characters. For a region, site, site group, organization or fabric, the target must
  be the ID of an existing item. Change scripts that send a name or code.
- The Admin page offers a list of organizations, and asks for the ID of a site group.

Existing assignments are not changed and work as before. This lists the ones with an
empty target or one that matches nothing. It only reads:

```sql
SELECT u.email, u.is_active, r.name AS dcim_role, ur.created_at AS assigned_at,
       s.scope_type, s.target_id,
       CASE WHEN COALESCE(s.target_id, '') = '' THEN 'NO MATCH: no target'
            ELSE 'NO MATCH: not the ID of an existing item' END AS finding
FROM role_scopes s
JOIN user_roles ur ON ur.id = s.assignment_id
JOIN users u ON u.id = ur.user_id
JOIN roles r ON r.id = ur.role_id
WHERE s.scope_type::text <> 'global'
  AND (btrim(COALESCE(s.target_id, '')) = ''
       OR CASE s.scope_type::text
            WHEN 'region' THEN NOT EXISTS (SELECT 1 FROM regions x WHERE x.id::text = lower(s.target_id))
            WHEN 'site' THEN NOT EXISTS (SELECT 1 FROM sites x WHERE x.id::text = lower(s.target_id))
            WHEN 'site_group' THEN NOT EXISTS (SELECT 1 FROM site_groups x WHERE x.id::text = lower(s.target_id))
            WHEN 'organization' THEN NOT EXISTS (SELECT 1 FROM organizations x WHERE x.id::text = lower(s.target_id))
            WHEN 'fabric' THEN NOT EXISTS (SELECT 1 FROM fabrics x WHERE x.id::text = lower(s.target_id))
            ELSE false END)
ORDER BY u.email, r.name;
```

`NO MATCH` means that the limit gives access to nothing. Without a target, that is so only
[in current images](#upgrading-only-unlimited-grants-decide-and-a-scope-needs-a-target);
in older ones the role is unlimited.

To correct one, remove the assignment and create it again with the right target. Also
check that every assignment without any limit is meant to be unlimited. On the Admin
page these show "no scope (role default)". There is no schema change.

### Upgrading: racks and assets must be at the same site

**Some requests that used to work are now refused.** This comes with the images; there
is no schema change, and no data is changed.

Deploy `finch` and `otter-go` together. With an older `otter-go`, the new Move dialog
lists no racks. An older `finch` shows assets that are hidden from the user on a rack
page without a name. Reload pages that were open during the upgrade.

#### Alerts: update `magpie` with `otter-go`, or before it

Acknowledging an alert used to fail with an error for everyone. It works now, and
`magpie` keeps an acknowledged alert open until its cause is gone. An older `magpie`
does not know acknowledged alerts: it raises the same alert again and never resolves
the acknowledged one. A normal `helm upgrade` updates both. Do not acknowledge alerts
until the new `magpie` runs:

```bash
kubectl -n dcim rollout status deploy/dcim-magpie
```

- **First check after the upgrade:** "collector down" alerts used to stay open after
  the collector came back. `magpie` now resolves them, also the old ones, and queues one
  "resolve" notification for each. That can be many at once. Channels with
  `notify_on_resolve` off do not send them. Alerts of a collector that was
  decommissioned or disabled while it was silent stay open.
- Only a firing alert can be acknowledged. If it is already acknowledged or resolved,
  the answer is 409.
- An acknowledgement can have a `note` of up to 1000 characters. It is kept in the
  audit log only. A longer one gets 400.
- Dashboards count firing alerts only. Acknowledging one lowers these counts, and a
  site can leave "sites at risk" while the fault is still there.

#### Racks, rows and parent assets at another site

These are now refused with 400, for example `rack not found at this site`, for all
users:

- creating a rack in a row of another site;
- creating an asset in a rack, or under a parent asset, of another site;
- moving an asset to a rack of another site. The Move dialog now offers only racks of
  the asset's own site.

Older versions accepted these links, so such records can exist. They stay as they are and can
still be edited. This lists them. It only reads:

```sql
SELECT x.finding, x.id, x.name, s.code AS own_site, o.code AS other_site
FROM (
  SELECT 'asset in a rack of another site' AS finding, a.id, a.name, a.site_id,
         r.site_id AS other_site_id
  FROM assets a JOIN racks r ON r.id = a.rack_id
  UNION ALL
  SELECT 'asset under a parent of another site', a.id, a.name, a.site_id, p.site_id
  FROM assets a JOIN assets p ON p.id = a.parent_asset_id
  UNION ALL
  SELECT 'rack in a row of another site', r.id, r.name, r.site_id, b.site_id
  FROM racks r
  JOIN rows w ON w.id = r.row_id
  JOIN rooms m ON m.id = w.room_id
  JOIN buildings b ON b.id = m.building_id
) x
JOIN sites s ON s.id = x.site_id
JOIN sites o ON o.id = x.other_site_id
WHERE x.site_id <> x.other_site_id
ORDER BY x.finding, own_site, x.name;
```

No rows means there is nothing to correct. Otherwise find out where the item really is:

- **Asset in a rack of another site, and `own_site` is right:** move it to a rack of
  that site, or take it out of the rack with `PATCH /api/v1/inventory/assets/{id}` and
  `{"rack_id": null}`.
- **Asset whose `own_site` is wrong:** the site of an asset cannot be changed. Delete
  the asset and create it again at the right site. Deleting also deletes its alerts and
  releases its IP addresses. It is refused with 409 while the asset has child assets,
  cables or telemetry.
- **Asset under a parent of another site:** the parent cannot be changed either. Delete
  the asset and create it again.
- **Rack in a row of another site:** the site and row of a rack cannot be changed.
  Create a new rack in the right row, move the assets there, and delete the old rack.

The server does not check whether the rack units are free when an asset is moved, only
when a single asset is created. The Move dialog checks this itself; API clients must do
the same.

#### Users limited to sites

- **Cables:** creating a cable, or changing an end or a port, needs both ends in the
  user's scope. Deleting one needs the cable's site in scope.
- **Alerts:** they can acknowledge only alerts of their sites. An alert without a site
  needs the capability without a scope.
- **Search and asset pages:** an IP address of an asset in scope is still shown. Its
  subnet, VRF and fabric are shown only if the user's scope also covers the fabric.
- **Rack pages:** an asset of another site in the rack shows only as a taken place. The
  power chain leaves out PDUs of other sites. The sums for the rack still count
  everything in it.

#### API clients: new fields and refusals

- `PATCH /api/v1/inventory/cables/{id}` answers 409 if someone else changed or deleted
  the cable at the same moment. Load it again and repeat the change.
- `GET /api/v1/dashboards/racks/{id}` has new fields: `site_id` and `restricted` for
  each asset, and `restricted` for each power connection. For users limited to sites,
  an asset of another site has `restricted: true`. Then only `id`, `rack_position_u`,
  `rack_units`, `face` and `mount` are filled. All other fields are null, also `name`,
  `kind`, `lifecycle_state` and `open_alerts`, which were never null before. In a
  restricted power connection only `pdu_id` and `psu_index` are filled.
- `subnet_id` in `GET /api/v1/dashboards/assets/{id}` can be null. The addresses there
  are now sorted by role and then by number, not as text.
- `POST /api/v1/inventory/assets/bulk` has new messages for refused rows, without
  database details. The other rows are still saved. Scripts must not depend on the old
  texts:
  - A wrong `kind`, `face`, `mount`, `pdu_side` or `lifecycle_state` gives the list of
    allowed values. Upper and lower case matter.
  - If manufacturer and serial match an asset at another site, the row is refused when
    that site is outside the user's scope, or when the row names a different rack.
    Otherwise the asset is updated, and stays at its site and in its place.

#### Going back to older images

Older images remove the checks again, and acknowledging fails again. Alerts that are
acknowledged at that time stay open, and are raised again if the cause is still there.

### Cilium BGP exposure (optional)

Set `bgp.enabled=true` and the chart emits four Cilium CRDs to advertise
`type: LoadBalancer` Service IPs to upstream routers:

- `CiliumBGPPeerConfig` — shared timers + AFI/SAFI families
- `CiliumBGPClusterConfig` — local ASN + peer list
- `CiliumBGPAdvertisement` — Service-label selector + `LoadBalancerIP`
- `CiliumLoadBalancerIPPool` — IP range(s) Cilium hands out

Minimum opt-in values:

```yaml
bgp:
  enabled: true
  localASN: 65000
  peers:
    - { name: rtr-a, address: "2001:db8:1::1", asn: 65001 }
    - { name: rtr-b, address: "2001:db8:1::2", asn: 65001 }
  ipPools:
    - name: public-v6
      blocks:
        - { cidr: "2001:db8:1:ffff::/120" }

otter-go:
  service:
    type: LoadBalancer
    labels:
      dcim.io/bgp-advertise: "true"   # NOTE: quote the string
finch:
  service:
    type: LoadBalancer
    labels:
      dcim.io/bgp-advertise: "true"
heron:
  service:
    type: LoadBalancer
    labels:
      dcim.io/bgp-advertise: "true"
```

The CRD apiVersion is `cilium.io/v2` (PR 91 graduated BGP CRDs +
CiliumLoadBalancerIPPool from `v2alpha1` in lockstep with Cilium
1.16+). Requires
Cilium ≥ 1.16; older clusters need to roll back to `v2alpha1`
manually (the CRD shape is identical, only the group/version
differs). `CiliumL2AnnouncementPolicy` (PR 89) stays at
`cilium.io/v2alpha1` — that CRD has not yet graduated.

Quote `"true"` (and any other label value) — unquoted YAML `true`
becomes a boolean and Kubernetes rejects the Service label.

The default `bgp.advertise.selectorLabels` is
`{ dcim.io/bgp-advertise: "true" }`. Override it to advertise a
different label key, or `selectorLabels: {}` to advertise every LB
Service in the namespace.

### Cilium L2 announcement fallback (PR 89)

For sites whose upstream is L2-only (no BGP-capable router), set
`l2.enabled=true` instead of `bgp.enabled`. The two are mutually
exclusive — setting both fails `helm template` so an operator
can't accidentally double-advertise.

L2 mode emits two CRDs:

- `CiliumL2AnnouncementPolicy` — gratuitous-ARP / NDP advertises
  LoadBalancer Service IPs onto the chosen L2 segment.
- `CiliumLoadBalancerIPPool` — same shape as `bgp.ipPools`; the
  pool gives out IPs the L2 policy announces.

The selector label is the **same** as BGP mode
(`dcim.io/bgp-advertise: "true"`) so flipping `bgp.enabled →
l2.enabled` swaps the announcement mechanism without touching the
Service definitions in the subcharts or the `dns-site` /
`dhcp-site` charts.

Minimum opt-in values:

```yaml
bgp:
  enabled: false   # ensure BGP is OFF
l2:
  enabled: true
  ipPools:
    - name: lab-lan
      blocks:
        - { cidr: "192.168.10.240/29" }
  # Optional: pin to a subset of nodes that face the L2 segment.
  nodeSelector:
    role.dcim.io/lb-speaker: "true"

otter-go:
  service:
    type: LoadBalancer
    labels:
      dcim.io/bgp-advertise: "true"   # same label, different upstream
```

## Site DNS via Cilium BGP (PR 71)

`deploy/helm/dns-site/` deploys one CoreDNS pod per `DnsServer` row on
the site cluster, fronted by a `type: LoadBalancer` Service whose IP
is pinned to the matching `AnycastGroup` addresses via the
`io.cilium/lb-ipam-ips` annotation. The bundle pipeline
(`/api/v1/dns/servers/{id}/bundle`) is unchanged; the GoBGP sidecar is
replaced by Cilium BGP advertising the Service label
`dcim.io/bgp-advertise=true`.

See [`deploy/helm/dns-site/README.md`](../deploy/helm/dns-site/README.md)
for the install flow and required prerequisites (Cilium BGP, bundle
token Secret, optional private-CA Secret).

`AnycastBgpBinding` rows are no longer consumed by config generation
in the k8s-native path — they remain as audit/policy state. The
cluster's BGP peer list comes from the umbrella `bgp.peers` values.

## Site DHCP (Kea) via Cilium BGP (PR 72)

`deploy/helm/dhcp-site/` runs one Kea DHCP daemon per `DhcpServer` row,
DHCPv4 or DHCPv6, behind a `type: LoadBalancer` Service pinned to an
anycast IP through `io.cilium/lb-ipam-ips`. The
`dcim.io/bgp-advertise=true` label causes the cluster's
`CiliumBGPAdvertisement` to announce the IP to upstream routers. The same
IP serves Kea's HTTP API, which is what `DhcpServer.kea_url` points at.

**Clients reach it only through a DHCP relay.** Point the relay
(helper-address) on the site's routers at the anycast IP.

DCIM pushes scopes and reservations to the daemon, which saves them on a
persistent volume. It is always a single pod, so new clients get no
address while it restarts.

See [`deploy/helm/dhcp-site/README.md`](../deploy/helm/dhcp-site/README.md)
for the install flow, how to change Kea's own settings, and upgrading from
the Control Agent version of the chart.

## SSO smoke (Keycloak)

For end-to-end OIDC validation against a real issuer, use the `sso` profile with
the API running from source, as in [Local development](#local-development).

**1. Start Keycloak.** It names itself `keycloak.prod.dev.mil`, so first add this
line to `/etc/hosts` (on Windows, `C:\Windows\System32\drivers\etc\hosts`):

```text
127.0.0.1 keycloak.prod.dev.mil
```

```bash
podman compose -f deploy/docker/docker-compose.yml --profile sso up -d keycloak
```

The realm `dcim` is imported from
[`deploy/docker/keycloak-realm.json`](../deploy/docker/keycloak-realm.json)
on first start. It ships with two users (`demo` / `demo` and
`dcim_admin` / `dcim_admin`, both with the `dcim-admin` realm role)
and the client `dcim-spa` wired with secret `dev-secret-change-me`,
the redirect URI of the frontend dev server, and the realm-role mapper that
emits `realm_access.roles` into the ID token.

When it is up (about a minute), this prints
`http://keycloak.prod.dev.mil:8080/realms/dcim`:

```bash
curl -s http://keycloak.prod.dev.mil:8080/realms/dcim/.well-known/openid-configuration | jq -r .issuer
```

**2. Map the role**, once, in `packages/otter-go` with `DCIM_POSTGRES_DSN` set.
Read the warnings in [First administrator](#first-administrator) first.

```bash
go run ./cmd/otter-go-migrate -cmd bootstrap-admin -idp-role dcim-admin
```

**3. Start the API with OIDC on**, also in `packages/otter-go`. It contacts the
issuer at startup and exits if Keycloak is not ready.

```bash
DCIM_POSTGRES_DSN_RAW=postgres://dcim:dcim@localhost:5432/dcim \
DCIM_REDIS_DSN=redis://localhost:6379/0 \
DCIM_JWT_SECRET=local-dev-only \
DCIM_OIDC_ISSUER=http://keycloak.prod.dev.mil:8080/realms/dcim \
DCIM_OIDC_CLIENT_ID=dcim-spa \
DCIM_OIDC_CLIENT_SECRET=dev-secret-change-me \
DCIM_OIDC_REDIRECT_URI=http://localhost:5173/login/callback \
go run ./cmd/otter-go
```

**4. Sign in from the command line.** This follows the browser flow through the
Go API: it starts the login, submits Keycloak's form, gives the code to the API's
callback (which validates the ID token and creates the user), and asks the API
who is signed in. Run it in another terminal:

```bash
API=http://localhost:8000/api/v1
JAR=$(mktemp)
NONCE=$(openssl rand -hex 16)
FORM=$(curl -sSL -c "$JAR" -b "$JAR" "$API/auth/oidc/login?state=smoke&nonce=$NONCE" \
  | sed -n 's/.*action="\([^"]*\)".*/\1/p' | sed 's/&amp;/\&/g')
CODE=$(curl -sS -c "$JAR" -b "$JAR" -o /dev/null -w '%{redirect_url}' \
  -d username=dcim_admin -d password=dcim_admin "$FORM" \
  | sed -n 's/.*[?&]code=\([^&]*\).*/\1/p')
TOKEN=$(curl -sSG "$API/auth/oidc/callback" -d "code=$CODE" -d "nonce=$NONCE" | jq -r .access_token)
curl -sS -H "Authorization: Bearer $TOKEN" "$API/auth/me" \
  | jq -c '{email: .user.email, auth_mode, capabilities}'
rm -f "$JAR"
```

Expected output; without the mapping from step 2, `capabilities` is empty:

```json
{"email":"dcim_admin@prod.dev.mil","auth_mode":"oidc","capabilities":["*"]}
```

To check the browser as well, run `make finch`, open <http://localhost:5173> and
choose **Login using DOD E-ICAM**. If menus are missing after sign-in, see
[SSO roles, capabilities and menus](dev/sso-roles.md).

In production, set `global.config.oidc` in the Helm values to the real issuer and
a client with its own secret, and turn direct access grants off on that client.

## Helm + k3d smoke

For local end-to-end validation of the chart, use a k3d cluster. The chart does
not deploy PostgreSQL or Redis, so take them from the raw manifests first; k3d's
storage class is `local-path`.

```bash
k3d cluster create dcim --port "8080:80@loadbalancer"
kubectl apply -f deploy/k8s/central/00-namespace.yaml
sed 's/storageClassName: standard/storageClassName: local-path/' deploy/k8s/central/01-pvc.yaml | kubectl apply -f -
kubectl apply -f deploy/k8s/central/02-secrets.yaml -f deploy/k8s/central/postgres.yaml -f deploy/k8s/central/redis.yaml
kubectl -n dcim wait --for=condition=available --timeout=300s deploy/postgres deploy/redis
helm install dcim deploy/helm/dcim --namespace dcim \
  -f deploy/helm/dcim/values-k3d.yaml --set global.image.tag=latest
kubectl -n dcim wait --for=condition=available --timeout=300s deploy --all
```

CI publishes images tagged `latest`, by commit SHA and `main-<time>-<sha>`; the
chart's default tag `0.1.0` is not published. The Ingress answers to `dcim.local`,
so add `127.0.0.1 dcim.local` to your hosts file and open
<http://dcim.local:8080>. Then
[create the first administrator](#first-administrator).

`values-k3d.yaml` turns network policies off, so it needs no `allowFrom`.

CI runs `helm lint` and `helm template` on every PR (see
[`.github/workflows/ci.yml`](../.github/workflows/ci.yml)); a real
`helm install` against k3d runs locally — there is no GHA runner with
a persistent cluster, so end-to-end install is gated on a manual
smoke before tagging a release.

Common gotchas:
- The migrations Job runs before the other pods are created, so Postgres must be
  up first. The Postgres image MUST have the TimescaleDB extension preinstalled
  (`timescale/timescaledb:latest-pg16`, `timescale/timescaledb-ha:pg16` or
  equivalent) — migration `00046` fails on stock Postgres.
- ServiceMonitors need the Prometheus operator CRDs. They are off unless you set
  `global.monitoring.serviceMonitor.enabled=true`.

## Air-gapped / STIG notes

- All container images must be mirrored to an internal registry. Set `global.image.registry` and `global.image.tag`; they apply to every component.
- Collector binaries can be packaged as RPM/DEB for offline install.
- DCIM has no built-in export of audit logs to a SIEM. See [Audit log immutability + WORM export](#audit-log-immutability--worm-export) for exporting them yourself.

## Audit log immutability + WORM export

- Migration `00050_audit_log_immutable` installs `BEFORE UPDATE` and `BEFORE DELETE` triggers on `audit_log`. An `UPDATE` or `DELETE` of a row raises `42501 insufficient_privilege`. This is on by default; no operator action required to enable.
- The triggers do not bind the owner of the table or a superuser, and they do not cover `TRUNCATE`. The services sign in as the owner by default, so the triggers alone are not proof against tampering: also export the log, as below. `pg_audit` can record changes to the triggers if you enable it on the cluster.
- For WORM compliance (FedRAMP / IL5 / NIST 800-53 AU-9): pair the triggers with a scheduled export that you set up to an external object store with object-lock retention (S3 + Glacier compliance mode, Azure Blob immutable storage, etc.). DCIM does not include this pipeline. It can be a cron job that `COPY (SELECT * FROM audit_log WHERE occurred_at >= last_export) TO STDOUT` and uploads to the immutable bucket.
- Disaster recovery: with that export, audit data also survives the loss of the database. The same export can feed a SIEM.

## Per-org tenancy: identifying sites without an `organization_id`

A role limited to an organization covers the sites whose `organization_id` is that
organization. Sites without one are outside every organization scope.

Older versions stored the organization of a site as text. Migration `00051` turned that
text into `organization_id` where it matched the name of an organization exactly.
Migration `00060` then dropped the column `sites.organization`, with any text that had
not matched. If you upgrade from a version before `00060`, save `id`, `code` and
`organization` of all sites first.

This lists the sites without an organization. It only reads:

```sql
SELECT id, code, name FROM sites WHERE organization_id IS NULL ORDER BY code;
```

For each one, decide:

1. **It belongs to an organization.** Create the organization first if it is missing.
   Then set `organization_id` with `PATCH /api/v1/inventory/sites/{id}`.
2. **It belongs to none.** Leave it. Users limited to an organization do not see it
   through that scope.
