#!/usr/bin/env bash
# Runs Dill's integration tests feature by feature, four side by side. Each has a
# rootless Podman of its own, of a Linux user made for it, as some tests compare
# everything an engine has. For a throwaway machine only: it adds the users.
#
# Usage: scripts/podman-features.sh
set -euo pipefail
cd "$(dirname "$0")/.."
test "${RUNNER_ENVIRONMENT:-}" = github-hosted
GOFLAGS=${GOFLAGS:--tags=containers_image_openpgp,exclude_graphdriver_devicemapper,exclude_graphdriver_btrfs}
export GOFLAGS
all=/opt/dill-features
features=$(sed -n 's/^\t"\([a-z-]*\)": {.*/\1/p' dill/test/integration/features_list_test.go)
[[ -n $features ]]
sudo install -d -o "$USER" "$all" "$all/logs"
make dill
install -m 755 bin/dill "$all/dill"
go test "${GOFLAGS},integration" -c -o "$all/integration.test" ./dill/test/integration
sudo chmod a+rx "$HOME" "$RUNNER_TEMP"
# GitHub's image gives every user the runner's own XDG folders.
sudo sed -i '/^XDG_/d' /etc/environment
chmod -R a+rX "$(go env GOMODCACHE)" 2>/dev/null || true

one() {
  local feature=$1 user=dill-$1 home uid
  sudo useradd -m -s /bin/bash "$user"
  sudo loginctl enable-linger "$user"
  home=/home/$user uid=$(id -u "$user")
  sudo mkdir "$home/src"
  git archive HEAD | sudo tar -x -C "$home/src"
  sudo chown -R "$user:" "$home/src"
  for _ in $(seq 50); do [[ -S /run/user/$uid/bus ]] && break; sleep 0.2; done
  local start=$SECONDS status=0
  # In the user's own session: Podman's health checks are timers of it, and join
  # the container's cgroup, which must be the user's.
  local env=("XDG_RUNTIME_DIR=/run/user/$uid" "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$uid/bus")
  sudo -u "$user" "${env[@]}" systemd-run --user --quiet --collect --wait --pipe --expand-environment=no \
    -E "PATH=$(go env GOROOT)/bin:$PATH" -E "GOFLAGS=$GOFLAGS" -E "GOMODCACHE=$(go env GOMODCACHE)" -E GOTOOLCHAIN=local \
    -E "PODMAN_SOCKET=unix:///run/user/$uid/dill.sock" -E "DILL_BINARY=$all/dill" -E DILL_TEST_ENGINE=podman -E DILL_TEST_TIMEOUT=2m \
    -E "DILL_TEST_FEATURE=$feature" bash -euc '
      umask 022 # Dill refuses a folder that a group can write to
      podman system service --time=0 "$PODMAN_SOCKET" &
      service=$!
      trap "kill $service" EXIT
      for _ in $(seq 60); do [ -S "${PODMAN_SOCKET#unix://}" ] && break; sleep 0.5; done
      cd "$HOME/src/dill/test/integration"
      "$1/integration.test" -test.v -test.timeout 40m
    ' bash "$all" >"$all/logs/$feature.log" 2>&1 || status=$?
  echo "$feature: exit $status after $((SECONDS - start))s, $(grep -c '^--- PASS' "$all/logs/$feature.log") passed, $(grep -c '^--- SKIP' "$all/logs/$feature.log") skipped"
  ((status == 0)) || cat "$all/logs/$feature.log"
  return "$status"
}
export -f one
export all PATH

printf '%s\n' "$features" | xargs -P 4 -I{} bash -c 'one {}'
