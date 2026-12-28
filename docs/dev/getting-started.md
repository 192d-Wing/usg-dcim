# Getting Started — Developer Environment

The quickest setup runs the datastores in containers and the API and frontend
from source. A local Kubernetes cluster is optional; see
[Running on Kubernetes](#running-on-kubernetes).

## Prerequisites

| Tool | Version | Notes |
|---|---|---|
| [Podman](https://podman.io/) with Compose | latest | Podman Desktop includes both |
| [Go](https://go.dev/) | 1.26.9+ | API, collectors and services |
| [Node.js](https://nodejs.org/) | 24 | Frontend; the version CI uses |
| [rustup](https://rustup.rs/) | any | Only for the LIR web app (`packages/wren`), and for `task test`, `task lint` and `task fmt`, which include it |
| make | any | For the `make` shortcuts |
| [Task](https://taskfile.dev/) | 3+ | Optional; for the `task` shortcuts |
| [jq](https://jqlang.org/) | 1.6+ | Used by the SSO smoke test |

The commands here are for a POSIX shell. On Windows, use WSL or Git Bash.

## Clone

```bash
git clone https://github.com/192d-wing/usg-dcim.git
cd usg-dcim
```

## Start the stack

**1. Start Postgres and Redis:**

```bash
podman compose -f deploy/docker/docker-compose.yml up -d postgres redis
```

**2. Apply the migrations**, in `packages/otter-go`:

```bash
export DCIM_POSTGRES_DSN=postgres://dcim:dcim@localhost:5432/dcim
go run ./cmd/otter-go-migrate -cmd up
```

**3. Create the first administrator.** Follow
[First administrator](../DEPLOYMENT.md#first-administrator); for this setup a
local account is enough. There is no default password and no demo data.

**4. Start the API**, in `packages/otter-go`:

```bash
DCIM_POSTGRES_DSN_RAW=postgres://dcim:dcim@localhost:5432/dcim \
DCIM_REDIS_DSN=redis://localhost:6379/0 \
DCIM_JWT_SECRET=local-dev-only \
go run ./cmd/otter-go        # http://localhost:8000
```

**5. Start the frontend**, in another terminal at the repository root. It reloads
on changes and sends `/api` requests to the API on port 8000.

```bash
make finch
```

Open <http://localhost:5173> and sign in with the email and password from step 3.
To sign in through Keycloak instead, follow
[SSO smoke (Keycloak)](../DEPLOYMENT.md#sso-smoke-keycloak).

## Add a site collector

[Site collector (lab)](../DEPLOYMENT.md#site-collector-lab) runs the collector
from source against this API. For a site's DNS servers, see the
[site DNS bundle](../../deploy/docker/site-dns/README.md).

## Useful tasks

| Command | What it does |
|---|---|
| `make logs` / `make down` | Follow the logs of / stop the compose stack |
| `make finch` | Frontend dev server on :5173 |
| `task test` | Run every package's tests |
| `task lint` | Run every package's linter |
| `task fmt` | Format the finch and wren code |
| `task otter-go:test` | Run one package's tests |
| `task wren:build` | Build the LIR web app; see its [README](../../packages/wren/README.md) |

`task test` and `task lint` need the frontend packages installed; `make finch`
installs them.

## Running on Kubernetes

- **The whole application:** use the Helm chart. See
  [Helm + k3d smoke](../DEPLOYMENT.md#helm--k3d-smoke).
- **Without Helm:** the raw manifests. See
  [deploy/k8s/README.md](../../deploy/k8s/README.md), which also covers building
  images.

## Reset

This stops the stack and **deletes the local database**:

```bash
podman compose -f deploy/docker/docker-compose.yml --profile app --profile collector --profile sso down -v
```

## Troubleshooting

### The API exits at startup

Read its last log line:

- `oidc_init_failed`: `DCIM_OIDC_ISSUER` is set but Keycloak is not reachable or
  not ready yet. Wait, then start the API again.
- A panic or error that names `OTTER_GO_INSECURE_AUTH_STUB`: `DCIM_JWT_SECRET` is
  not set. Set it; do not use the stub.

### The API starts but requests fail

`curl http://localhost:8000/readyz` returns `db unavailable` when the API cannot
reach Postgres. Check that the container is up with `podman ps`.

### The collector stays `pending`

It turns healthy after its first heartbeat, about 30 seconds after starting. If
its log shows status 401, the token is wrong, was first used more than an hour
after enrollment, or belongs to a disabled or decommissioned collector. Enroll the
collector again, or enable it. Status 403 means that `collector_id` or `site_id`
in its config is not the one it was enrolled with.

## Architecture

See [ARCHITECTURE.md](../ARCHITECTURE.md).
