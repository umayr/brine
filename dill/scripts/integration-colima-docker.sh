#!/usr/bin/env bash
set -euo pipefail

profile="${COLIMA_PROFILE:-dill-docker}"
cpu="${COLIMA_CPU:-2}"
memory="${COLIMA_MEMORY:-4}"
disk="${COLIMA_DISK:-20}"
export DILL_TEST_ENGINE="${DILL_TEST_ENGINE:-docker}"
export DILL_TEST_TIMEOUT="${DILL_TEST_TIMEOUT:-2m}"

if ! command -v colima >/dev/null 2>&1; then
  echo "colima is required. Install it with: brew install colima docker" >&2
  exit 1
fi

if ! command -v docker >/dev/null 2>&1; then
  echo "docker CLI is required. Install it with: brew install docker" >&2
  exit 1
fi

if ! colima status --profile "$profile" >/dev/null 2>&1; then
  colima start \
    --profile "$profile" \
    --activate=false \
    --runtime docker \
    --cpu "$cpu" \
    --memory "$memory" \
    --disk "$disk"
fi

# Point Docker at this profile's socket explicitly. Never fall back to the
# current Docker context: the tests create and remove containers.
sock="${COLIMA_HOME:-$HOME/.colima}/$profile/docker.sock"
if [ ! -S "$sock" ]; then
  echo "Colima socket not found at $sock" >&2
  exit 1
fi
export DOCKER_HOST="unix://$sock"
expected="colima"
[ "$profile" = "default" ] || expected="colima-$profile"
engine="$(docker info --format '{{.Name}}')"
if [ "$engine" != "$expected" ]; then
  echo "Refusing to run: Docker engine is '$engine', expected '$expected'" >&2
  exit 1
fi
docker version

dump_docker_state() {
  docker version || true
  docker info || true
  docker ps -a || true
  docker images || true
  docker volume ls || true
  docker network ls || true
}

if ! make -C "$(dirname "${BASH_SOURCE[0]}")/../.." integration-test; then
  dump_docker_state >&2
  exit 1
fi
