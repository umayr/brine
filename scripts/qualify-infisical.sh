#!/usr/bin/env bash
# Fresh synthetic provider only: internal network and no published ports. Default
# mode needs no mounts. --broker additionally grants the trusted test process
# the disposable engine socket and a unique directory on that engine's VM.
set -euo pipefail
: "${BRINE_DISPOSABLE_DOCKER_CONTEXT:?set to a dedicated disposable Docker context}"
case "$BRINE_DISPOSABLE_DOCKER_CONTEXT" in default|desktop-linux|orbstack) echo 'refusing shared default engine' >&2; exit 2;; esac
cd "$(dirname "$0")/.."
docker=(docker --context "$BRINE_DISPOSABLE_DOCKER_CONTEXT")
arch=$("${docker[@]}" info --format '{{.Architecture}}');case "$arch" in aarch64|arm64) arch=arm64;;x86_64|amd64) arch=amd64;;*) exit 2;;esac
umask 077; tmp=$(mktemp -d); project="brine-infisical-$(openssl rand -hex 8)"; compose=("${docker[@]}" compose -p "$project" -f "$tmp/compose.yaml")
server_pid=
cleanup() {
  local status=$? server_id running
  set +e
  if [[ -n $server_pid || -s "$tmp/browser.cid" ]]; then
    if [[ -s "$tmp/browser.cid" ]]; then
      server_id=$(<"$tmp/browser.cid")
      if [[ $server_id =~ ^[0-9a-f]{64}$ ]] && running=$("${docker[@]}" ps -aq --no-trunc --filter "id=$server_id"); then
        if [[ $running == "$server_id" ]] && ! "${docker[@]}" rm -f "$server_id" >/dev/null; then
          running=$("${docker[@]}" ps -aq --no-trunc --filter "id=$server_id") && [[ -z $running ]] || status=1
        fi
      else
        status=1
      fi
    elif kill -0 "$server_pid" 2>/dev/null; then
      echo "Browser server creation unconfirmed for $project; inspect the disposable daemon" >&2
      status=1
    fi
    if [[ -n $server_pid ]]; then
      kill "$server_pid" 2>/dev/null
      wait "$server_pid" 2>/dev/null
    fi
  fi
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
case "${1:-provider}" in
provider) CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tmp/provider.test" ./internal/secrets;;
--broker|--browser)
  : "${BRINE_BROKER_TOOL_DIR:?supply released dill, pkl and dill.pkl directory}"
  [[ $BRINE_DISPOSABLE_DOCKER_CONTEXT == colima-paired-fc-docker && $("${docker[@]}" info --format '{{.Name}}') == colima-paired-fc-docker && $arch == arm64 ]]
  "${docker[@]}" image inspect nginx:alpine >/dev/null
  cp "$BRINE_BROKER_TOOL_DIR/dill-linux-arm64" "$tmp/dill"
  cp "$BRINE_BROKER_TOOL_DIR/pkl-linux-aarch64" "$tmp/pkl"
  cp "$BRINE_BROKER_TOOL_DIR/dill.pkl" "$tmp/dill.pkl"
  (cd "$tmp" && shasum -a 256 -c <<'SUMS'
d6f06861cc98dd53e4bc5abbb715513b52cb400d54ab5ee13df4dae919d43798  dill
7ef10e743daa921fb94ae7bdb9ec6986f362bf250c55814b9ea2aeb13f2d083e  pkl
37b6783871573cdbf928bd0914d1ec8e894c1edf4944c7fec1b80d52a9643e64  dill.pkl
SUMS
  )
  pkg=./internal/brokerapp
  if [[ $1 == --browser ]]; then
    pkg=./internal/web
    test -d node_modules/playwright-core
    openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=brine-disposable-client -keyout "$tmp/browser-client.key" -out "$tmp/browser-client.crt" >/dev/null 2>&1
  fi
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tmp/broker.test" "$pkg"
  "${docker[@]}" run --rm --network none --pull never --entrypoint cat docker@sha256:625d9431a9f54c5a2bc90f24f0e1c3d55b1349fd857dd85035f98c2c9acbdd4d /usr/local/bin/docker > "$tmp/docker"
  chmod 700 "$tmp/docker";;
