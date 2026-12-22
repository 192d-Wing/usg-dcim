# dhcp-site

One Kea DHCP daemon for one `DhcpServer` row, on the site cluster. DCIM
pushes scopes and reservations to it over Kea's HTTP API, and it keeps
them, with its leases, on a persistent volume.

A `type: LoadBalancer` Service puts it on an anycast IP through Cilium
LB-IPAM, advertised by Cilium BGP.

- **One release is one daemon**, DHCPv4 or DHCPv6 (`server.family`),
  because one `kea_url` can only reach one. A site with both needs two
  releases and two `DhcpServer` rows.
- **Relayed DHCP only.** Broadcast and multicast do not reach a Service.
  Point the DHCP relay on the site's routers (`ip helper-address` or
  equivalent) at the anycast IP.

## Install

```bash
# The login DCIM uses, in clear text (Kea compares it itself).
kubectl -n dcim-dhcp create secret generic kea-api-auth \
  --from-literal=username=kea --from-file=password=/path/to/password

helm install dhcp-<server-name> deploy/helm/dhcp-site \
  --namespace dcim-dhcp \
  -f values-<server-name>.yaml
```

The password file must not end in a newline. A minimal values file:

```yaml
server:
  id: <DhcpServer.id>
  name: site1-dhcp4
  family: 4
service:
  anycastIPs: ["192.0.2.67"]
```

Then set `kea_url` on the `DhcpServer` in DCIM to the anycast IP (e.g.
`http://192.0.2.67:8000`), with the same username and password.

[`deploy-site.sh`](../../k8s/scripts/deploy-site.sh) does the cluster
part of this for you.

## Prerequisites

- Cilium with BGP control plane + LB-IPAM enabled in the site cluster.
- A `CiliumBGPAdvertisement` matching `dcim.io/bgp-advertise=true`
  (umbrella PR 70 ships one; site clusters need their own).
- A storage class for the volume. If its volumes are tied to one node, so
  is the pod.
- For DHCPv6, a cluster that gives pods IPv6 addresses.
- For HTTPS (`api.tls`), a Secret with `tls.crt`, `tls.key` and `ca.crt`.
  DCIM must trust the issuer through its system certificates. Without
  TLS the password crosses the network in clear text.

## Availability

There is always one pod. A push reaches one daemon and Kea does not copy
its configuration to others, so a second replica would answer clients with
outdated scopes. While the pod restarts or moves, new clients get no
address; clients with a lease keep it until it expires.

After the pod moves, a cluster that uses kube-proxy can keep sending a
relay's packets to the old pod, because relays always use the same source
port. The relay then gets no answer. In our tests on k3s this happened
after 2 of 5 restarts. On the node, this clears it:

```bash
conntrack -D -p udp --dport 67             # DHCPv4
conntrack -D -f ipv6 -p udp --dport 547    # DHCPv6
```

We have not tested whether Cilium's own service handling is affected.

## Changing Kea's configuration

The chart's configuration, including `kea.extraConfig`, `api.port`,
`api.tls.enabled` and the anycast IP that DHCPv4 clients renew with, only
fills a **new** volume. From then on the file on the volume is the one
that counts, because it holds what DCIM pushed. `helm upgrade` does not
change it.

To apply changed values, remove the file and restart the pod:

```bash
kubectl -n dcim-dhcp exec dhcp-<server-name>-0 -- rm /var/lib/kea/kea.conf
kubectl -n dcim-dhcp delete pod dhcp-<server-name>-0
```

Leases are kept, but Kea then has **no subnets**: push every scope of this
server from DCIM again right away. DCIM adds them back with the same IDs.

Kea reads the password at startup, so restart the pod after changing the
Secret.

## Kea requirements for DCIM push and diff

This chart meets all of these. They matter if you replace the image or the
configuration, or use a Kea server from elsewhere.

DCIM pushes scopes with Kea commands. Each daemon needs two hook libraries
in its own config (`Dhcp4` / `Dhcp6`):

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
  libraries are part of the open source Kea 3.0 images; for older releases
  ISC shipped them separately to subscribers. Tested with Kea 3.0.0 and
  3.0.2. The library path depends on the image.
- **No hosts database is needed.** DCIM keeps reservations in Kea's
  running configuration (`operation-target: memory`) and saves them with
  `config-write`. It does not read or change reservations in a hosts
  database.
- **The config file must be writable by Kea.** Otherwise `config-write`
  fails, the push reports an error, and a restart undoes the change.
- **One daemon per `kea_url`.** A push changes only the daemon that
  answers it.
- **DCIM owns every subnet it pushes.** Reservations added to such a
  subnet outside DCIM show up as drift, and the next push removes them,
  including ones DCIM cannot express (by client ID, circuit ID or flex ID).

## Upgrading from 0.1

Version 0.1 ran a Kea Control Agent with images that are not published, so
it could not start with its defaults. 0.2 has no Control Agent: Kea 3.0
serves the API itself. Old values stop the install with an error:

| 0.1 | 0.2 |
|---|---|
| `server.dhcpv6` | `server.family: 6` |
| `image.ctrlAgent`, `image.dhcp6` | `image.repository`, `image.tag` |
| `ctrlAgent.port`, `ctrlAgent.tls` | `api.port`, `api.tls` |
| `ctrlAgent.basicAuth` (`auth.csv`) | `api.auth.secretName` (`username`, `password`) |
| `ctrlAgent.configMapName` | `kea.extraConfig`, for daemon settings |
| `replicaCount` | none, always 1 |

0.1 kept nothing on disk, so there are no leases to move. Push the scopes
from DCIM after the upgrade.

## What this chart does NOT do

- **Serve clients without a relay.**
- **Manage Kea HA or a database backend.** Leases are in a file on the
  volume.
