# Kubernetes manifests (raw + kustomize)

For a complete installation, use the Helm chart in [`../helm/dcim`](../helm/dcim);
see [DEPLOYMENT.md](../../docs/DEPLOYMENT.md#production-kubernetes). For a site's
DNS and DHCP servers, use [`scripts/deploy-site.sh`](./scripts/deploy-site.sh),
which installs the [`dns-site`](../helm/dns-site/README.md) and
[`dhcp-site`](../helm/dhcp-site/README.md) charts.

This directory is for working without Helm:

| Path | Contents |
|---|---|
| [`central/`](./central/) | Postgres, Redis, Keycloak, the API, `lir`, finch, wren, heron, magpie, beagle and an nginx proxy |
| [`site42/`](./site42/) | Example site: badger, CoreDNS (auth), Hickory (recursive) and GoBGP in one pod |
| [`site-base/`](./site-base/) | A namespace only; nothing uses it |
| [`kind-config.yaml`](./kind-config.yaml) | kind cluster with ports 80, 443 and 5353 mapped to the host |
| [`scripts/`](./scripts/) | Helper scripts |

> [!IMPORTANT]
> `central/` has no scheduler (`otter-go-scheduler`), unlike the chart, and its
> `nginx-proxy` pod waits until you create the `nginx-proxy-tls` Secret.
>
> The two sets of files are maintained separately and nothing compares them. If
> you change one, check the other.

## Central stack

You need Podman, kubectl and [kind](https://kind.sigs.k8s.io/). Run the
commands from the repository root.

### 1. Create a cluster

Skip this if Podman Desktop already created one; its default name is also
`kind-cluster`.

```bash
export KIND_EXPERIMENTAL_PROVIDER=podman
kind create cluster --name kind-cluster --config deploy/k8s/kind-config.yaml
```

### 2. Build the images

The Go images are based on Iron Bank's UBI, which needs a login even to pull:

```bash
podman login registry1.dso.mil
```

Images that use `packages/shared-go` build from the repository root:

```bash
podman build -t dcim-finch:dev packages/finch
podman build -t dcim-wren:dev packages/wren
podman build -t dcim-badger:dev packages/badger
podman build -t dcim-otter-go:dev -f packages/otter-go/Containerfile .
podman build -t dcim-lir:dev -f packages/otter-go/Containerfile.lir .
podman build -t dcim-heron:dev -f packages/heron/Containerfile .
podman build -t dcim-magpie:dev -f packages/magpie/Containerfile .
podman build -t dcim-beagle:dev -f packages/beagle/Containerfile .
```

Then load them into the cluster:

```bash
for name in finch wren badger otter-go lir heron magpie beagle; do
  podman save "localhost/dcim-${name}:dev" -o "/tmp/dcim-${name}.tar"
  KIND_EXPERIMENTAL_PROVIDER=podman kind load image-archive "/tmp/dcim-${name}.tar" --name kind-cluster
  rm "/tmp/dcim-${name}.tar"
done
```

With PowerShell 7, `scripts/build-images.ps1` does both steps.

### 3. Deploy

```bash
kubectl apply -k deploy/k8s/central/
kubectl get pods -n dcim -w
```

All pods except `nginx-proxy` should reach `Running`. The API pod applies the
migrations first and retries until Postgres is up. Keycloak takes a minute or two.

### 4. Create the first administrator and sign in

Read [First administrator](../../docs/DEPLOYMENT.md#first-administrator), then
create a local account:

```bash
printf 'New admin password: '; read -rs PW; echo
printf '%s' "$PW" | kubectl -n dcim exec -i deploy/api -c api -- /otter-go-migrate -cmd bootstrap-admin -local-email you@example.mil
unset PW
```

Forward the frontend and open <http://localhost:8081>:

```bash
kubectl port-forward svc/finch 8081:80 -n dcim
```

LIR is at <http://localhost:8081/lir/>: finch passes `/lir` to `wren` and
`/api/v1/lir` to `lir`. The rules are in `central/finch.yaml`. After you change them,
restart finch.

SSO is not set up here: Keycloak identifies itself as
`https://keycloak.prod.dev.mil`, behind the nginx proxy. To try SSO, use the
compose setup in [SSO smoke](../../docs/DEPLOYMENT.md#sso-smoke-keycloak).

### After a code change

Build and load that image again as in step 2, then restart its Deployment, for
example:

```bash
kubectl rollout restart deployment/heron -n dcim
```

## Example site (`site42`)

The pod uses `hostNetwork` and `hostPID`, so DNS binds port 53 on the node. The
collector needs a DCIM API that the pod can reach. The config uses
`http://api.dcim.svc.cluster.local:8000`, the API that `central/` or the Helm
chart runs in the `dcim` namespace.

1. In DCIM, create the site, its two DNS servers (one `auth`, one `recursive`)
   and a collector (**Collectors → Enroll collector**).
2. In [`site42/configmaps.yaml`](./site42/configmaps.yaml), replace
   `collector_id`, `site_id` and the two server `id` values with yours.
3. Create an API token (user menu → **API tokens**) with the capabilities
   `collectors:ingest:write`, `dns:servers:bundle` and `dns:servers:update`. Save
   it as `deploy/docker/site-dns/token`, which Git ignores. The `enroll_...` token
   from step 1 is not enough here: it cannot fetch DNS configuration.
4. Create a certificate for Hickory. This one is self-signed, for a lab:

   ```bash
   mkdir -p deploy/docker/site-dns/tls
   openssl req -x509 -nodes -days 825 -newkey rsa:2048 \
     -keyout deploy/docker/site-dns/tls/tls.key.pem \
     -out deploy/docker/site-dns/tls/tls.crt.pem \
     -subj "/CN=dns.prod.dev.mil" -addext "subjectAltName=DNS:dns.prod.dev.mil"
   ```

5. Create the namespace and Secrets, then deploy:

   ```bash
   kubectl create namespace dcim-site42
   kubectl create secret generic collector-token -n dcim-site42 \
     --from-file=token=deploy/docker/site-dns/token
   kubectl create secret generic hickory-tls -n dcim-site42 \
     --from-file=tls.crt.pem=deploy/docker/site-dns/tls/tls.crt.pem \
     --from-file=tls.key.pem=deploy/docker/site-dns/tls/tls.key.pem
   kubectl apply -k deploy/k8s/site42/
   ```

The DNS containers restart until the collector has written their configuration.
The collector turns **healthy** in the UI after its first heartbeat, about 30
seconds after it starts.

For another site, copy the `site42` directory and replace `site42` in its files.

### Scripts for Windows

These need PowerShell 7 (`pwsh`):

- `scripts/setup-tls.ps1` creates `nginx-proxy-tls`, and the two Secrets above if
  their files exist.
- `scripts/enroll-site.ps1 -SiteCode CONUS-001` enrolls a collector at an existing
  site and creates its API token, in place of the collector in step 1 and the token
  in step 3. It asks for a local administrator's
  email and password.
- `scripts/port-forward.ps1` forwards the nginx proxy to ports 80, 443 and 53.

## Troubleshooting

```bash
kubectl get pods -n dcim
kubectl describe pod <pod-name> -n dcim
kubectl logs <pod-name> -n dcim
kubectl logs deploy/api -c migrate -n dcim
kubectl exec -n dcim deploy/postgres -- pg_isready -U dcim
```

`ErrImageNeverPull` or `ImagePullBackOff` on a `localhost/dcim-*` image means that
it is not loaded in the cluster; see step 2.

If the `site42` pod keeps restarting after the collector is healthy, check that
nothing else on the node uses port 53.

## Cleanup

This deletes the workloads **and the database**:

```bash
kubectl delete namespace dcim dcim-site42
```
