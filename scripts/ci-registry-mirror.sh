#!/usr/bin/env bash
# Have a GitHub runner's engine ask Google's public mirror of Docker Hub first,
# so that Docker Hub's pull limit does not fail a run. Both engines go on to
# Docker Hub when the mirror cannot serve an image, and other registries are
# untouched. Call it before the Podman services start.
#
# Usage: scripts/ci-registry-mirror.sh docker|podman
set -euo pipefail

# It changes the machine's engine settings, so it runs on a throwaway one only.
test "${RUNNER_ENVIRONMENT:-}" = github-hosted

case ${1:-} in
docker)
  file=/etc/docker/daemon.json
  old=$(sudo cat "$file" 2>/dev/null || echo '{}')
  jq '."registry-mirrors" = ["https://mirror.gcr.io"]' <<<"$old" | sudo tee "$file" >/dev/null
  sudo systemctl restart docker
  docker info --format '{{json .RegistryConfig.Mirrors}}' | grep -F mirror.gcr.io
  ;;
podman)
  sudo mkdir -p /etc/containers/registries.conf.d
  sudo tee /etc/containers/registries.conf.d/50-hub-mirror.conf >/dev/null <<'CONF'
[[registry]]
prefix = "docker.io"
location = "docker.io"
[[registry.mirror]]
location = "mirror.gcr.io"
CONF
  ;;
*)
  echo "usage: $0 docker|podman" >&2
  exit 2
  ;;
esac