*) exit 2;;
esac
"${compose[@]}" up -d; cid=$("${compose[@]}" ps -q app); test -n "$cid"
ready=false; for ((i=0;i<100;i++)); do if "${docker[@]}" exec "$cid" node -e 'fetch("http://127.0.0.1:8080/api/status").then(r=>process.exit(r.ok?0:1)).catch(()=>process.exit(1))' 2>/dev/null; then ready=true; break; fi; sleep 2; done
[[ $ready == true ]] || { echo 'Infisical did not become ready' >&2; exit 1; }
export BRINE_DISPOSABLE_INFISICAL_SETUP=$INSTANCE_SETUP_TOKEN
if [[ ${1:-provider} == --browser ]]; then
  mkdir -p bin
  root=/srv/$project; outdir=$(mktemp -d "$PWD/bin/browser-infisical.XXXXXXXX"); printf 'Browser artifacts: %s\n' "$outdir"
  COPYFILE_DISABLE=1 tar -C "$tmp" -cf - broker.test dill pkl dill.pkl docker browser-client.crt | "${docker[@]}" run --rm -i --pull never --cidfile "$tmp/browser.cid" --label "brine.fixture=$project" --network "container:$cid" -v "$root:$root" --mount type=bind,src=/var/run/docker.sock,dst=/var/run/docker.sock -e BROKER_TEST_ROOT="$root" -e BRINE_DISPOSABLE_INFISICAL_SETUP -e BRINE_BROKER_RUNTIME_TEST=1 -e BRINE_BROKER_RUNTIME_PROVIDER=infisical golang@sha256:9d04cecbc3a5e9781700b86e19d52cb120f13a4bd201f5efb35de29e4c25ba1d sh -ec 'cd "$BROKER_TEST_ROOT"; chmod 700 .; tar xf -; export PATH="$PWD:$PATH"; ./broker.test -test.run "^TestBrokerRuntimeBrowserLocalFile$" -test.v -test.timeout 6m' > "$outdir/server.log" 2>&1 &
  server_pid=$!
  for ((i=0;i<120;i++)); do grep -q '^RUNTIME_BROWSER_CERT=' "$outdir/server.log" && break; kill -0 "$server_pid" 2>/dev/null || break; sleep 1; done
  port=$(awk -F= '/^RUNTIME_BROWSER_PORT=/{print $2}' "$outdir/server.log"); [[ $port =~ ^[0-9]+$ ]]
  awk '/^RUNTIME_BROWSER_CERT=/{sub(/^[^=]+=/, "");print}' "$outdir/server.log" | openssl base64 -d -A > "$tmp/server.crt"
  COPYFILE_DISABLE=1 tar -cf - node_modules/playwright node_modules/playwright-core scripts/verify-broker-runtime-browser.cjs -C "$tmp" browser-client.crt browser-client.key server.crt | "${docker[@]}" run --rm -i --pull never --network "container:$cid" -e PORT="$port" mcr.microsoft.com/playwright@sha256:9beb546099e11f52d62e505537914870e01a67e0e6b00ae41da4775324e73dbe sh -ec 'cd /tmp; tar xf -; BRINE_BROKER_BROWSER_MODULE=/tmp/node_modules/playwright NODE_EXTRA_CA_CERTS=/tmp/server.crt node scripts/verify-broker-runtime-browser.cjs "https://127.0.0.1:$PORT" browser-client.crt browser-client.key server.crt ui runtime-infisical >&2; tar cf - ui-*.png' | tar -xf - -C "$outdir"
  server_status=0
  wait "$server_pid" || server_status=$?
  server_pid=
  [[ $server_status -eq 0 ]] || exit "$server_status"
  grep -F 'PASS production browser -> runtime-infisical' "$outdir/server.log"; exit
fi
if [[ ${1:-provider} == --broker ]]; then
  # Retain this unique private target directory for journal inspection. The
  # manager and the Docker daemon must see identical absolute bind paths.
  root=/srv/$project
  printf 'Disposable target root: %s\n' "$root"
  COPYFILE_DISABLE=1 tar -C "$tmp" -cf - broker.test dill pkl dill.pkl docker | "${docker[@]}" run --rm -i --pull never --network "container:$cid" -v "$root:$root" --mount type=bind,src=/var/run/docker.sock,dst=/var/run/docker.sock -e BROKER_TEST_ROOT="$root" -e BRINE_DISPOSABLE_INFISICAL_SETUP -e BRINE_BROKER_RUNTIME_TEST=1 -e BRINE_BROKER_RUNTIME_PROVIDER=infisical golang@sha256:9d04cecbc3a5e9781700b86e19d52cb120f13a4bd201f5efb35de29e4c25ba1d sh -ec 'cd "$BROKER_TEST_ROOT"; chmod 700 .; tar xf -; export PATH="$PWD:$PATH"; ./broker.test -test.run "^TestBrokerRuntimeLocalFile$" -test.v -test.timeout 5m'
  exit
fi
COPYFILE_DISABLE=1 tar -C "$tmp" -cf - provider.test | "${docker[@]}" run --rm -i --network "container:$cid" -e BRINE_DISPOSABLE_INFISICAL_SETUP alpine:3.22 sh -ec 'cd /tmp; tar xf -; ./provider.test -test.v -test.run "^TestDisposableInfisical$"'
