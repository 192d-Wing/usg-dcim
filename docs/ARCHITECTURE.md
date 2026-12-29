# Architecture

## Goals

1. Operate across **184+ sites** with centralized governance and distributed collection.
2. Tolerate **WAN outages** at any site without losing telemetry.
3. Separate the **inventory plane** (low-volume, transactional) from the **telemetry plane** (high-volume, time-series).
4. Provide **enterprise-wide visibility** while enforcing **per-site/per-enclave authorization**.
5. Scale horizontally on **Kubernetes** in production.

## Component map

Package names link to their paths. See
[`WORKSPACE.md`](../WORKSPACE.md) for the naming rationale.

| Component | Package | Role | Language |
|---|---|---|---|
| **otter-go** | [packages/otter-go](../packages/otter-go) | Central API, including sign-in. Still serves the LIR API too, for installations whose own paths lead there | Go |
| **otter-go-scheduler** | (same image) | Periodic jobs and alert notifications | Go |
| **otter-go-migrate** | (same image) | Database migrations; the only component that runs them | Go |
| **lir** | [packages/otter-go/cmd/lir](../packages/otter-go/cmd/lir) | LIR API | Go |
| **lir-worker** | [packages/otter-go/cmd/lir-worker](../packages/otter-go/cmd/lir-worker) | Registers and removes networks at ARIN; **off by default** | Go |
| **finch** | [packages/finch](../packages/finch) | Dashboard | TypeScript (React + Vite) |
| **wren** | [packages/wren](../packages/wren) | LIR web app, at `/lir/` | Rust (Yew, WASM) |
| **heron** | [packages/heron](../packages/heron) | Telemetry ingest (mTLS, :8443) | Go |
| **magpie** | [packages/magpie](../packages/magpie) | Alert evaluator + collector sweep | Go |
| **beagle** | [packages/beagle](../packages/beagle) | DNS health probe | Go |
| **badger** | [packages/badger](../packages/badger) | Site collector (SNMP/Redfish/Modbus/REST/IPMI) | Go |
| **wolf** | [packages/wolf](../packages/wolf) | CoreDNS NSEC3 plugin + Hickory Prom exporter | mixed |
| **shared-go** | [packages/shared-go](../packages/shared-go) | Shared Go utilities (env helpers) | Go |

## Component diagram

Dashed boxes are off by default. The paths are those of the default ingress.

```mermaid
flowchart LR
    classDef central fill:#dde7f7,stroke:#2c5ca0,color:#000
    classDef site fill:#e7f3e0,stroke:#4a7c3a,color:#000
    classDef store fill:#f7eedd,stroke:#a08a2c,color:#000
    classDef ext fill:#f3dde7,stroke:#a02c5c,color:#000
    classDef idle fill:#eeeeee,stroke:#888888,color:#444444,stroke-dasharray:5 5

    operator(("Operator"))
    idp["Keycloak<br/>OIDC IdP"]
    smtp["SMTP / Webhook"]
    arin["ARIN Reg-RWS"]
    devices["Device protocols<br/>SNMP · Redfish · Modbus<br/>REST · IPMI"]
    dns_t["DNS targets"]

    subgraph central["Central Cluster"]
        direction LR
        finch["finch<br/>React UI"]
        otter["otter-go<br/>API"]
        sched["otter-go-scheduler"]
        wren["wren<br/>LIR web app"]
        lir["lir<br/>LIR API"]
        lirw["lir-worker"]
        heron["heron<br/>Go ingest · mTLS 8443"]
        magpie["magpie<br/>Go alerts"]
        beagle["beagle<br/>Go DNS probe"]
        pg[("PostgreSQL +<br/>TimescaleDB")]
        redis[("Redis")]
    end

    subgraph site["Site N — outbound only"]
        direction TB
        badger["badger<br/>collector"]
        buf[("SQLite buffer")]
        coredns["wolf/coredns-nsec3sign<br/>auth zone signer"]
    end

    operator -- "HTTPS /" --> finch
    operator -- "HTTPS /api" --> otter
    operator -- "HTTPS /lir" --> wren
    operator -- "HTTPS /api/v1/lir" --> lir
    finch -. "/lir, if it arrives here" .-> wren
    operator -. "OIDC redirect" .-> idp
    otter -- "OIDC code exchange" --> idp
    otter <--> pg
    sched <--> pg
    sched -- "email / webhook" --> smtp

    wren -. "embedded mode only" .-> lir
    wren -. "embedded mode only" .-> otter
    lir <--> pg
    lirw <--> pg
    lirw -. "HTTPS 443" .-> arin

    magpie <--> pg
    magpie -- "LPUSH dcim:notify:bridge" --> redis
    redis -- "bridge queue" --> sched

    beagle <--> pg
    beagle -. "probes" .-> dns_t

    heron --> pg
    badger -- "telemetry mTLS" --> heron
    badger -- "heartbeats · DNS bundle" --> otter
    badger <--> buf
    badger -. "device protocols" .-> devices
    badger -- "zone bundle" --> coredns

    class finch,otter,sched,wren,lir,heron,magpie,beagle central
    class lirw idle
    class pg,redis store
    class badger,buf,coredns site
    class operator,idp,smtp,arin,devices,dns_t ext
```

