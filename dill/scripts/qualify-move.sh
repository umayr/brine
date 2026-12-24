#!/usr/bin/env bash
# Moves a stack's data between real engines: Docker to a second Docker, rootful
# to rootless Podman, and Docker to rootless Podman. Only on disposable hosted CI
# or an engine the caller says is disposable (BRINE_DISPOSABLE_ENGINE=yes).
# PODMAN_SOCKET is rootful Podman's, PAIRED_SOCKET the rootless one's.
set -Eeuo pipefail
cd "$(dirname "$0")/../.."
[[ ${BRINE_DISPOSABLE_ENGINE:-} == yes || ( ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ) ]] || exit 2
docker=unix:///var/run/docker.sock
[[ ${PODMAN_SOCKET:-} == unix://* && ${PAIRED_SOCKET:-} == unix://* ]] || exit 2
d=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/move.XXXXXX")
chmod 755 "$d"
second=dill-move-second-$$
cleanup() {
  docker --host "$docker" rm -f -v "$second" >/dev/null 2>&1 || :
  sudo umount "$d/small" 2>/dev/null || :
  sudo rm -rf -- "$d"
}
trap cleanup EXIT
mkdir "$d/small"
sudo mount -t tmpfs -o size=30m,mode=0777 tmpfs "$d/small"
# It sees the test's folders where the test does.
docker --host "$docker" run -d --privileged --name "$second" -v "$d:$d" docker:27-dind \
  dockerd --host "unix://$d/docker.sock" --group "$(id -g)" >/dev/null
for _ in $(seq 60); do docker --host "unix://$d/docker.sock" info >/dev/null 2>&1 && break || sleep 1; done
images=(debian:trixie-slim busybox:1.36)
for image in "${images[@]}"; do
  docker --host "$docker" image inspect "$image" >/dev/null 2>&1 || docker --host "$docker" pull "$image"
done
docker --host "$docker" save "${images[@]}" | docker --host "unix://$d/docker.sock" load >/dev/null

export DILL_TEST_MOVE_SHARED=$d
tags=containers_image_openpgp,exclude_graphdriver_devicemapper,exclude_graphdriver_btrfs,integration
go test -c -tags "$tags" -o "$d/move.test" ./dill/test/integration
move() { # old, new, small file system
  (cd dill/test/integration && DILL_TEST_MOVE_OLD=$1 DILL_TEST_MOVE_NEW=$2 DILL_TEST_MOVE_SMALL=$3 "$d/move.test" -test.timeout 15m -test.v -test.run "${DILL_TEST_RUN:-^TestHostMove}")
}
# The stacks have names of their own, so the directions run side by side.
move "docker $docker" "docker unix://$d/docker.sock" "" >"$d/1.log" 2>&1 & runs=($!)
move "podman $PODMAN_SOCKET" "podman $PAIRED_SOCKET" "$d/small" >"$d/2.log" 2>&1 & runs+=($!)
move "docker $docker" "podman $PAIRED_SOCKET" "$d/small" >"$d/3.log" 2>&1 & runs+=($!)
failed=0
for i in 1 2 3; do
  wait "${runs[i - 1]}" || failed=1
  echo "== $i of 3: Docker to Docker, rootful to rootless Podman, Docker to rootless Podman"
  cat "$d/$i.log"
done
exit "$failed"
