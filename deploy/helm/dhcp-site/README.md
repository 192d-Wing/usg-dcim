# dhcp-site

Per-`DhcpServer` Helm release that exposes a Kea Control Agent (and
optionally `kea-dhcp6`) via a `type: LoadBalancer` Service pinned to
an anycast IP through Cilium LB-IPAM, advertised by Cilium BGP.

**Scope:** the *control plane* (the URL DCIM stores in
`DhcpServer.kea_url`) and DHCPv6 unicast. **DHCPv4 is intentionally
not exposed here** — its broadcast nature requires DHCP Relay
(RFC 1542) at the router, which is a router-side configuration and out
of scope for this chart.

## Install

Operator-supplied values from a `DhcpServer` row + chosen anycast IP(s).
The regiondeploy auto-renderer was retired; populate the values file
by hand or via whatever tooling owns site bring-up.

```bash
# Operator-owned: Kea config + auth (chart does not generate these).
kubectl -n dcim-dhcp create configmap kea-ctrl-agent-config \
  --from-file=kea-ctrl-agent.conf=/path/to/kea-ctrl-agent.conf
kubectl -n dcim-dhcp create secret generic kea-ctrl-agent-auth \
  --from-file=auth.csv=/path/to/auth.csv

helm install dhcp-<server-name> deploy/helm/dhcp-site \
  --namespace dcim-dhcp --create-namespace \
  -f values-<server-name>.yaml
```

After install, update the `DhcpServer.kea_url` row in DCIM to point at
the anycast IP (e.g. `https://192.0.2.67:8000`) so the worker calls
the LB-pinned endpoint.

## Prerequisites

- Cilium with BGP control plane + LB-IPAM enabled in the site cluster.
- A `CiliumBGPAdvertisement` matching `dcim.io/bgp-advertise=true`
  (umbrella PR 70 ships one; site clusters need their own).
- Operator-managed `ConfigMap` containing `kea-ctrl-agent.conf` and
  `Secret` containing Kea's basic-auth CSV.
- Optional TLS Secret (`tls.crt` + `tls.key`) for HTTPS Kea REST.

## Kea requirements for DCIM push and diff

DCIM pushes scopes with Kea commands. Each DHCP daemon it pushes to
needs two hook libraries in its own config (`Dhcp4` / `Dhcp6`, not the
Control Agent's):

```json
"hooks-libraries": [
  { "library": "/usr/lib/kea/hooks/libdhcp_subnet_cmds.so" },
  { "library": "/usr/lib/kea/hooks/libdhcp_host_cmds.so" }
]
```

| Library | Used for | Without it |
|---|---|---|
| `subnet_cmds` | Subnets, pools, options | Push fails with status `unsupported`. |
| `host_cmds` | Reservations | A scope with reservations gets its subnet, but the push reports `unsupported` and sends no reservations. Diff cannot read them, so it never reports `in_sync`. |

- **Version.** DCIM's reservation commands need Kea 2.4 or later. Both
  libraries are part of the open source Kea 3.0 images; in older releases,
  including the 2.6.1 images this chart defaults to, ISC shipped them
  separately to subscribers. Tested with Kea 3.0.0. The library path
  depends on the image.
- **No hosts database is needed.** DCIM keeps reservations in Kea's
  running configuration (`operation-target: memory`) and saves them with
  `config-write`. It does not read or change reservations in a hosts
  database.
- **The config file must be writable by Kea.** Otherwise `config-write`
  fails, the push reports an error, and a restart undoes the change. This
  chart mounts `/etc/kea` read-only from a ConfigMap, so that is what
  happens with it as it stands.
- **One daemon per `kea_url`.** A push changes only the daemon that
  answers it. With more than one replica behind the address, as with this
  chart's default `replicaCount: 2`, the others do not get the change.
- **DCIM owns every subnet it pushes.** Reservations added to such a
  subnet outside DCIM show up as drift, and the next push removes them,
  including ones DCIM cannot express (by client ID, circuit ID or flex ID).

## What this chart does NOT do

- **Generate Kea config.** PR 72 mounts what the operator provides.
  A future PR can mirror the DNS bundle pipeline
  (`/api/v1/dhcp/servers/{id}/bundle`).
- **Expose DHCPv4 broadcast.** Use a router-side DHCP relay agent
  pointing at the Service's anycast IP for DHCPv4.
- **Manage Kea HA / database backend.** Operator chooses
  memfile / MySQL / PostgreSQL through their Kea config.
