#!/usr/bin/env bash
# The restic and rclone blocks against real servers, on rootful Docker or Podman.
# Their secret files are root's, so the tests run as root. Only on hosted CI or an
# engine the caller says is disposable (BRINE_DISPOSABLE_ENGINE=yes).
set -euo pipefail
cd "$(dirname "$0")/../.."
[[ ${BRINE_DISPOSABLE_ENGINE:-} == yes || ( ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ) ]] || exit 2
case ${1:-} in
docker) socket=DOCKER_HOST=unix:///var/run/docker.sock ;;
podman) # The system's service, unless the caller serves its own.
  [[ -n ${PODMAN_SOCKET:-} ]] || { sudo systemctl start podman.socket && PODMAN_SOCKET=unix:///run/podman/podman.sock; }
  socket=PODMAN_SOCKET=$PODMAN_SOCKET ;;
*) exit 2 ;;
esac
d=$(mktemp -d)
trap 'sudo rm -rf -- "$d"' EXIT
go test -c -tags containers_image_openpgp,exclude_graphdriver_devicemapper,exclude_graphdriver_btrfs,integration -o "$d/offsite.test" ./dill/test/integration
(cd dill/test/integration && sudo env "PATH=$PATH" "DILL_PKL_PATH=$(command -v pkl)" "DILL_TEST_ENGINE=$1" "$socket" \
  "$d/offsite.test" -test.timeout 25m -test.v -test.run '^TestOffsite') | tee "$d/log"
# A skipped test proves nothing.
if grep -- '--- SKIP' "$d/log"; then exit 1; fi
grep -q -- '--- PASS: TestOffsite' "$d/log"
