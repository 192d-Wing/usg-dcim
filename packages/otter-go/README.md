# otter-go

The central API of USG DCIM, with its background jobs and database migrations,
and the separate LIR service.
Built around **chi** for routing, **pgx** for Postgres, and **sqlc** for typed
query codegen. It replaced the Python API, which has been removed; the
[migration doc](../../docs/dev/otter-go-migration.md) is kept as history.

All API routes are under `/api/v1`. `GET /healthz` reports that the process is up
and `GET /readyz` that it can reach the database.

## Running it

See [Local development](../../docs/DEPLOYMENT.md#local-development).

Requests are authenticated when `DCIM_JWT_SECRET` is set. Sign-in is by local
account, or through OIDC when `DCIM_OIDC_ISSUER` and `DCIM_OIDC_CLIENT_ID` are
set. `OTTER_AUTH_MODE` (`standalone`, `console` or `both`) selects whether
usg-ops-console handles sign-in instead.

> [!WARNING]
> Without `DCIM_JWT_SECRET`, in `standalone` mode, the process refuses to start
> unless `OTTER_GO_INSECURE_AUTH_STUB=true`. That stub gives every request all
> capabilities (`*`). Never use it where others can reach the API.

## Layout

```
packages/otter-go/
├── cmd/
│   ├── otter-go/             # HTTP API
│   ├── otter-go-scheduler/   # periodic jobs
│   ├── lir/                  # LIR API
│   ├── lir-worker/           # ARIN registration queue
│   └── otter-go-migrate/     # migrations and first-administrator command
├── internal/                 # one package per resource, plus shared helpers
│   ├── auth/                 # sign-in, tokens, capabilities and scopes
│   ├── authwire/             # auth setup shared by otter-go and lir
│   ├── clientip/             # source address of a request
│   ├── httpx/                # JSON helpers, error mapping, body limits
│   └── …
├── db/
│   ├── sqlc.yaml             # generator config
│   ├── queries/              # raw SQL queries (input to sqlc)
│   ├── generated/            # sqlc output (DO NOT EDIT)
│   └── roles/                # optional restricted database roles, run by hand
├── go.mod
├── Containerfile             # dcim-otter-go: API, scheduler, migrate
└── Containerfile.lir         # dcim-lir: lir and lir-worker
```

## Requests and errors

- **Source address.** `DCIM_TRUSTED_PROXIES` tells `otter-go` and `lir` which proxies
  may name the address used for sign-in limits and audit rows. Unset, they take what
  the nearest proxy saw. The values are described in
  [`internal/clientip`](internal/clientip/clientip.go) and
  [DEPLOYMENT.md](../../docs/DEPLOYMENT.md#sites-behind-two-proxies-check-the-source-address).
- **Body size.** Signed-in requests may have 1 MiB. In `otter-go`, the routes in
  [`cmd/otter-go/limits.go`](cmd/otter-go/limits.go) may have 16 MiB; add a route
  there if it takes lists or files.
- **Timeouts.** `httpx.NewServer` sets them for both services: 5 s for the headers,
  40 s for the whole request, 120 s idle.
- **Database errors.** Use `httpx.Mapped`: it answers with a fixed text and logs the
  cause as `request_failed`, with the request and without values. For a body the client may leave out, use
  `httpx.DecodeOptionalJSON`.

## LIR service

`cmd/lir` serves `/api/v1/lir`, with the same database and sign-in checks as `otter-go`.
`otter-go` does not serve it: `TestNoLIRDependency` fails if `cmd/otter-go` depends on
`internal/lir`. `lir` only checks credentials; sign-in, refresh and logout stay in `otter-go`. `cmd/lir-worker`
registers and removes networks at ARIN; the Helm chart leaves it off by default.

Each command's `main.go` lists its settings, and `internal/authwire` those for
sign-in. To deploy them, see
[LIR service and web app](../../docs/DEPLOYMENT.md#lir-service-and-web-app).

If usg-ops-console hosts the LIR web app, set `OTTER_CONSOLE_LIR_TOOL_ID` on
`otter-go` to that app's tool id. `otter-go` then also accepts it, on the five
calls listed in `internal/auth/console_lir.go` only. Unset, it is refused.

## Schema ownership

**[cmd/otter-go-migrate](cmd/otter-go-migrate) is the source of truth
for the schema** — a Go binary that embeds the goose .sql migrations
and runs them via `goose up`. Alembic was retired in PR #277 along
with the rest of the Python; the bootstrap shim handles the cutover
from the alembic_version table.

Migrations create no users or roles. For a new database, see
[First administrator](../../docs/DEPLOYMENT.md#first-administrator).

Tests named `*_Live`, in `cmd/otter-go-migrate` and `cmd/lir`, need a TimescaleDB
server and are skipped unless `DCIM_PG_TEST_DSN` is set. They create and drop
their own databases. The `cmd/lir` ones also create and drop the server-wide
roles `dcim_lir` and `dcim_lir_worker`, so use a disposable server and `-p 1`:

```sh
go test -p 1 -run '_Live$' ./cmd/otter-go-migrate ./cmd/lir
```

`packages/magpie` has such tests too; run `go test .` there with the same variable.

## Regenerating queries

After adding or changing a query or a migration, regenerate `db/generated/` and
commit it with your change. From this directory, with `DCIM_POSTGRES_DSN` set to
a TimescaleDB server you can migrate:

```sh
# 1. Apply migrations.
go run ./cmd/otter-go-migrate -cmd up

# 2. Dump the schema sqlc needs for type inference. The filter drops
#    TimescaleDB statements that sqlc cannot parse.
pg_dump -s -O -x -n public -d "$DCIM_POSTGRES_DSN" \
  | awk 'BEGIN{buf="";drop=0} { buf = buf $0 "\n";
      if ($0 ~ /_timescaledb_internal|timescaledb\.continuous/) drop=1;
      if ($0 ~ /;[[:space:]]*$/) { if (!drop) printf "%s", buf; buf=""; drop=0 } }
      END { if (!drop) printf "%s", buf }' > db/schema.sql

# 3. Regenerate, with the sqlc version pinned in go.mod.
(cd db && go tool sqlc generate)

# 4. Commit db/generated/ (schema.sql is gitignored).
```

The `sqlc-drift` job in [CI](../../.github/workflows/ci.yml) repeats these steps
on a new database and fails if the committed `db/generated/` differs.
