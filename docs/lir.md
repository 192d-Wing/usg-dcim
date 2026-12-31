# LIR — Local Internet Registry

DCIM's Local Internet Registry module. A LIR sub-allocates IP space
out of ARIN-registered aggregates and assigns it to internal
organizations. In our setup, DoW NIC is the LIR; tenant organizations
are the customers; ARIN is upstream.

The module covers the full life of an allocation:

  request → approval → carve + landing → move → ARIN feed-up → return

…and exposes both the workflow (tenant + NIC pages) and the SQL
substrate (pools, requests, allocations) the rest of the system can
read.

## Where the code lives

| Concern | Package |
|---|---|
| Schema | Migration [`00064_lir_module.sql`](../packages/otter-go/cmd/otter-go-migrate/migrations/00064_lir_module.sql) — landing fabric, lir_pools, lir_requests, lir_allocations, `supernets.lir_pool_id` + `supernets.owner_organization_id`. [`00072_lir_return_releases_block.sql`](../packages/otter-go/cmd/otter-go-migrate/migrations/00072_lir_return_releases_block.sql) — a confirmed return deletes the tenant supernet |
| Capability catalog | [`packages/otter-go/internal/admin/capabilities.go`](../packages/otter-go/internal/admin/capabilities.go) |
| HTTP handlers + business logic | [`packages/otter-go/internal/lir/`](../packages/otter-go/internal/lir/) (Go) |
| ARIN Reg-RWS client + worker | [`packages/otter-go/internal/lir/arin/`](../packages/otter-go/internal/lir/arin/) |
| API binary | [`packages/otter-go/cmd/lir/`](../packages/otter-go/cmd/lir/) |
| Worker binary | [`packages/otter-go/cmd/lir-worker/`](../packages/otter-go/cmd/lir-worker/) |
| IPAM move endpoint (bridge) | [`packages/otter-go/internal/ipam/move.go`](../packages/otter-go/internal/ipam/move.go) |
| Web app (tenant + NIC) | [`packages/wren/`](../packages/wren/) |

