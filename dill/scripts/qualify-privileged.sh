#!/usr/bin/env bash
# A GitHub-hosted runner, or an engine the caller says is disposable
# (BRINE_DISPOSABLE_ENGINE=yes). Synthetic container with no host mounts.
set -euo pipefail
cd "$(dirname "$0")/.."
[[ ${BRINE_DISPOSABLE_ENGINE:-} == yes || ( ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ) ]]
[[ $(uname -s) == Linux ]]
engine=$1
case "$engine" in
  docker) socket=/var/run/docker.sock; cli=(docker --host "unix://$socket"); dill=(../bin/dill) ;;
  podman) # The system's service, unless the caller serves its own.
    [[ -n ${PODMAN_SOCKET:-} ]] || { sudo systemctl start podman.socket; PODMAN_SOCKET=unix:///run/podman/podman.sock; }
    socket=${PODMAN_SOCKET#unix://}; cli=(sudo podman --remote --url "unix://$socket"); dill=(sudo env "DILL_PKL_PATH=$(command -v pkl)" "$PWD/../bin/dill") ;;
  *) exit 2 ;;
esac
proj=$(mktemp -d); stack="dillpriv${GITHUB_RUN_ID:-$$}x${GITHUB_RUN_ATTEMPT:-1}"; name="${stack}_probe"
pidname="${stack}_pidhost"
trap '"${cli[@]}" rm -f "$name" "$pidname" >/dev/null 2>&1 || :; "${cli[@]}" network rm "$stack" >/dev/null 2>&1 || :; rm -rf "$proj"' EXIT
printf 'amends "%s/dill.pkl"\nconfig { name = "%s"; engine = "%s"; services { ["probe"] { image = "docker.io/library/busybox:1.36"; privileged = true; entrypoint = List("/bin/sleep"); command = List("300") } } }\n' "$PWD" "$stack" "$engine" > "$proj/compose.pkl"
args=(up -f "$proj/compose.pkl" --engine-socket "$socket")
if "${dill[@]}" "${args[@]}" >"$proj/denial" 2>&1; then exit 1; fi
grep -q 'privileged deployment requires' "$proj/denial"
if "${cli[@]}" container inspect "$name" >/dev/null 2>&1; then exit 1; fi
"${cli[@]}" pull docker.io/library/busybox:1.36
"${dill[@]}" "${args[@]}" --allow-privileged
[[ $("${cli[@]}" inspect --format '{{.HostConfig.Privileged}} {{.State.Running}}' "$name") == 'true true' ]]

# Host PID namespace: refused without the flag, then the container sees the host's PID 1.
printf 'amends "%s/dill.pkl"\nconfig { name = "%s"; engine = "%s"; services { ["pidhost"] { image = "docker.io/library/busybox:1.36"; pidMode = "host"; entrypoint = List("/bin/sleep"); command = List("300") } } }\n' "$PWD" "$stack" "$engine" > "$proj/pid.pkl"
pidargs=(up -f "$proj/pid.pkl" --engine-socket "$socket" --no-prune)
if "${dill[@]}" "${pidargs[@]}" >"$proj/pid-denial" 2>&1; then exit 1; fi
grep -q 'pidMode' "$proj/pid-denial"
grep -q -- '--allow-privileged' "$proj/pid-denial"
if "${cli[@]}" container inspect "$pidname" >/dev/null 2>&1; then exit 1; fi
"${dill[@]}" "${pidargs[@]}" --allow-privileged
[[ $("${cli[@]}" inspect --format '{{.HostConfig.PidMode}}' "$pidname") == host ]]
[[ $("${cli[@]}" exec "$pidname" cat /proc/1/comm) == $(cat /proc/1/comm) ]]
