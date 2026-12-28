#!/bin/sh
# Fetch the pinned build tools into .tools/ and verify each download against
# tools/toolchain.lock before unpacking it. Any mismatch stops the build.
#
#   tools/fetch-tools.sh                 install for this machine
#   tools/fetch-tools.sh --verify-all    download and check every platform's
#                                        files; installs and runs nothing
#
# Compliance: NIST 800-53 SR-11, SI-7 (pinned tools, integrity checked before
# use). It does not prove who built them: the digests are from the same releases.
set -eu

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
lock="$here/toolchain.lock"
root="$(dirname -- "$here")/.tools"

die() { echo "fetch-tools: $*" >&2; exit 1; }

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | cut -d' ' -f1
  else
    shasum -a 256 "$1" | cut -d' ' -f1
  fi
}

# fetch <url> <sha256> <output file>
fetch() {
  case "$1" in
    https://github.com/trunk-rs/trunk/releases/download/*) ;;
    https://github.com/tailwindlabs/tailwindcss/releases/download/*) ;;
    https://github.com/wasm-bindgen/wasm-bindgen/releases/download/*) ;;
    https://github.com/WebAssembly/binaryen/releases/download/*) ;;
    *) die "not an approved release URL: $1" ;;
  esac
  [ "${#2}" -eq 64 ] || die "bad SHA-256 in $lock for $1"
  curl --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL --retry 3 -o "$3" "$1" \
    || die "download failed: $1"
  got=$(sha256_of "$3")
  if [ "$got" != "$2" ]; then
    rm -f "$3"
    die "SHA-256 mismatch for $1
  expected $2
  got      $got"
  fi
}

case "${1:-}" in
  --verify-all)
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    grep -Ev '^(#|$)' "$lock" > "$tmp/lock"
    while read -r tool version platform sha url; do
      fetch "$url" "$sha" "$tmp/file"
      echo "ok  $tool $version $platform"
      rm -f "$tmp/file"
    done < "$tmp/lock"
    exit 0
    ;;
  '') ;;
  *) die "unknown argument: $1" ;;
esac

case "$(uname -s)/$(uname -m)" in
  Darwin/arm64) platform=macos-arm64 ;;
  Darwin/x86_64) platform=macos-x64 ;;
  Linux/aarch64 | Linux/arm64) platform=linux-arm64 ;;
  Linux/x86_64) platform=linux-x64 ;;
  *) die "no pinned tools for $(uname -s)/$(uname -m)" ;;
esac

# The stamp ties an installed set to this exact lock file and platform.
stamp="$platform $(sha256_of "$lock")"
if [ -f "$root/stamp" ] && [ "$(cat "$root/stamp")" = "$stamp" ]; then
  exit 0
fi

new="$root.new"
rm -rf "$new"
mkdir -p "$new/bin" "$new/lib" "$new/dl"
trap 'rm -rf "$new"' EXIT

grep -Ev '^(#|$)' "$lock" > "$new/lock"
found=0
while read -r tool version plat sha url; do
  [ "$plat" = "$platform" ] || continue
  echo "fetch-tools: $tool $version ($plat)" >&2
  file="$new/dl/$tool"
  fetch "$url" "$sha" "$file"
  case "$tool" in
    tailwindcss) cp "$file" "$new/bin/tailwindcss" ;;
    trunk) tar -xzf "$file" -C "$new/bin" trunk ;;
    wasm-bindgen)
      mkdir "$new/dl/wb"
      tar -xzf "$file" -C "$new/dl/wb"
      cp "$new"/dl/wb/*/wasm-bindgen "$new"/dl/wb/*/wasm-bindgen-test-runner "$new/bin/"
      ;;
    binaryen)
      mkdir "$new/dl/by"
      tar -xzf "$file" -C "$new/dl/by"
      cp "$new"/dl/by/*/bin/wasm-opt "$new/bin/"
      # wasm-opt on macOS loads ../lib/libbinaryen.dylib.
      cp "$new"/dl/by/*/lib/*.dylib "$new/lib/" 2>/dev/null || true
      ;;
    *) die "unknown tool in $lock: $tool" ;;
  esac
  found=$((found + 1))
done < "$new/lock"
[ "$found" -eq 4 ] || die "expected 4 tools for $platform, found $found"

chmod 0755 "$new"/bin/*
rm -rf "$new/dl" "$new/lock"
echo "$stamp" > "$new/stamp"
rm -rf "$root"
mv "$new" "$root"
trap - EXIT