### Connections at a glance

- **UI → API.** The ingress sends `/` to `finch` and `/api` to `otter-go`,
  which also runs the OIDC sign-in with the IdP. `/lir` goes to `wren` and
  `/api/v1/lir` to `lir`.
- **Hot write path.** `badger` posts telemetry batches over **mTLS** to
  `heron:8443`, which writes the `telemetry_samples` hypertable + freshness
  rows. Without a `telemetry_url`, telemetry goes to `otter-go` instead.
- **Cold write path.** `badger` also talks to `otter-go` for low-volume
  endpoints (heartbeats, DNS bundles).
- **Alerting.** `magpie` polls `pg`, fires/resolves alerts, LPUSHes
  notify jobs into `redis:dcim:notify:bridge`; `otter-go-scheduler` consumes
  that bridge and sends email and webhooks.
- **DNS health.** `beagle` reads `dns_health_checks` from `pg`, probes
  targets, writes back status. The `wolf` family handles authoritative
  zone signing (CoreDNS plugin) and Hickory metrics export.
- **Site → central is outbound-only.** No inbound ports on a site;
  every connection originates from `badger`. WAN outage → SQLite
  buffer drains on reconnect with idempotent batch posts.

### LIR service and web app

LIR is moving out of `otter-go` and finch in three releases. The first two are done:

| Step | State | Who serves users |
|---|---|---|
| 1. Add `lir`, `lir-worker` and `wren` | Done | `otter-go` and finch, as before |
| 2. Send `/api/v1/lir` to `lir` and `/lir` to `wren`; remove the finch screens | Done, chart 0.6.0 | `wren`, with `lir` or, where a site's own paths lead there, `otter-go` |
| 3. Remove LIR from `otter-go` | Planned | `lir` and `wren` |

- **Same code and database.** `lir` is built from the `otter-go` module and runs
  the same LIR handlers and sign-in checks on the same PostgreSQL database, so
  both can run side by side. It never runs migrations.
- **Sign-in stays in `otter-go`.** `lir` only checks credentials that `otter-go`
  or usg-ops-console issued.
- **Moving a block** out of the landing fabric (`/ipam/supernets/{id}/move`)
  stays in `otter-go`, because it is an IPAM operation.
- **finch passes `/lir` on.** Where the ingress sends `/lir` to finch, its nginx hands
  the request to `wren`. In the Helm chart it leaves the LIR API with `otter-go`; in
  compose and the raw manifests it sends that to `lir`.
- **Sign-in from the LIR app** goes through finch's sign-in page and back. finch
  returns only to paths under `/lir`.
- **wren has two modes.** Standalone at `/lir/`, on the DCIM origin; and embedded
  in usg-ops-console at `/t/lir/`, where its nginx passes on the LIR API and five
  `otter-go` calls and nothing else.

