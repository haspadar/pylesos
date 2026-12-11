#!/usr/bin/env bash
set -euo pipefail

fixture=$(mktemp -d)
fixture_pid=
project="pylesos-check-$$"
compose=(docker compose -p "$project" -f compose.yaml -f "$fixture/compose.yaml")
cleanup() {
    local status=$?
    if (( status != 0 )); then
        "${compose[@]}" logs >&2 || true
    fi
    "${compose[@]}" down >&2 || true
    if [[ -n "$fixture_pid" ]]; then
        kill "$fixture_pid" 2>/dev/null || true
    fi
    rm -rf "$fixture"
}
trap cleanup EXIT

mkdir "$fixture/site"
printf '<!doctype html><h1>Container check</h1>\n' > "$fixture/site/index.html"
python3 -m http.server 3031 --directory "$fixture/site" &
fixture_pid=$!

image=$(docker compose config --images)
cat > "$fixture/compose.yaml" <<YAML
services:
  pylesos:
    image: $image
    ports: !override
      - "127.0.0.1::3030"
YAML
# Docker Desktop supplies host.docker.internal itself.
if [[ "$(uname -s)" == Linux ]]; then
    cat >> "$fixture/compose.yaml" <<'YAML'
    extra_hosts:
      - "host.docker.internal:host-gateway"
YAML
fi

"${compose[@]}" up -d --no-build --pull never
api="http://$("${compose[@]}" port pylesos 3030)/fetch"
url=http://host.docker.internal:3031/
curl --retry 10 --retry-connrefused --retry-delay 1 --max-time 10 -sS -o /dev/null "$api"
curl --fail-with-body --max-time 15 -sS "$api" -H 'Content-Type: application/json' \
    -d "{\"request\":{\"url\":\"$url\"}}" |
    jq -e '.status == 200 and (.body | contains("<h1>Container check</h1>"))'
curl --fail-with-body --max-time 45 -sS "$api" -H 'Content-Type: application/json' \
    -d "{\"mode\":\"browser\",\"request\":{\"url\":\"$url\"},\"result\":{\"type\":\"text\",\"selector\":\"h1\"}}" |
    jq -e '.status == 200 and .body == "Container check"'
