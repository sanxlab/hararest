#!/bin/sh
# Compares this server with the Node server in $NODE_IMAGE on everything in
# cmd/parity/testdata, or on the scenario files given as arguments.
# Neither server can reach the internet.
set -eu
cd "$(dirname "$0")"
image=${NODE_IMAGE:-localhost/hararest-ref:node}
network=hararest-parity
podman network exists "$network" || podman network create --internal --disable-dns --subnet 93.184.215.0/24 "$network" >/dev/null
[ $# -gt 0 ] || set -- cmd/parity/testdata/*.json
out=$(mktemp -d)
chmod 755 "$out"
trap 'rm -rf "$out"' EXIT
CGO_ENABLED=0 go build -o "$out/parity" ./cmd/parity
if [ -n "${HARAREST:-}" ]; then cp "$HARAREST" "$out/hararest"; else CGO_ENABLED=0 go build -o "$out/hararest" ./cmd/hararest; fi
mkdir "$out/assets"
CGO_ENABLED=0 go run ./cmd/emojis "$out/assets/emojis.zip" ../vendor/quote-api/assets/emoji/*.json.gz
cp ../vendor/quote-api/assets/pattern_02.png "$out/assets/pattern.png"
podman run --rm --network "$network" --dns 127.0.0.1 --dns-search . --sysctl net.ipv4.ip_unprivileged_port_start=0 \
  --user node --memory 1g --pids-limit 400 --entrypoint /parity/parity \
  -v "$out:/parity:ro,Z" -v "$out/assets:/app/assets:ro,Z" -v "$PWD:/work:ro,z" -w /work "$image" "$@"
