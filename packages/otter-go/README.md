# otter-go

The central API of USG DCIM, with its background jobs and database migrations.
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
│   ├── otter-go-worker/      # ARIN registration queue
│   └── otter-go-migrate/     # migrations and first-administrator command
├── internal/                 # one package per resource, plus shared helpers
│   ├── auth/                 # sign-in, tokens, capabilities and scopes
│   ├── httpx/                # JSON helpers, error mapping
│   └── …
├── db/
│   ├── sqlc.yaml             # generator config
│   ├── queries/              # raw SQL queries (input to sqlc)
│   └── generated/            # sqlc output (DO NOT EDIT)
├── go.mod
└── Containerfile             # one image with all four binaries
```

## Schema ownership

**[cmd/otter-go-migrate](cmd/otter-go-migrate) is the source of truth
for the schema** — a Go binary that embeds the goose .sql migrations
and runs them via `goose up`. Alembic was retired in PR #277 along
with the rest of the Python; the bootstrap shim handles the cutover
from the alembic_version table.

Migrations create no users or roles. For a new database, see
[First administrator](../../docs/DEPLOYMENT.md#first-administrator).

`TestBootstrapAdmin_Live` needs a TimescaleDB server and is skipped unless
`DCIM_PG_TEST_DSN` is set; it creates and drops its own database.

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
