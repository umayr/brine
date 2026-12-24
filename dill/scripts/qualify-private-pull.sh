#!/usr/bin/env bash
# Exercises operator-side preparation, only on disposable hosted CI or an engine
# the caller says is disposable (BRINE_DISPOSABLE_ENGINE=yes).
set -Eeuo pipefail
cd "$(dirname "$0")/.."
umask 077
[[ ${BRINE_DISPOSABLE_ENGINE:-} == yes || ( ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ) ]] || exit 2
[[ $(uname -s) == Linux && ${DILL_TEST_PRIVATE_PULL:-} == yes ]] || exit 2
engine=${1:?docker or podman}
case "$engine" in docker|podman);; *) exit 2;; esac
[[ -S /var/run/docker.sock && -z ${DOCKER_CONTEXT:-} && -z ${CONTAINER_HOST:-} && -z ${DOCKER_HOST:-} ]] || exit 2
d=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/private-pull.XXXXXXXX")
stack="dillprivate$(basename "$d" | tr -dc 'a-z0-9')"
mkdir "$d/client" "$d/auth" "$d/build" "$d/empty"
printf '{}\n' >"$d/empty/config.json"
export DOCKER_HOST=unix:///var/run/docker.sock DOCKER_CONFIG="$d/client"
if [[ $engine == podman ]]; then
  [[ ${PODMAN_SOCKET:-} == unix://* && -S ${PODMAN_SOCKET#unix://} ]] || exit 2
fi
cleanup() {
  # The hosted VM is discarded; do not prune shared image or volume stores.
  "$engine" rm -f "${stack}_app" >/dev/null 2>&1 || :
  docker rm -f -v "${stack}-registry" >/dev/null 2>&1 || :
  "$engine" network rm "$stack" >/dev/null 2>&1 || :
  rm -rf -- "$d"
}
trap cleanup EXIT
# No password in CLI arguments, output, recipe, lock, Docker build context, or Dill environment.
openssl rand -hex 32 >"$d/password"
if command -v htpasswd >/dev/null; then
  htpasswd -niB operator <"$d/password" >"$d/auth/users"
else
  docker run --rm -i --network none docker.io/library/httpd:2.4 htpasswd -niB operator <"$d/password" >"$d/auth/users"
fi
docker run -d --name "${stack}-registry" -p 127.0.0.1::5000 -v "$d/auth:/auth:ro" \
  -e REGISTRY_AUTH=htpasswd -e REGISTRY_AUTH_HTPASSWD_REALM=test -e REGISTRY_AUTH_HTPASSWD_PATH=/auth/users registry:2 >/dev/null
addr=$(docker port "${stack}-registry" 5000/tcp)
[[ $addr =~ ^127\.0\.0\.1:[0-9]+$ ]] || exit 1
for _ in {1..30}; do [[ $(curl -s -o /dev/null -w '%{http_code}' "http://$addr/v2/" || :) == 401 ]] && break; sleep 1; done
docker login -u operator --password-stdin "$addr" <"$d/password" >/dev/null 2>&1
repo="$addr/$stack"
printf 'FROM docker.io/library/busybox:1.36\nLABEL fixture="%s"\n' "$stack" >"$d/build/Dockerfile"
docker build -qt "$repo:candidate" "$d/build" >/dev/null
docker push "$repo:candidate" >/dev/null
ref=$(docker image inspect --format '{{index .RepoDigests 0}}' "$repo:candidate")
[[ $ref == "$repo"@sha256:* ]] || exit 1
# Docker is also the registry publisher; remove the synthetic candidate locally.
docker image rm "$repo:candidate" >/dev/null
write_project() {
  printf 'amends "%s/dill.pkl"\nconfig { name = "%s"; engine = "%s"; services { ["app"] { image = "%s"; command = List("sleep", "3600") } } }\n' "$PWD" "$stack" "$engine" "$1" >"$d/compose.pkl"
}
write_project docker.io/library/busybox:1.36
run_dill() { env DOCKER_CONFIG="$d/empty" REGISTRY_AUTH_FILE="$d/empty/config.json" ../bin/dill "$@"; }
run_dill up -f "$d/compose.pkl"
prior=$("$engine" inspect --format '{{.Id}}' "${stack}_app")
write_project "$repo:candidate"
jq -n --arg image "$repo:candidate" --arg digest "$ref" '{version:1,services:{app:{$image,$digest}},jobs:{}}' >"$d/dill.lock"
if [[ $engine == docker ]]; then
  prepare() { docker --host "$DOCKER_HOST" --config "$1" pull "$ref"; }
else
  # Native rootless CLI and local user-owned API service share image storage.
  prepare() { podman pull --tls-verify=false --authfile "$1/config.json" "$ref"; }
fi
if prepare "$d/empty" >"$d/denied" 2>&1; then echo 'unauthenticated pull unexpectedly succeeded' >&2; exit 1; fi
if run_dill up -f "$d/compose.pkl" --pull never >"$d/refusal" 2>&1; then exit 1; fi
grep -q 'locked image not prepared' "$d/refusal"
[[ $("$engine" inspect --format '{{.Id}} {{.State.Running}}' "${stack}_app") == "$prior true" ]]
prepare "$d/client" >"$d/prepared" 2>&1
run_dill up -f "$d/compose.pkl" --pull never >"$d/applied" 2>&1
expected=$("$engine" image inspect --format '{{.Id}}' "$ref")
actual=$("$engine" inspect --format '{{.Image}}' "${stack}_app")
[[ ${expected#sha256:} == "${actual#sha256:}" ]]
for file in denied refusal prepared applied compose.pkl dill.lock; do
  if grep -Fqf "$d/password" "$d/$file"; then echo 'credential disclosure' >&2; exit 1; fi
done
echo "Private digest preparation passed: $engine; failed preparation preserved the running container."
