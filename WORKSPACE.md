# usg-dcim Workspace

Monorepo layout. Each component is a self-contained package under `packages/`,
most of them named after an animal that hints at its role. Deployment wiring
lives under `deploy/`.

## Package map

| Package | Animal rationale | Role | Language |
|---|---|---|---|
| `packages/otter-go/` | Dexterous, central | API, scheduler, migrations; also the LIR service and ARIN worker (image `dcim-lir`) | Go |
| `packages/finch/` | Small, fast, user-facing | Dashboard | TypeScript (Vite + React) |
| `packages/wren/` | Small bird, like finch | LIR web app, not routed yet | Rust (Yew, WASM) |
| `packages/badger/` | Persistent digger | Site collector | Go |
| `packages/heron/` | Wades through streams | Telemetry ingest | Go |
| `packages/magpie/` | Noisy | Alert evaluation | Go |
| `packages/beagle/` | Sniffs DNS | DNS health probe | Go |
| `packages/wolf/` | Pack | DNS and zone-signing tooling | mixed |
| `packages/shared-go/` | — | Go code shared by the other packages | Go |
| `packages/loadgen/` | — | Telemetry load generator | Go |

## Conventions

- Each deployable package owns its `Containerfile` and manifest (`package.json`,
  `go.mod` or `Cargo.toml`). Go packages that use `packages/shared-go` build their image from the
  repository root.
- Go code used by one package lives in its `internal/`; promote it to
  `packages/shared-go/` only when 2+ packages use it.
- The root `Taskfile.yaml` delegates to per-package taskfiles, for example
  `task otter-go:test` or `task finch:build`. `task --list` shows them all.
  wren has no taskfile of its own; its tasks are in the root one.
- `go.work` at the repo root lists the Go packages, except
  `packages/wolf/coredns-nsec3sign`, which builds on its own (`GOWORK=off`).

## Deployment

- `deploy/helm/dcim/` — umbrella chart, with one subchart per component under
  `charts/`. Values under `global:` apply to every subchart.
- `deploy/helm/dns-site/`, `deploy/helm/dhcp-site/` — per-site DNS and DHCP charts.
- `deploy/k8s/` — raw manifests and scripts.
- `deploy/docker/` — compose files for local development.

## Names kept from before the packages were renamed

- Buffer path `/var/lib/dcim-collector` and user `collector` in
  `packages/badger/Containerfile` — existing site volumes depend on them.
- DNS hostname `go-ingest.infra.prod.dcim.mil` — operator-managed.

## Dev commands

See [Getting Started](docs/dev/getting-started.md).
