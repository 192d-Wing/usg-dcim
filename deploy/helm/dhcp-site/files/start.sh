#!/bin/sh
# Starts Kea from the configuration on the persistent volume, which
# config-write updates after each DCIM push. The chart's ConfigMap only
# fills a new volume. /var/lib/kea is the one directory Kea 3 accepts for
# its lease file.
set -eu
conf=/var/lib/kea/kea.conf

[ -s "$conf" ] || cp /etc/kea-seed/kea.conf "$conf"

listen=$KEA_INTERFACE
if [ "$KEA_FAMILY" = 6 ]; then
  # Kea answers relayed unicast only on addresses it is told about, and
  # the pod gets a new one each time.
  ip=$(echo "$POD_IPS" | tr , '\n' | grep : | head -n 1) || true
  if [ -z "$ip" ]; then
    echo "start.sh: the pod has no IPv6 address (got: $POD_IPS), which DHCPv6 needs" >&2
    exit 1
  fi
  listen=$KEA_INTERFACE/$ip
fi

# Kea rewrites the file in its own layout, so replace the value of
# "interfaces" wherever it is. The pattern cannot match
# "interfaces-config", whose value is an object.
tr '\n' ' ' <"$conf" |
  sed "s#\"interfaces\": *\[[^]]*\]#\"interfaces\": [ \"$listen\" ]#" >"$conf.new"
mv "$conf.new" "$conf"

exec "/usr/sbin/kea-dhcp$KEA_FAMILY" -c "$conf"