See [lir.md](lir.md) for how LIR works and
[DEPLOYMENT.md](DEPLOYMENT.md#lir-service-and-web-app) for how to run it.

## Data planes

### Inventory plane (PostgreSQL — source of truth)

- Region, Site, Building, Room, Row, Rack, Asset (PDU, sensor, UPS, CRAC, switch, server, etc.)
- Cables, circuits, power feeds, RU positions
- Users, roles, permissions, scopes (RBAC + ABAC)
- API tokens, with their own capabilities
- Alert rules (enterprise + site overrides), maintenance windows, suppressions
- Audit log. Not complete yet: ARIN registrations and removals and most
  refused requests are missing, among others. See
  [AUDIT_LOGGING.md](compliance/AUDIT_LOGGING.md)
- Collector registry (id, site, mTLS cert fingerprint, last seen)

Indexes are designed around: `site_id`, `rack_id`, `device_id`, `collector_id`, `timestamp`, alert state, lifecycle state.

### Telemetry plane (TimescaleDB hypertable)

- Single `telemetry_samples` hypertable in the same PostgreSQL database as inventory. Monthly chunks; columnar compression policy kicks in after 7 days; rows drop after 24 months.
- Unique constraint on `(collector_id, batch_id, seq, ts)` makes collector retries idempotent.
- Indexes on `(asset_id, metric, ts DESC)` and `(site_id, metric, ts DESC)` cover the dashboard, forecast, and alert read paths.
- `telemetry_hourly` continuous aggregate refreshes hourly for long-horizon queries (Phase 4 will route rules with `duration_seconds >= 1h` through it directly).
- Each row carries `site_id`, `collector_id`, `asset_id`, `metric`, `value`, `unit`, `ts`, `received_at`, `tags` (JSONB).

### Cache / queue

- Redis holds the alert notification queue between `magpie` and
  `otter-go-scheduler`.

## Scopes & authorization

- **Authn:** OIDC (Keycloak/Azure AD) primary; SAML pluggable. Local fallback for break-glass.
- **Authz:** Roles grant capabilities; **scopes** restrict targets.
  - Capabilities: `inventory:read`, `inventory:write`, `power:control`, `alerts:ack`, `audit:read`, etc.
  - Scopes: any combination of `region_id`, `site_id`, `org`, `enclave`, `mission`, plus a set-based `site_group_id`.
- **Power-control** capabilities are separately permissioned and may require dual-approval (configurable per site).
- **API tokens** have their own capabilities, cut to what their owner's directly assigned roles
  still allow, and the scopes of those roles. A scope stored with a token is not applied.

## Resiliency

- Site collectors are **outbound-only**. They authenticate to the central ingest endpoint via mTLS (preferred) or signed JWT.
- Each collector maintains a **local SQLite buffer**. On WAN outage, polling continues, samples accumulate, and the forwarder drains them on reconnect with idempotent batch posts.
- Central UI surfaces **freshness** per device: `current` / `stale` / `estimated` / `manual`. A collector-down alert fires when `last_seen > threshold` (per-site default).

## Horizontal scaling

| Component        | Scaling model                          |
|------------------|----------------------------------------|
| API              | Stateless, behind ingress; HPA on CPU  |
| lir, wren        | Stateless; 2 replicas by default, not autoscaled |
| lir-worker       | One replica, fixed in the chart        |
| Ingest           | Stateless; sticky-less; mTLS terminated at ingress or app |
| PostgreSQL       | HA (Patroni / cloud-managed); read replicas for reports |
| Redis            | Sentinel or cluster                    |
| Object storage   | S3-compatible for reports/exports/imports |

## Future deliverables

- Helm chart with values for air-gapped/STIG-hardened deployments.
- BGP/anycast for collector ingest in multi-region central deployments.
- Streaming replication of Postgres audit logs to a separate WORM store for FedRAMP/IL controls.