The `lir` service serves `/api/v1/lir`, and wren the screens at `/lir/`.
`otter-go` has had no LIR API since chart 0.7.0. See
[LIR service and web app](DEPLOYMENT.md#lir-service-and-web-app).

## Concepts

A **pool** is a named bucket of supernet space the LIR will
sub-allocate from. Pinned to one IP family + a min/max prefix
length + an optional ARIN parent net handle. The pool holds zero or
more **source supernets** (regular IPAM Supernet rows flagged with
`lir_pool_id`) — those are the aggregates the carver chops up.

A **request** is the tenant's ask: family, prefix length, optional
pool preference, optional purpose, required justification. Submitted
via `POST /lir/requests`; reviewed by NIC.

On approve, the engine carves a free sub-prefix out of one of the
pool's source supernets and lands it as a new tenant **Supernet**
in the system **landing fabric** (slug `lir-unassigned`, seeded by
the migration). The link between pool source and tenant supernet is
the **allocation** row — pools and tenant supernets live in
independent IPAM trees joined only here.

The tenant then **moves** the supernet from the landing fabric to
the operational fabric/VRF they want to use it in. Moving is a
separate verb because the right destination is a deployment-specific
decision (`POST /ipam/supernets/{id}/move`).

If the pool has an `arin_parent_net_handle`, the approval also queues
an **ARIN Reg-RWS submission**. The worker drains pending rows and
records ARIN's assigned `arin_net_handle` on success.

A **return** is the reverse: tenant requests, NIC confirms, ARIN
deassignment auto-queues for any registered allocation. Confirming
also deletes the tenant supernet in the same step, wherever it was moved
to. If the block still has subnets or child supernets, the confirm is
refused and nothing changes. The allocation stays as history.

A range is **taken** while its allocation is not `returned`, or while the
tenant supernet still exists. After a confirmed return it can therefore be
given out at once, also before ARIN has removed the old registration. Blocks
returned before migration 00072 kept their supernet and stay taken until
someone [deletes it](DEPLOYMENT.md#after-find-returned-blocks-that-are-still-there).

The carver compares allocations from all source supernets in the same fabric
and VRF, whatever pool they are in. It does not see:

  * subnets and supernets made in IPAM under a source, without an allocation;
  * the same range entered as a source in another fabric or VRF. Private ranges
    may repeat there; public ones must not, so enter each only once.

Approvals run **one at a time**, across all pools, so two of them cannot
pick the same range.

## State machines

### Request

```mermaid
stateDiagram-v2
    [*] --> pending_approval: submit
    pending_approval --> approved: NIC approve
    pending_approval --> rejected: NIC reject
    pending_approval --> cancelled: tenant cancel
    pending_approval --> failed: engine can't carve
    approved --> [*]
    rejected --> [*]
    cancelled --> [*]
    failed --> [*]
```

`failed` is the safety valve when approval ran but no free range
could be carved (pool exhausted, every source supernet full). The
NIC can redirect to a different pool and retry — the request is
*not* terminal in this state.

### Allocation lifecycle

```mermaid
stateDiagram-v2
    [*] --> active: approve
    active --> return_requested: tenant request return
    return_requested --> returned: NIC confirm return
    returned --> [*]
```

### ARIN status

Per-allocation, drives the worker:

```mermaid
stateDiagram-v2
    none --> pending: approve (pool has handle)
    none --> [*]: approve (LIR-internal pool)
    pending --> registered: 2xx + NetHandle
    pending --> failed: 4xx/5xx/timeout
    failed --> pending: manual retry endpoint
    registered --> removing: return-confirm
    removing --> removed: 2xx
    removing --> failed: 4xx/5xx/timeout
```

The worker tells submit-direction from remove-direction by the
presence of `arin_net_handle` — submit when null, remove when set.

## API surface

All endpoints under `/api/v1`, capability-gated under the `lir`
domain in [`capabilities.go`](../packages/otter-go/internal/admin/capabilities.go).

### Pools (NIC)

| Method + path | Cap |
|---|---|
| `GET /lir/pools` | `lir:pools:read` |
| `POST /lir/pools` | `lir:pools:create`, unlimited |
| `GET /lir/pools/{id}` | `lir:pools:read` |
| `PATCH /lir/pools/{id}` | `lir:pools:update`, unlimited |
| `DELETE /lir/pools/{id}` | `lir:pools:delete`, unlimited |
| `GET /lir/pools/{id}/supernets` | `lir:pools:read` |
| `GET /lir/pools/{id}/available-supernets` | `lir:pools:update`, unlimited, and `ipam:supernets:read` |
| `POST /lir/pools/{id}/supernets` | `lir:pools:update`, unlimited |
| `DELETE /lir/pools/{id}/supernets/{sid}` | `lir:pools:update`, unlimited |

All organizations share the pools, so changing one needs the capability
**without a scope**. With any scope, such as an organization or a site, the
answer is 403, whether the pool exists or not. Each capability counts on its own: someone can be allowed to
update pools but not to delete them. Limited administrators can still view
pools; the LIR app hides the changes they cannot make and says why.

`available-supernets` lists the supernets that can become a source of the pool:
same IP family, in no pool, owned by no organization, not in the landing fabric,
and not smaller than the pool's `max_prefix_length`. Someone whose
`ipam:supernets:read` is limited to some fabrics gets only the supernets in those.
`q` (at most 100 characters) searches the prefix, the name and the fabric name;
upper and lower case are the same, and `%` and `_` have no special meaning. The
answer is sorted by prefix and takes `limit` and `offset`, or `page` and
`page_size`.

With the [restricted database role](DEPLOYMENT.md#restricted-database-roles)
`dcim_lir`, run `lir-role.sql` again when upgrading to the version that adds this
endpoint. Until then it answers 500, because the role cannot read the names of
fabrics and VRFs.

A pool can be deleted only while no request or allocation refers to it, whatever
their status. Otherwise the answer is 409 and nothing changes; disable the pool
instead. Deleting a pool detaches its source supernets.

### Requests

| Method + path | Cap |
|---|---|
| `POST /lir/requests` | `lir:requests:create` |
| `GET /lir/requests` (org-scope filtered) | `lir:requests:read` |
| `GET /lir/requests/{id}` | `lir:requests:read` |
| `POST /lir/requests/{id}/cancel` | `lir:requests:cancel` |
| `POST /lir/requests/{id}/approve` | `lir:requests:approve`, unlimited |
| `POST /lir/requests/{id}/reject` | `lir:requests:reject`, unlimited |

### Allocations

| Method + path | Cap |
|---|---|
| `GET /lir/allocations` (org-scope filtered) | `lir:allocations:read` |
| `GET /lir/allocations/{id}` | `lir:allocations:read` |
| `POST /lir/allocations/{id}/return-request` | `lir:allocations:return-request` |
| `POST /lir/allocations/{id}/return-confirm` | `lir:allocations:return-confirm`, unlimited |
| `POST /lir/allocations/{id}/arin/retry` | `lir:allocations:arin-retry`, unlimited |

Only the registry decides: approve, reject, return-confirm and arin/retry need the
capability **without a scope**. With any scope the answer is 403, whether the request
or allocation exists or not. Organizations submit, cancel, ask to return a block and
read their own.

Nobody approves a request they made. The answer is 403 `you made this request; another
person must approve it`, also for an administrator and if the request is already decided.
A session, a console sign-in and an API token of one account count as the same person.
Rejecting or cancelling one's own request, confirming a return and retrying ARIN are not
affected. The same rule holds for NIC forms, for the person who created the form and the
one who submitted it.

`return-confirm` gives 409 `the block is still in use; delete its subnets and child
supernets, then confirm the return again` while the block has any. The allocation stays
`return_requested`. `return-request` does not check this.

An allocation always has a `tenant_supernet_id`. Once it is `returned`, that is a
historical value: `GET /ipam/supernets/{id}` normally gives 404 for it.

A caller with a scope can name only a `site_id` that the scope covers. For any other
site, also one that does not exist, the answer is 403.

Lists take `limit` and `offset` and return `total`. Requests and allocations are
sorted newest first. For the error answers, see
[changed answers](DEPLOYMENT.md#api-clients-changed-answers).

### Organizations

`otter-go` serves `/organizations`; `lir` does not. The request form takes its
list of organizations from there.

| Method + path | Cap |
|---|---|
| `GET /organizations`, `GET /organizations/{id}` | none; shows only what the caller may see |
| `PATCH /organizations/{id}` | `inventory:organizations:update`, for the organizations it covers; `name` and `arin_org_id` unlimited |
| `POST /organizations` | `inventory:organizations:create`, unlimited |
| `DELETE /organizations/{id}` | `inventory:organizations:delete`, unlimited |

A caller sees an organization, with its contacts, if one of these capabilities
covers it: `inventory:organizations:read`, `inventory:organizations:update`,
`lir:requests:create`, `lir:requests:read`, `lir:allocations:read`,
`nicreg:requests:create`, `nicreg:requests:read`, `routing:asns:read` or
`admin:users:update`.

  * Held without a scope, any of them shows all organizations.
  * Limited to organizations, it shows those. Several roles add up.
  * Limited only by something else, such as a site or fabric, it shows none.

Other organizations are missing from the list and its `total`; a caller who may
see none gets 200 and an empty list. Reading or changing one by its ID gives the
same 404 as an ID that does not exist. Creating or deleting one with a limited
capability gives 403, and so does changing its `name` or `arin_org_id`. Sending
their current values is allowed.

The form for a request can offer more organizations than a request is accepted
for, because the list counts all nine capabilities and `POST /lir/requests` only
`lir:requests:create`. A request for one outside its scope gives 403.

### IPAM bridge

| Method + path | Cap |
|---|---|
| `POST /ipam/supernets/{id}/move` | `ipam:supernets:update` |
| `DELETE /ipam/supernets/{id}` | `ipam:supernets:delete`. 409 for the block of an allocation that is not `returned` |

DCIM comes without role bundles. `bootstrap-admin` creates one role,
`EnterpriseAdmin`, with `*`; see
[First administrator](DEPLOYMENT.md#first-administrator). Create the others on the
Admin page. LIR capabilities have three parts, and a `*` inside a code stands
for one part, so `lir:*` grants nothing. Suggestions:

| Role for | Capabilities | Scope |
|---|---|---|
| The NIC team | `lir:*:*`, and read access to what the work needs, such as `inventory:organizations:read`, `inventory:sites:read`, `ipam:fabrics:read` and `ipam:supernets:read` | None, to manage pools |
| Viewers, auditors | `lir:*:read` | As needed. Without one, they see the requests, allocations and contacts of all organizations |
| Tenants | See [How do I let a tenant request space?](#how-do-i-let-a-tenant-request-space) | Their organization |

## ARIN Reg-RWS feed-up

Approval queues a Reg-RWS reassign-detailed POST against the pool's
`arin_parent_net_handle`. Pools with no handle are LIR-internal —
no upstream call; `arin_status` stays `none`.

### Config

Three `system_settings` rows. There is no settings screen or API endpoint for
them; set them in the database:

| Key | Value type | Default | Notes |
|---|---|---|---|
| `arin.regrws.endpoint` | string | `https://reg.ote.arin.net` | OT&E test environment. Flip to `https://reg.arin.net` to go live. Must be the final URL: the worker refuses redirects, so a 3xx fails the attempt. |
| `arin.regrws.api_key` | string | `""` (disabled) | The Reg-RWS API key. Sent as `?apikey=…`. Rotation = upsert. |
| `arin.regrws.enabled` | bool | `false` | Master switch. Worker is a no-op until set to `true`. |

The worker reads these every tick, so a changed key takes effect
without restarting `lir-worker`. Changes made in the database are
not in the audit log.

### Failures: retry or hold

The worker retries a failure only when sending the request again is safe
and could help. Otherwise it holds the row for a person. The class is in
the worker log (`class`, `held`) and starts `arin_last_error`.

| Class | When | Worker |
|---|---|---|
| `transient` | Not sent (DNS, connect or TLS failure); 408, 429, 5xx. For a removal, also a lost response | Backoff |
| `config` | Integration off, missing key, bad endpoint, 3xx, 401, 403 | Backoff |
| `permanent` | Any other 4xx, or unusable data in the row | Hold |
| `unconfirmed` | Submissions only: sent but no response, or a 2xx without a usable net handle | Hold. **The net may be registered at ARIN** |

A 404 on a removal counts as success: the net is already gone.

**A wrong setting affects the whole queue.** With a `config` failure,
every row uses up its 5 attempts in about 2 h 36 min and then waits for a
manual retry. An endpoint with a wrong path or host is worse: its 404s and
odd replies hold up to 10 submissions per tick at once, and removals can
be recorded as done although the net is still registered. Test a new
endpoint with one allocation, and set `arin.regrws.enabled` to `false`
as soon as something looks wrong.

Each attempt sends the request at most once: the client uses HTTP/1.1,
because Go's HTTP/2 client resends a refused request by itself.

A held row is set to `arin_attempts = 5`, so the field is not a true
count for it. The worker log has the real attempt number.

Two cases can still submit a net twice: a 5xx (above all 502 or 504 from
a proxy) that hides a request ARIN accepted, and a worker that is killed,
or loses the database, between ARIN's answer and its own commit. A normal
shutdown is safe.

### Backoff

Per-allocation, max **5 attempts**. Intervals between attempts:

| Attempt | Wait before next |
|---|---|
| 1 fails | 1 minute |
| 2 fails | 5 minutes |
| 3 fails | 30 minutes |
| 4 fails | 2 hours |
| 5 fails | permanent (manual retry only) |

Backoff is encoded twice — once as a SQL `CASE` in
[`lir_arin.sql`](../packages/otter-go/db/queries/lir_arin.sql),
once as `BackoffAfterAttempt` in
[`backoff.go`](../packages/otter-go/internal/lir/arin/backoff.go).
`TestArinHold_Live` checks the two against each other.

### Manual retry

After 5 failed attempts, or at once when it is held, the row sits
permanently in `arin_status = 'failed'`. The NIC hits `POST /lir/allocations/{id}/arin/retry`
(**Retry ARIN** under **Allocations** in the LIR app) to reset `arin_attempts=0`
and flip status back to `'pending'`, or to `'removing'` if the row has a
net handle. The worker picks the row up on its next tick. For an
`unconfirmed` row, check ARIN first: a retry can register the net twice.

The endpoint resets only the state it has just read. If the worker
finishes an attempt at the same moment, it answers 409: reload the
allocation and read `arin_last_error` before you try again.

A returned allocation that never got a net handle is not submitted any
more, and a retry is refused. On its next tick the worker marks such a row
`failed` with the reason in `arin_last_error`.

The retry endpoint also accepts `arin_status='none'` rows — useful
when an operator wires a previously-blank pool with an ARIN handle
and wants prior allocations to register.

### Worker process

Separate `cmd/lir-worker` binary in the `dcim-lir` image. The Helm chart
deploys it as its own Deployment, **off by default**
(`lir.worker.enabled`); see
[the ARIN worker](DEPLOYMENT.md#the-arin-worker) before turning it on.

  * Tick: 30 s by default (`WORKER_TICK_SECONDS`).
  * Per tick: up to `WORKER_MAX_PER_TICK` (default 10) jobs across
    both directions (submit first, then remove).
  * Concurrency: `FOR UPDATE OF lir_allocations SKIP LOCKED` —
    two workers pick disjoint rows. The chart still runs exactly one.
  * Crash recovery: row locks release with the aborting tx, so
    the next tick re-claims the row automatically.

## Local dev

Set up the database, first administrator and API as described in
[DEPLOYMENT.md](DEPLOYMENT.md#local-development), and start the LIR service and
the [LIR app](dev/getting-started.md#the-lir-app).

There is no sample LIR data. To try the flow, create these in DCIM:

  * An operator organization and a tenant organization.
  * A fabric with a VRF, and a source supernet in it, for example
    `10.99.0.0/16`.
  * An enabled LIR pool that uses that supernet, for example IPv4,
    `/20`–`/29`, with no ARIN handle.

Then open `/lir/` and send a request for an IPv4 `/28` under **Request
space**. **Approvals** shows it; clicking **Approve** carves a `/28` out of
the supernet, and the new allocation appears under **Allocations**. Open
**Unassigned** to **Move** it from the landing fabric to wherever you want
to use it.

## Operator workflows

### "How do I let a tenant request space?"

  1. Assign the tenant's user a role with `lir:requests:create` and
     `lir:requests:read`, limited to the right organization. Assign it
     to the user directly, or through an identity provider role mapping
     with that organization as its scope. In a direct assignment, the
     target must be the organization's ID, not its name. The request form
     then offers that organization, and others only if one of the user's
     roles lets them see more.
  2. Confirm there's at least one **enabled** pool matching the
     tenant's required family with at least one source supernet
     attached. Approvals won't have anything to carve from
     otherwise.

### "How do I rotate the ARIN API key?"

  1. If the old key may have been exposed, set `arin.regrws.enabled`
     to `false`, then revoke the key at ARIN right away, unless your
     incident process says to wait. Older worker versions exposed it by
     putting the ARIN request URL in `arin_last_error`. Upgrade such a
     worker before you set a new key, and do not roll back to it later.
  2. Create a new key at ARIN. In `bash` or `zsh`, make a private
     directory, run the `read` line, paste the key and press Enter. The
     key is not shown and does not reach the shell history.

     ```sh
     umask 077
     mkdir arin-key && cd arin-key
     IFS= read -rs KEY && printf '%s\n' "$KEY" > arin-key.txt; unset KEY
     ```

  3. Load it with `psql`, started from that directory. The key travels
     as `COPY` data, so it is not in any SQL statement that the server
     could log. Keep the `\copy` options: with the defaults, a stray tab
     makes the load fail, and the server then logs the line.

     ```sql
     CREATE TEMP TABLE arin_key_in (v text);
     \copy arin_key_in FROM 'arin-key.txt' WITH (FORMAT csv, DELIMITER E'\x01', QUOTE E'\x02')
     INSERT INTO system_settings (key, value, updated_at)
     SELECT 'arin.regrws.api_key', to_json(btrim(v, E' \t\r\n')), NOW()
     FROM arin_key_in WHERE btrim(v, E' \t\r\n') ~ '^[A-Za-z0-9-]+$'
     ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW();
     DROP TABLE arin_key_in;
     ```

     It must print `INSERT 0 1`. `INSERT 0 0` means the key was not
     changed, because the file is empty or has something other than
     letters, digits and hyphens.
  4. Delete the file, including any copy in a pod or on a jump host, and
     record who changed the key and when. If you turned
     `arin.regrws.enabled` off, set it back to `true`. Requests in
     `arin_status=pending` use the new key on the next worker tick.
  5. Revoke the old key at ARIN, if you have not already.
  6. If any rows are sitting in `arin_status=failed` from the old
     key, read `arin_last_error` before you retry them; see the next
     section.

### "An allocation got stuck in arin_status=failed."

  1. Read the error under **Allocations** in the LIR app, or
     `arin_last_error` from `GET /lir/allocations/{id}`.
  2. If it says that the net may be registered, look the range up at
     ARIN **before** you retry. If the net exists, do not retry; record
     its handle in the database instead. This is not in the audit log,
     so note who did it and when.

     ```sql
     UPDATE lir_allocations
     SET arin_status = CASE WHEN status = 'returned' THEN 'removing' ELSE 'registered' END,
         arin_net_handle = '<net handle>', arin_attempts = 0,
         arin_last_attempt_at = NULL, arin_last_error = NULL, updated_at = NOW()
     WHERE id = '<allocation id>'
       AND arin_status = 'failed' AND arin_net_handle IS NULL;
     ```

  3. Otherwise fix the upstream cause (bad parent handle, bad address
     or contact data, etc.).
  4. Click **Retry ARIN** in the UI, or
     `POST /lir/allocations/{id}/arin/retry`.

Resolve an `unconfirmed` row before you confirm a return of the
allocation. Without a net handle the worker does not remove the net at
ARIN. If it has already been returned, the statement above queues the
removal; if the net is not registered, there is nothing to do.

### Upgrading from an older ARIN worker

The older worker is `otter-go-worker`, from a `dcim-otter-go` image. The new one is `lir-worker`, from the `dcim-lir` image, which the Helm chart deploys with `lir.worker.enabled=true`.

Every site that uses ARIN must hold old submissions when it upgrades, whether or not a key was exposed. The new worker holds a submission that ARIN may already have accepted; older workers retried it. Rows an older worker left behind would therefore be sent again and could register a net twice.

**Stop the old worker completely before the new one starts. Do not use a rolling update.** An older worker that is stopped in the middle of a call loses the result.

**If the old worker ever ran with an API key and a call to ARIN failed, do not use these steps.** The key may have been exposed. Follow the key-exposure procedure in the description of [PR 477](https://github.com/192d-Wing/usg-dcim/pull/477) instead, which already includes the hold in step 4. The steps here delete the old worker's logs, which are evidence, and leave the exposed key valid and readable in `arin_last_error`.

1. Note the value of `arin.regrws.enabled`, then turn it off. Until step 6 is done, nobody should use **Retry ARIN**.

   ```sql
   SELECT value FROM system_settings WHERE key = 'arin.regrws.enabled';

   UPDATE system_settings SET value = 'false', updated_at = NOW()
   WHERE key = 'arin.regrws.enabled';
   ```

2. Wait for the tick in progress to finish: with default settings, up to about 5 minutes.
3. Scale the old worker to zero and confirm that no pod is left.
4. Hold the submissions the old worker left unfinished. This covers failed ones that wait for a retry, and ones someone has retried by hand:

   ```sql
   UPDATE lir_allocations a
   SET arin_status = 'failed', arin_attempts = 5, updated_at = NOW(),
       arin_last_error = COALESCE(arin_last_error, 'held at upgrade; check ARIN before retrying')
   WHERE a.arin_net_handle IS NULL
     AND ((a.arin_status = 'failed' AND a.arin_attempts < 5)
       OR (a.arin_status = 'pending' AND EXISTS (
             SELECT 1 FROM audit_log l
             WHERE l.action = 'lir.allocation.arin.retry'
               AND l.target_type = 'lir_allocation' AND l.target_id = a.id::text)))
   RETURNING a.id, a.prefix, a.status;
   ```

   If the old worker stopped before its tick ended, or you are not sure, also hold every submission that is still pending. One of them may have been sent without a record:

   ```sql
   UPDATE lir_allocations
   SET arin_status = 'failed', arin_attempts = 5, updated_at = NOW(),
       arin_last_error = 'held at upgrade; check ARIN before retrying'
   WHERE arin_net_handle IS NULL AND arin_status = 'pending'
   RETURNING id, prefix, status;
   ```

5. Deploy the new API and worker. If `arin.regrws.enabled` was `true` in step 1, turn it back on:

   ```sql
   UPDATE system_settings SET value = 'true', updated_at = NOW()
   WHERE key = 'arin.regrws.enabled';
   ```

6. Look up each held submission at ARIN and resolve it as described in "An allocation got stuck in arin_status=failed" above.

### "A tenant wants their space back."

  1. Tenant deletes the block's subnets and child supernets, and stops
     using its addresses.
  2. Tenant clicks **Request return** under **Allocations** in `/lir/`.
     They provide a reason. A return cannot be withdrawn.
  3. NIC sees the row flip to `return_requested`, and checks that no DHCP
     scope, DNS record or BGP announcement still uses the range. DCIM does
     not check or remove these.
  4. NIC clicks **Confirm return**. If the answer is that the block is still
     in use, nothing has changed: have it cleared, then confirm again.
  5. The tenant supernet is deleted. If `arin_status='registered'`, it flips
     to `removing` and the worker calls Reg-RWS DELETE on the next tick.
  6. The range is free for new allocations at once. DCIM does not wait for
     ARIN, also if the removal fails or the worker is off. Until the removal
     is done, ARIN still shows the old registration.

## Schema reference

Migrations `00064_lir_module.sql` and `00072_lir_return_releases_block.sql`
are the source of truth. Highlights:

  * `lir_pools` — pool definition. `CHECK` ensures `min_prefix_length
    ≤ max_prefix_length` and both fit the family's address width.
  * `lir_requests` — state machine via `status` VARCHAR + CHECK
    enum. `ck_lir_request_decision_consistency` ensures
    `decided_at` + `decided_by_user_id` are set on
    approved/rejected/failed rows.
  * `lir_allocations` — 1:1 with an approved request via
    `UNIQUE(request_id)`. Tenant supernet linkage via
    `UNIQUE(tenant_supernet_id)`, without a foreign key since 00072: for
    a returned allocation the supernet is normally gone. ARIN columns
    drive the worker.
  * Trigger `lir_allocation_returned` deletes the tenant supernet when an
    allocation becomes `returned`. It runs with its owner's rights, so the
    role `dcim_lir` needs no right to delete supernets.
  * Trigger `lir_supernet_held` refuses to delete the supernet of an
    allocation that is not `returned`.
  * `supernets.lir_pool_id` + `supernets.owner_organization_id` —
    mutually exclusive via
    `CHECK ck_supernet_lir_xor_owner` so a single row can't be both
    a pool source and a tenant allocation.
  * `fabrics.is_system` — protects the landing fabric and any other
    platform-managed fabric from accidental UI delete.
  * Seed row: fabric `(slug='lir-unassigned', is_system=true)` + its
    default VRF, inserted in the same migration.

The Go side reads via sqlc; query files in
[`packages/otter-go/db/queries/`](../packages/otter-go/db/queries/)
(`lir.sql`, `lir_requests.sql`, `lir_allocations.sql`, `lir_arin.sql`,
`lir_returns.sql`, `ipam_move.sql`).
