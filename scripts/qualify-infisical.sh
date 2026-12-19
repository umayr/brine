#!/usr/bin/env bash
# Fresh synthetic provider only: internal network, no published ports, no mounts.
set -euo pipefail
: "${BRINE_DISPOSABLE_DOCKER_CONTEXT:?set to a dedicated disposable Docker context}"
case "$BRINE_DISPOSABLE_DOCKER_CONTEXT" in default|desktop-linux|orbstack) echo 'refusing shared default engine' >&2; exit 2;; esac
cd "$(dirname "$0")/.."
docker=(docker --context "$BRINE_DISPOSABLE_DOCKER_CONTEXT")
arch=$("${docker[@]}" info --format '{{.Architecture}}');case "$arch" in aarch64|arm64) arch=arm64;;x86_64|amd64) arch=amd64;;*) exit 2;;esac
umask 077; tmp=$(mktemp -d); project="brine-infisical-$(openssl rand -hex 8)"; compose=("${docker[@]}" compose -p "$project" -f "$tmp/compose.yaml")
cleanup() {
  local status=$?
  set +e
  "${compose[@]}" down --volumes >/dev/null || status=1
  rm -rf -- "$tmp" || status=1
  exit "$status"
}
trap cleanup EXIT
export INSTANCE_SETUP_TOKEN=$(openssl rand -hex 16) DB_PASSWORD=$(openssl rand -hex 24) AUTH_SECRET=$(openssl rand -base64 32) ENCRYPTION_KEY=$(openssl rand -hex 16)
printf '%s\n' 'services:
  db:
    image: postgres:14-alpine
    environment:
      POSTGRES_PASSWORD: ${DB_PASSWORD}
      POSTGRES_DB: infisical
      POSTGRES_USER: infisical
    healthcheck:
      test: [CMD, pg_isready, -U, infisical]
      interval: 2s
      timeout: 5s
      retries: 40
  redis:
    image: redis:7-alpine
  app:
    image: infisical/infisical:v0.167.16@sha256:78de4d7c1a73df952234867c6371f4e533ce7e894879c8fe2fd1d5e105fd37dc
    depends_on:
      db: {condition: service_healthy}
      redis: {condition: service_started}
    environment:
      NODE_ENV: production
      SITE_URL: http://127.0.0.1:8080
      DB_CONNECTION_URI: postgresql://infisical:${DB_PASSWORD}@db:5432/infisical
      REDIS_URL: redis://redis:6379
      INSTANCE_SETUP_TOKEN: ${INSTANCE_SETUP_TOKEN}
      AUTH_SECRET: ${AUTH_SECRET}
      ENCRYPTION_KEY: ${ENCRYPTION_KEY}
      TELEMETRY_ENABLED: "false"
networks:
  default: {internal: true}' > "$tmp/compose.yaml"
[[ $# -eq 0 ]] || { echo "usage: $0" >&2; exit 2; }
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tmp/provider.test" ./internal/secrets
"${compose[@]}" up -d; cid=$("${compose[@]}" ps -q app); test -n "$cid"
ready=false; for ((i=0;i<100;i++)); do if "${docker[@]}" exec "$cid" node -e 'fetch("http://127.0.0.1:8080/api/status").then(r=>process.exit(r.ok?0:1)).catch(()=>process.exit(1))' 2>/dev/null; then ready=true; break; fi; sleep 2; done
[[ $ready == true ]] || { echo 'Infisical did not become ready' >&2; exit 1; }
export BRINE_DISPOSABLE_INFISICAL_SETUP=$INSTANCE_SETUP_TOKEN
COPYFILE_DISABLE=1 tar -C "$tmp" -cf - provider.test | "${docker[@]}" run --rm -i --network "container:$cid" -e BRINE_DISPOSABLE_INFISICAL_SETUP alpine:3.22 sh -ec 'cd /tmp; tar xf -; ./provider.test -test.v -test.run "^TestDisposableInfisical$"'
