# USG DCIM

Enterprise Data Center Infrastructure Management platform for 184+ datacenters, communications rooms, edge rooms, and geographically distributed sites.

## What this is

A multi-site DCIM with:

- **Centralized inventory & governance** in PostgreSQL (Region → Site → Building → Room → Row → Rack → Asset).
- **Distributed telemetry collection** via lightweight site collectors (SNMP, Redfish, Modbus TCP, REST, IPMI, syslog) with local store-and-forward over WAN outages.
- **High-volume telemetry** in a TimescaleDB hypertable (`telemetry_samples`) with monthly chunks, columnar compression after 7 days, 24-month retention, and freshness tracking.
- **RBAC + ABAC** scoping by region, site, organization, MAJCOM, mission, and enclave.
- **Enterprise dashboards** with global rollups and per-site drill-down.
- **Alerting at scale** with dedup, correlation, suppression, maintenance windows, and collector-down detection.
- **Bulk import/export** APIs and OpenAPI-documented integrations.

## Repository layout

```
usg-dcim/
├── packages/                  Components, most named after an animal
│   ├── otter-go/              Go central API, scheduler, LIR service, ARIN worker and migrations
│   ├── finch/                 React + TypeScript + Vite dashboard
│   ├── wren/                  Rust (Yew) web app for LIR; deployed, no traffic yet
│   ├── badger/                Go SNMP/Redfish/Modbus/REST/IPMI site collector
│   ├── heron/                 Go telemetry ingest service
│   ├── magpie/                Go alert evaluation service
│   ├── beagle/                Go DNS health probe
│   ├── wolf/                  CoreDNS NSEC3 plugin + Hickory Prometheus exporter
│   ├── shared-go/             Go code shared by the other packages
│   └── loadgen/               Telemetry load generator
├── deploy/
│   ├── docker/                Local dev compose
│   ├── helm/                  Kubernetes/Helm chart for production
│   └── k8s/                   Raw manifests / kustomize bases
├── docs/                      Architecture, deployment, API guides
└── Makefile                   Top-level dev tasks
```

## Quick start (local dev)

```bash
podman compose -f deploy/docker/docker-compose.yml up -d postgres redis
cd packages/otter-go
export DCIM_POSTGRES_DSN=postgres://dcim:dcim@localhost:5432/dcim
go run ./cmd/otter-go-migrate -cmd up
```

Then [create the first administrator](docs/DEPLOYMENT.md#first-administrator)
and, from `packages/otter-go`, start the API (compose does not run it):

```bash
DCIM_POSTGRES_DSN_RAW=postgres://dcim:dcim@localhost:5432/dcim \
DCIM_REDIS_DSN=redis://localhost:6379/0 \
DCIM_JWT_SECRET=local-dev-only \
go run ./cmd/otter-go        # http://localhost:8000
```

Run `make finch` from the repository root for the frontend dev server. A new
database has no demo data.

API: <http://localhost:8000>
Frontend: <http://localhost:5173>
Postgres: `localhost:5432` (user `dcim`, db `dcim`, TimescaleDB extension)

## Deployment

Production deploys via Helm to Kubernetes. See [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md).
Architecture details: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).
