#!/usr/bin/env bash
# The local compose fleet's leaf TLS (ADR-0016): its own CA and the hub's certificate, for
# the name the leaves dial ("hub"), in hack/compose/.tls (not in Git). Idempotent: nothing
# is issued again once there. `make dev-up` runs it before starting the containers.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
dir="$here/.tls"
creds() { (cd "$here/../../agent" && go run ./cmd/orbit-creds "$@" -keys "$dir"); }

mkdir -p "$dir"
if [ ! -f "$dir/leaf-ca.crt" ]; then
  creds tls-ca 2>/dev/null
  echo "==> compose leaf CA created in $dir"
fi
if [ ! -f "$dir/hub-cert" ]; then
  creds tls-hub -san hub -out-cert "$dir/hub-cert" -out-key "$dir/hub-private"
  echo "==> compose hub leaf certificate for \"hub\""
fi
