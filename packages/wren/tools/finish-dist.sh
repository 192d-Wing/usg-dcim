#!/bin/sh
# Trunk post_build hook. Writes index.console.html, which differs from
# index.html only in <base href>, and checks what nginx relies on.
set -eu
cd "$TRUNK_STAGING_DIR"

die() { echo "finish-dist: $*" >&2; exit 1; }

[ "$(grep -c '<base href="/lir/"' index.html)" -eq 1 ] || die 'index.html needs one <base href="/lir/">'
sed 's#<base href="/lir/"#<base href="/t/lir/"#' index.html > index.console.html

# `trunk serve` adds its own reload script, so the rest is for real builds.
[ "${TRUNK_PROFILE:-}" = release ] || exit 0

perl "$TRUNK_SOURCE_DIR/tools/csp-hash.pl" index.html > /dev/null

# nginx serves every file except the entry pages as immutable, so each name
# must carry a content hash.
find . -type f ! -name index.html ! -name index.console.html | while read -r f; do
  echo "$f" | grep -Eq '^\./[A-Za-z0-9._-]*-[0-9a-f]{8,}[A-Za-z0-9._-]*$' || die "no content hash in file name: $f"
done
