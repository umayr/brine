#!/usr/bin/env bash
# Reboots real engines while a stack's storage is late, and then under a Brine
# whose stack shares one container's network: a Docker and two Podman versions,
# each in a container of its own on the machine's Docker. Only on
# disposable hosted CI or an engine the caller says is disposable
# (BRINE_DISPOSABLE_ENGINE=yes). With names as arguments, only those engines.
set -Eeuo pipefail
cd "$(dirname "$0")/../.."
[[ ${BRINE_DISPOSABLE_ENGINE:-} == yes || ( ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ) ]] || exit 2
outer() { docker --host unix:///var/run/docker.sock "$@"; }
# Brine refuses a data folder below one that others may write to, as a hosted
# runner's temporary folder is.
d=$(sudo mktemp -d /reboot.XXXXXX)
sudo chown "$(id -u):$(id -g)" "$d"
chmod 755 "$d"
prefix=dill-reboot-$$
engines=${*:-docker podman-5 podman-6}
cleanup() {
  for e in $engines; do outer rm -f -v "$prefix-$e" >/dev/null 2>&1 || :; done
  sudo rm -rf -- "$d"
}
trap cleanup EXIT
tags=containers_image_openpgp,exclude_graphdriver_devicemapper,exclude_graphdriver_btrfs,integration
go test -c -tags "$tags" -o "$d/reboot.test" ./dill/test/integration
go test -c -tags "$tags" -o "$d/shared.test" ./cmd/brine
go build -tags "$tags" -o "$d/brine" ./cmd/brine
# runc, but while $d/owner-late is there it cannot create a container that asks
# to be late.
cat >"$d/late-runc" <<'EOF'
#!/bin/sh
bundle= last= create=
for a in "$@"; do
  [ "$last" = --bundle ] && bundle=$a
  [ "$a" = create ] && create=yes
  last=$a
done
if [ -n "$create" ] && [ -e "${0%/*}/owner-late" ] && grep -q BRINE_LATE_OWNER "$bundle/config.json"; then
  echo "not ready" >&2
  exit 1
fi
exec runc "$@"
EOF
chmod 755 "$d/late-runc"
outer image inspect busybox:1.36 >/dev/null 2>&1 || outer pull -q busybox:1.36
outer save busybox:1.36 -o "$d/busybox.tar"

# /run is a tmpfs, as on a machine that starts, and a Podman's boot unit is run
# by the test. It sees the test's folder where the test does.
engine() {
  local e=$1 kind=${1%-*} socket=$d/$1.sock
  local run=(run -d --privileged --name "$prefix-$e" --tmpfs /run -v "$d:$d")
  case $e in
  docker) outer "${run[@]}" docker:29-dind dockerd --host "unix://$socket" --group "$(id -g)" \
    --add-runtime "late=$d/late-runc" --default-runtime late ;;
  podman-5) outer "${run[@]}" quay.io/podman/stable:v5.4.2 podman system service --time=0 "unix://$socket" ;;
  podman-6) outer "${run[@]}" quay.io/podman/stable:v6.2.1 podman system service --time=0 "unix://$socket" ;;
  esac >/dev/null
  (cd dill/test/integration && DILL_TEST_REBOOT="$kind unix://$socket" DILL_TEST_REBOOT_OUTER=$prefix-$e DILL_TEST_REBOOT_IMAGE=$d/busybox.tar \
    "$d/reboot.test" -test.timeout 10m -test.v -test.run '^TestHostReboot')
  BRINE_TEST_SHARED="$kind unix://$socket" BRINE_TEST_SHARED_OUTER=$prefix-$e BRINE_TEST_SHARED_IMAGE=$d/busybox.tar \
    BRINE_TEST_SHARED_BINARY=$d/brine BRINE_TEST_SHARED_DIR=$d "$d/shared.test" -test.timeout 15m -test.v -test.run '^TestSharedNetwork'
}
runs=()
for e in $engines; do engine "$e" >"$d/$e.log" 2>&1 & runs+=($!); done
failed=0 i=0
for e in $engines; do
  wait "${runs[i++]}" || failed=1
  echo "== $e"
  cat "$d/$e.log"
  # A skipped test proves nothing.
  if grep -q -- '--- SKIP' "$d/$e.log" || ! grep -q -- '--- PASS' "$d/$e.log"; then failed=1; fi
done
exit "$failed"
