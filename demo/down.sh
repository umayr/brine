#!/usr/bin/env bash
# Removes the lab that demo/up.sh made, and nothing else.
set -euo pipefail

[[ -e /var/lib/brine-demo ]] || { echo "demo: there is no lab here"; exit 0; }
stacks="media rss git monitoring photos files passwords notes home linkding wiki sync dns status ddns"
sudo systemctl stop brine-demo 2>/dev/null || true

for engine in docker "sudo podman"; do
  # Brine and the agent go first, so that nothing is deployed behind the removals.
  $engine rm -f -v brine brine-agent pi-engine >/dev/null 2>&1 || true
  $engine volume rm -f brine-pi-socket >/dev/null 2>&1 || true
  for stack in $stacks; do
    for label in dill.stack dill.job-stack com.docker.compose.project; do
      $engine ps -aq --filter "label=$label=$stack" | xargs -r $engine rm -f -v >/dev/null
    done
    $engine volume ls -q | { grep "^${stack}_" || true; } | xargs -r $engine volume rm -f >/dev/null
    $engine network ls --format '{{.Name}}' | { grep -E "^${stack}(_default)?$" || true; } | xargs -r $engine network rm >/dev/null
  done
done
for flag in -s -d; do sudo iptables -D DOCKER-USER "$flag" 10.88.0.0/16 -j ACCEPT 2>/dev/null || true; done
sudo rm -rf /var/lib/brine /var/lib/brine-agent /var/lib/brine-demo /var/lib/dill /srv/nas
rm -rf "$(dirname "$0")/state"
