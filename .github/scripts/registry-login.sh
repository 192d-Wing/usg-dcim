#!/usr/bin/env bash
# Logs podman in to a container registry, and tries again when the registry
# cannot be reached.
#
#   REGISTRY_USER=... REGISTRY_PASSWORD=... registry-login.sh <registry>
#
# Only network failures and 5xx answers are retried. Rejected credentials fail
# at once: every image job logs in, and repeated bad logins can lock the account.
set -euo pipefail

registry=${1:?usage: registry-login.sh <registry>}
read -r -a waits <<<"${RETRY_WAITS:-10 20 40 60}"

if [[ -z ${REGISTRY_USER:-} || -z ${REGISTRY_PASSWORD:-} ]]; then
  echo "::error::No credentials for $registry. Fork runs get no secrets, and Dependabot runs need their own."
  exit 1
fi

# podman and buildah both read this variable, in this step and the later ones.
export REGISTRY_AUTH_FILE="${RUNNER_TEMP:?}/containers-auth.json"

transient='timeout|deadline exceeded|connection (refused|reset)|no such host|temporary failure|network is unreachable|no route to host|EOF|(HTTP status:|status code from registry) 5[0-9][0-9]'

for ((try = 0; ; try++)); do
  if out=$(podman login --username "$REGISTRY_USER" --password-stdin "$registry" 2>&1 <<<"$REGISTRY_PASSWORD"); then
    echo "$out"
    echo "REGISTRY_AUTH_FILE=$REGISTRY_AUTH_FILE" >>"${GITHUB_ENV:?}"
    exit 0
  fi
  echo "$out"
  if ! grep -qiE "$transient" <<<"$out"; then
    echo "::error::Login to $registry failed. Not a network failure, so not retried."
    exit 1
  fi
  if ((try >= ${#waits[@]})); then
    echo "::error::Could not reach $registry after $((try + 1)) attempts."
    exit 1
  fi
  echo "Could not reach $registry (attempt $((try + 1))). Next attempt in ${waits[try]} s."
  sleep "${waits[try]}"
done
