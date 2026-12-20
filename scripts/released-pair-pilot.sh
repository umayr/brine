#!/usr/bin/env bash
# Use only a fresh GitHub-hosted Docker runner. No local or production fallback.
set -euo pipefail
umask 077
if [[ ${GITHUB_ACTIONS:-} != true || ${RUNNER_ENVIRONMENT:-} != github-hosted || $(uname -sm) != 'Linux x86_64' ]]; then
  echo 'This pilot requires a GitHub-hosted Linux x86_64 runner.' >&2
  exit 1
fi
unset DOCKER_HOST DOCKER_CONTEXT
d() { docker --context default "$@"; }
if [[ ${PILOT_STOP:-} == true ]]; then
  [[ ${PILOT_CANDIDATE:-} == true && ${PILOT_LEGACY_AGENT:-} != true && ${PILOT_PREPARED:-} != true && ${PILOT_METRICS:-} != true ]]
  [[ ${PILOT_NATIVE_HOME:?} == "$RUNNER_TEMP"/brine-stop.* ]]
  [[ $(stat -c '%u:%a' "$PILOT_NATIVE_HOME") == "$(id -u):700" ]]
  grep -qx '{"auths":{}}' "$PILOT_NATIVE_HOME/docker/config.json"
  unset DOCKER_TLS_VERIFY DOCKER_CERT_PATH DOCKER_API_VERSION
  d() { /usr/bin/docker --config "$PILOT_NATIVE_HOME/docker" --host unix:///var/run/docker.sock "$@"; }
fi
specialized_pilot=false
if [[ ${PILOT_PREPARED:-} == true || ${PILOT_METRICS:-} == true || ${PILOT_STOP:-} == true ]]; then
  specialized_pilot=true
  [[ ${PILOT_CANDIDATE:-} == true && ${PILOT_LEGACY_AGENT:-} != true ]]
  [[ ${PILOT_PREPARED:-} != true || ${PILOT_METRICS:-} != true ]]
  [[ -S /var/run/docker.sock ]]
  [[ $(d info --format '{{.ID}}') == "${PILOT_NATIVE_DAEMON:?missing pre-checkout Docker identity}" ]]
fi
baseline=$(d ps -aq) || exit 1
if [[ -n $baseline && ${PILOT_PREPARED:-} != true ]]; then
  echo 'Refusing to run on a Docker daemon with existing containers.' >&2
  exit 1
fi
root=$(mktemp -d "$HOME/brine-released-pair.XXXXXX")
volume=${root##*/}
export PILOT_RESOURCE_PREFIX="brine-pilot-$(openssl rand -hex 6)"
volume_created=false
if d volume inspect "$volume" >/dev/null 2>&1; then
  echo 'Refusing conflicting pilot data volume' >&2; exit 1
fi
pilot_names=("$PILOT_RESOURCE_PREFIX-manual" "$PILOT_RESOURCE_PREFIX-pause" "$PILOT_RESOURCE_PREFIX-witness")
if [[ ${PILOT_STOP:-} == true ]]; then pilot_names+=("$PILOT_RESOURCE_PREFIX-stop-loss"); fi
for name in "${pilot_names[@]}"; do
  existing=$(d ps -aq --filter "label=dill.stack=$name")
  # Refuse even an unlabelled or stopped conflicting managed container name.
  if [[ -n $existing ]] || d container inspect "${name}_web" >/dev/null 2>&1 ||
    d network inspect "$name" >/dev/null 2>&1 || d volume inspect "$name" >/dev/null 2>&1; then
    echo 'Refusing conflicting pilot resource name' >&2; exit 1
  fi
done
cleanup() {
  if [[ -n ${stop_browser_pid:-} ]]; then
    if [[ $(ps -p "$stop_browser_pid" -o ppid= | tr -d ' ') == "$$" ]]; then kill "$stop_browser_pid" 2>/dev/null || true; fi
    wait "$stop_browser_pid" 2>/dev/null || true
  fi
  if [[ -n ${git_pid:-} ]]; then kill "$git_pid" 2>/dev/null || true; wait "$git_pid" 2>/dev/null || true; fi
  if [[ -n ${agent_pid:-} ]]; then
    if [[ ${PILOT_STOP:-} == true ]]; then
      stop_agent_group TERM || { echo 'Owned Stop fixture executor cleanup could not be verified' >&2; return 1; }
    else kill "$agent_pid" 2>/dev/null || true; wait "$agent_pid" 2>/dev/null || true; fi
  fi
  if [[ -n ${stop_proxy_pid:-} ]]; then
    if [[ $(readlink "/proc/$stop_proxy_pid/exe") != "$root/stop-proxy" ]]; then echo 'Stop proxy identity changed; refusing cleanup signal' >&2; return 1; fi
    kill "$stop_proxy_pid"; wait "$stop_proxy_pid" || [[ $? == 143 ]]
  fi
  if [[ -f $root/container-id ]]; then d rm -fv "$( < "$root/container-id" )" >/dev/null 2>&1 || true; fi
  for name in "${pilot_names[@]}"; do
    while IFS= read -r id; do [[ -z $id ]] || d rm -fv "$id" >/dev/null 2>&1 || true; done < <(d ps -aq --filter "label=dill.stack=$name")
    d network rm "$name" >/dev/null 2>&1 || true
  done
  if [[ $volume_created == true && $(d volume inspect --format '{{index .Labels "brine.pilot"}}' "$volume" 2>/dev/null) == "$PILOT_RESOURCE_PREFIX" ]]; then
    d volume rm "$volume" >/dev/null 2>&1 || true
  fi
  if [[ ${PILOT_CANDIDATE:-} == true ]]; then
    sudo rm -rf -- "$root/custody" "$root/custody-backup" "$root/custody-recovered" "$root/custody-missing"
  fi
  rm -rf -- "$root"
}
trap cleanup EXIT
image=ghcr.io/umayr/brine@sha256:72ac691e8998c18a91b98c6a95f50bd8bf676109529593e6356de34e5430c5aa
dill_sha=e27c4e6597f5b8fd12518a82d2f3e59d87ca59625f43bbdda6cc47fa85943cc0
pkl_sha=618f13955d755cafbfe8c9cba1d27635848cd49dbc6abffd398d2751db1231bf
agent_version=0.8.1
schema_sha=47a8dbdc127e947238308cb7a863122e6de128ee6d2e893c677d3117f36f0948
candidate_version=0.28.1
candidate_sha=099bd545b4676e73afc7ddaa0015e64bab52412aac76a6345c787e59c74b6555
if [[ ${PILOT_CANDIDATE:-} == true ]]; then
  agent_version=$candidate_version
  dill_sha=$candidate_sha
  schema_sha=660c3800ec9b13d23f3f2a072a3d15b33328668be4c4d88b86567bba729d9b5e
  if [[ ${PILOT_LEGACY_AGENT:-} == true ]]; then
    agent_version=0.13.1
    dill_sha=a792cf6095d106747cd3bb7b471205ec8f9a48087eae42114a2655d20355d902
    schema_sha=2f2c1c622b9aa7f386c7d401bd912abe289a68554e1974da1bde0b6cceb6b413
  fi
fi
curl -fsSL --retry 3 "https://github.com/umayr/dill/releases/download/v${agent_version}/dill-linux-amd64" -o "$root/dill"
curl -fsSL --retry 3 https://github.com/apple/pkl/releases/download/0.31.1/pkl-linux-amd64 -o "$root/pkl"
printf '%s  %s\n%s  %s\n' "$dill_sha" "$root/dill" "$pkl_sha" "$root/pkl" | sha256sum --check
# Use the checked release schema locally: an unavailable public package
# registry must not mask the remote agent compatibility test.
curl -fsSL --retry 3 "https://github.com/umayr/dill/releases/download/v${agent_version}/dill%40${agent_version}.zip" -o "$root/schema.zip"
printf '%s  %s\n' "$schema_sha" "$root/schema.zip" | sha256sum --check
export PILOT_SCHEMA="$root/dill.pkl"
unzip -p "$root/schema.zip" dill.pkl > "$PILOT_SCHEMA"
test -s "$PILOT_SCHEMA"
chmod 700 "$root/dill" "$root/pkl"
[[ $("$root/dill" version) == "v$agent_version" ]]
# Historical image retains its original pair. Candidate uses the current release
# unless the job explicitly exercises the older agent. No monitor fallback.
echo "Brine fixture image: $image; remote Dill agent v$agent_version sha256:$dill_sha"
bundled_version=$agent_version
bundled_sha=$dill_sha
if [[ ${PILOT_CANDIDATE:-} == true ]]; then
  image=brine-hardening-candidate:local
  bundled_version=$candidate_version
  bundled_sha=$candidate_sha
  grep -qx "ARG DILL_VERSION=$bundled_version" Dockerfile
  d build -t "$image" .
  echo "Candidate image: $(d image inspect --format '{{.Id}}' "$image"); source: $(git rev-parse HEAD)"
else
  d pull "$image"
fi
[[ $(d run --rm --entrypoint /usr/local/bin/dill "$image" version) == "v$bundled_version" ]]
[[ $(d run --rm --entrypoint sha256sum "$image" /usr/local/bin/dill | awk '{print $1}') == "$bundled_sha" ]]
if [[ ${PILOT_STOP:-} == true ]]; then
  export PILOT_STOP_IMAGE=docker.io/library/alpine@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f
  d pull --platform linux/amd64 "$PILOT_STOP_IMAGE"
else d pull docker.io/library/alpine:3.22; fi
if [[ ${PILOT_PREPARED:-} == true ]]; then
  d pull docker.io/library/nginx:1.26-alpine
  d pull docker.io/library/nginx:1.27-alpine
  old_repo=$(d image inspect --format '{{index .RepoDigests 0}}' docker.io/library/nginx:1.26-alpine)
  new_repo=$(d image inspect --format '{{index .RepoDigests 0}}' docker.io/library/nginx:1.27-alpine)
  export PILOT_OLD_IMAGE="docker.io/library/nginx@${old_repo#*@}"
  export PILOT_NEW_IMAGE="docker.io/library/nginx@${new_repo#*@}"
  [[ $PILOT_OLD_IMAGE =~ @sha256:[a-f0-9]{64}$ && $PILOT_NEW_IMAGE =~ @sha256:[a-f0-9]{64}$ && $PILOT_OLD_IMAGE != "$PILOT_NEW_IMAGE" ]]
fi
mkdir -m 700 "$root"/{stages,catalog,coordination,operations}
d volume create --label "brine.pilot=$PILOT_RESOURCE_PREFIX" "$volume" >/dev/null
volume_created=true
d run --rm --entrypoint /bin/mkdir -v "$volume:/data" "$image" -m 0700 /data/remote
d run --rm -v "$volume:/data" "$image" --init-remote-registry --remote-registry-dir /data/remote
"$root/dill" agent init-https --dir "$root/agent"
export PILOT_AGENT_ADDR=127.0.0.1:17641 PILOT_BRINE_URL=http://127.0.0.1:17642
export PILOT_PAIRING="$root/pairing.json" PILOT_CHECKPOINT="$root/checkpoint.json"
export PILOT_JOURNAL="$root/operations/operations.json"
export PILOT_GIT_SOURCE="$root/git-source"
if [[ ${PILOT_STOP:-} != true ]]; then
git init -q -b main "$PILOT_GIT_SOURCE"
printf 'config {\n' > "$PILOT_GIT_SOURCE/compose.pkl"
git -C "$PILOT_GIT_SOURCE" add compose.pkl
git -C "$PILOT_GIT_SOURCE" -c user.name=Pilot -c user.email=pilot@example.invalid commit -qm 'Synthetic invalid project'
# Serve only the synthetic repository on runner loopback, as its owning user.
touch "$PILOT_GIT_SOURCE/.git/git-daemon-export-ok"
export PILOT_GIT_URL=git://127.0.0.1:17643/git-source/.git
git daemon --listen=127.0.0.1 --port=17643 --strict-paths --base-path="$root" "$PILOT_GIT_SOURCE/.git" > "$root/git.log" 2>&1 &
git_pid=$!
for _ in {1..15}; do
  kill -0 "$git_pid" || { echo 'Disposable Git server exited' >&2; exit 1; }
  if git ls-remote --exit-code "$PILOT_GIT_URL" refs/heads/main >/dev/null 2>&1; then break; fi
  sleep 1
done
git ls-remote --exit-code "$PILOT_GIT_URL" refs/heads/main >/dev/null
fi
export BRINE_AUTH_PASSWORD=$(openssl rand -hex 24) BRINE_API_TOKEN=$(openssl rand -hex 24)
printf '::add-mask::%s\n::add-mask::%s\n' "$BRINE_AUTH_PASSWORD" "$BRINE_API_TOKEN"
engine_id=$(< /proc/sys/kernel/random/uuid)
daemon_id=$(d info --format '{{.ID}}')
[[ -n $daemon_id ]] || { echo 'Disposable Docker daemon did not report an ID' >&2; exit 1; }
if [[ $specialized_pilot == true ]]; then
  [[ $daemon_id == "$PILOT_NATIVE_DAEMON" ]]
fi
engine_socket=/var/run/docker.sock
if [[ ${PILOT_STOP:-} == true ]]; then
  verify_stop_daemon() {
    [[ $(sudo systemctl show docker --property MainPID --value) == "${PILOT_NATIVE_PID:?}" ]]
    [[ $(stat -c '%u:%d:%i' /var/run/docker.sock) == "0:${PILOT_NATIVE_SOCKET:?}" ]]
    [[ $(d info --format '{{.ID}}') == "$PILOT_NATIVE_DAEMON" ]]
    for ns in user pid mnt net; do [[ $(readlink "/proc/$$/ns/$ns") == "$(sudo readlink "/proc/$PILOT_NATIVE_PID/ns/$ns")" ]]; done
  }
  verify_stop_daemon
  mkdir -m 700 "$root/proxy"
  export PILOT_STOP_ARM="$root/proxy/arm" PILOT_STOP_EVENT="$root/proxy/event" PILOT_STOP_COUNTS="$root/proxy/counts"
  engine_socket="$root/proxy/engine.sock"
  go build -o "$root/stop-proxy" ./scripts/managed-stop-proxy
  "$root/stop-proxy" --socket "$engine_socket" --upstream /var/run/docker.sock --arm "$PILOT_STOP_ARM" --event "$PILOT_STOP_EVENT" --counts "$PILOT_STOP_COUNTS" > "$root/proxy.log" 2>&1 &
  stop_proxy_pid=$!
  for _ in {1..50}; do [[ -S $engine_socket ]] && break; kill -0 "$stop_proxy_pid"; sleep 0.1; done
  [[ -S $engine_socket ]]
  start_stop_agent() {
    setsid "${agent[@]}" > "$1" 2>&1 &
    agent_pid=$!
    for _ in {1..50}; do [[ $(readlink "/proc/$agent_pid/exe" 2>/dev/null) == "$root/dill" ]] && break; sleep 0.1; done
    [[ $(readlink "/proc/$agent_pid/exe") == "$root/dill" && $(ps -p "$agent_pid" -o pgid= | tr -d ' ') == "$agent_pid" ]]
    agent_start=$(awk '{print $22}' "/proc/$agent_pid/stat")
  }
  stop_agent_group() {
    local signal=$1 rc member exe managed=0
    [[ $(readlink "/proc/$agent_pid/exe") == "$root/dill" && $(awk '{print $22}' "/proc/$agent_pid/stat") == "$agent_start" ]] || return 1
    [[ $(ps -p "$agent_pid" -o pgid= | tr -d ' ') == "$agent_pid" ]] || return 1
    while read -r member; do
      [[ $(stat -c %u "/proc/$member") == "$(id -u)" ]] || return 1
      exe=$(readlink "/proc/$member/exe") || return 1
      [[ $exe == "$root/dill" || $exe == "$root/pkl" ]] || return 1
      if [[ $exe == "$root/dill" ]] && tr '\0' '\n' < "/proc/$member/cmdline" | grep -qx '_managed-operation'; then managed=$((managed+1)); fi
    done < <(ps -eo pid=,pgid= | awk -v group="$agent_pid" '$2 == group {print $1}')
    if [[ $signal == KILL ]]; then [[ $managed -ge 1 ]] || return 1; fi
    kill -s "$signal" -- "-$agent_pid" || return 1
    if wait "$agent_pid"; then rc=0; else rc=$?; fi
    if [[ $signal == KILL ]]; then [[ $rc == 137 ]] || return 1; echo 'Observed owned agent SIGKILL exit 137 with active managed executor in the same group.'
    else [[ $rc == 143 || $rc == 0 ]] || return 1; fi
    local group=$agent_pid
    unset agent_pid
    for _ in {1..50}; do
      if ! ps -eo pgid=,stat= | awk -v group="$group" '$1 == group && $2 !~ /^Z/ {alive=1} END {exit !alive}'; then return; fi
      sleep 0.1
    done
    echo 'Managed executor group did not terminate' >&2; return 1
  }
fi
agent=( "$root/dill" agent --https-dir "$root/agent" --https-listen "$PILOT_AGENT_ADDR"
        --engine-socket "$engine_socket" --engine-id "$engine_id" --generation 1
        --daemon-id "$daemon_id" --https-staging-root "$root/stages"
        --https-staging-catalog "$root/catalog" --https-preview-state "$root/coordination"
        --https-preview-pkl "$root/pkl" --https-apply-state "$root/operations" )
if [[ ${PILOT_CANDIDATE:-} == true ]]; then
  fixture_deploy_token="$root/deploy-token"
  if [[ ${PILOT_PREPARED:-} == true ]]; then
    # Prepared startup rejects overlapping roots, including the parent of the
    # deploy credential file. Keep credential custody in a sibling directory.
    mkdir -m 700 "$root/agent-auth"
    fixture_deploy_token="$root/agent-auth/deploy-token"
  fi
  openssl rand -base64 32 | tr -- '+/' '-_' | tr -d '=\n' > "$fixture_deploy_token"
  agent+=( --https-deploy-token-file "$fixture_deploy_token" )
  agent_base=("${agent[@]}")
  for grant in stage manifest preview journal journal-apply status fence; do
    agent+=( --https-deploy-grant "$grant" )
  done
  if [[ ${PILOT_STOP:-} == true ]]; then
    agent+=( --https-deploy-grant stop-preview --https-deploy-grant stop )
  else agent+=( --https-deploy-grant remove-preview --https-deploy-grant remove ); fi
fi
echo 'Exporting pairing for the disposable native Dill agent'
"${agent[@]}" --print-https-pairing > "$PILOT_PAIRING"
if [[ ${PILOT_STOP:-} == true ]]; then start_stop_agent "$root/agent.log"
else "${agent[@]}" > "$root/agent.log" 2>&1 & agent_pid=$!; fi
d run --detach --network host --cidfile "$root/container-id" -v "$volume:/data" \
  -v /var/run/docker.sock:/var/run/docker.sock -e BRINE_AUTH_PASSWORD -e BRINE_API_TOKEN "$image" \
  --bind 127.0.0.1 --port 17642 --remote-enabled --remote-timeout 20s --remote-registry-dir /data/remote >/dev/null
for _ in {1..30}; do
  kill -0 "$agent_pid" || { echo 'Native Dill agent exited during startup' >&2; exit 1; }
  if curl -fsS "$PILOT_BRINE_URL/api/health" >/dev/null 2>&1; then break; fi
  sleep 1
done
curl -fsS "$PILOT_BRINE_URL/api/health" >/dev/null
if [[ ${PILOT_CANDIDATE:-} == true ]]; then
  # Enroll through the real browser before deriving the exact non-secret
  # enrollment/custody ceiling. No fabricated cookie or mutable live index.
  node scripts/released-pair-pilot.cjs --pair-only
  d stop "$(< "$root/container-id")" >/dev/null
  d rm "$(< "$root/container-id")" >/dev/null
  rm "$root/container-id"
  d run --rm -v "$volume:/data" "$image" --remote-registry-dir /data/remote \
    --remote-deploy-binding released-pilot > "$root/binding.json"
  mkdir -m 700 "$root/custody"
  cp "$fixture_deploy_token" "$root/custody/deploy-token"
  node - "$root/binding.json" "$root/custody/index.json" <<'NODE'
const fs=require('node:fs');
const binding=JSON.parse(fs.readFileSync(process.argv[2],'utf8'));
if(binding.target_id!=='released-pilot'||!binding.binding||!binding.enrollment)throw Error('Missing enrolled custody binding');
fs.writeFileSync(process.argv[3],JSON.stringify({version:1,targets:{[binding.target_id]:{binding:binding.binding,enrollment:binding.enrollment,token_file:'/custody/deploy-token'}}}),{mode:0o600});
NODE
  # Container CLI runs as root; its externally mounted custody has that owner.
  # The native runner's separate token copy remains private to the runner UID.
  sudo chown -R root:root "$root/custody"
  d run --detach --network host --cidfile "$root/container-id" -v "$volume:/data" \
    -v /var/run/docker.sock:/var/run/docker.sock -v "$root/custody:/custody:ro" \
    -e BRINE_AUTH_PASSWORD -e BRINE_API_TOKEN "$image" \
    --bind 127.0.0.1 --port 17642 --remote-enabled --remote-timeout 20s \
    --remote-registry-dir /data/remote --remote-deploy-credentials /custody/index.json >/dev/null
  for _ in {1..30}; do
    if curl -fsS "$PILOT_BRINE_URL/api/health" >/dev/null 2>&1; then break; fi
    sleep 1
  done
  curl -fsS "$PILOT_BRINE_URL/api/health" >/dev/null
fi
if [[ ${PILOT_STOP:-} == true ]]; then
  verify_stop_daemon
  export PILOT_STOP_SENTINEL
  PILOT_STOP_SENTINEL=$(d run --detach --pull never --network none --name "$PILOT_RESOURCE_PREFIX-witness" --label "dill.stack=$PILOT_RESOURCE_PREFIX-witness" "$PILOT_STOP_IMAGE" sleep 600)
  [[ $PILOT_STOP_SENTINEL =~ ^[a-f0-9]{64}$ && $(d inspect --format '{{.State.Running}}' "$PILOT_STOP_SENTINEL") == true ]]
  wait_stop_ready() {
    for _ in {1..30}; do
      kill -0 "$agent_pid"
      if curl -ksS --max-time 1 "https://$PILOT_AGENT_ADDR/" >/dev/null 2>&1 && curl -fsS "$PILOT_BRINE_URL/api/health" >/dev/null 2>&1; then return; fi
      sleep 1
    done
    return 1
  }
  node scripts/released-pair-pilot.cjs --managed-stop-seed
  verify_stop_daemon
  stop_agent_group TERM
  d restart "$(< "$root/container-id")" >/dev/null
  start_stop_agent "$root/agent-stop-restart.log"
  wait_stop_ready
  node scripts/released-pair-pilot.cjs --managed-stop-restart
  node scripts/released-pair-pilot.cjs --managed-stop-loss-seed > "$root/stop-loss-browser.log" 2>&1 &
  stop_browser_pid=$!
  for _ in {1..600}; do
    [[ -f $PILOT_STOP_EVENT ]] && break
    kill -0 "$stop_browser_pid" || { echo 'Browser ended before the post-effect gate' >&2; exit 1; }
    sleep 0.1
  done
  [[ -f $PILOT_STOP_EVENT ]]
  verify_stop_daemon
  python3 - "$PILOT_CHECKPOINT.loss" "$PILOT_JOURNAL" "$PILOT_STOP_EVENT" <<'PY'
import json, pathlib, sys
saved, history = [json.loads(pathlib.Path(p).read_text()) for p in sys.argv[1:3]]
assert pathlib.Path(sys.argv[3]).read_text() == saved['container'] + '\n'
assert history['journalId'] == saved['journal']
rows = [r for r in history['operations'] if r['requestId'] == saved['id']]
assert len(rows) == 1 and rows[0]['action'] == 'stop' and rows[0]['state'] == 'pending'
print('Observed original pending Stop after upstream HTTP204, before executor termination.')
PY
  stopped=$(node -e 'process.stdout.write(JSON.parse(require("fs").readFileSync(process.argv[1])).container)' "$PILOT_CHECKPOINT.loss")
  [[ $(d inspect --format '{{.Id}} {{.State.Running}}' "$stopped") == "$stopped false" ]]
  echo 'Independent native Docker observation confirmed the exact stopped container before SIGKILL.'
  stop_agent_group KILL
  wait "$stop_browser_pid"; unset stop_browser_pid
  grep -qF 'Managed browser Stop: post-effect executor loss left the reply unconfirmed' "$root/stop-loss-browser.log"
  d restart "$(< "$root/container-id")" >/dev/null
  start_stop_agent "$root/agent-stop-loss-restart.log"
  wait_stop_ready
  node scripts/released-pair-pilot.cjs --managed-stop-loss-restart
  verify_stop_daemon
  echo 'Managed Stop native cases passed: committed and post-effect loss, original journals and unrelated resources retained.'
  exit 0
fi
if [[ ${PILOT_PREPARED:-} == true ]]; then
  node scripts/released-pair-pilot.cjs --prepared-seed
  kill "$agent_pid"; wait "$agent_pid" || [[ $? == 143 ]]; unset agent_pid
  mkdir -m 700 "$root/prepared"
  agent=("${agent_base[@]}" --https-prepared-store "$root/prepared")
  for grant in stage manifest preview journal status candidate-prepare candidate-apply; do
    agent+=( --https-deploy-grant "$grant" )
  done
  start_prepared_agent() {
    "${agent[@]}" > "$root/agent-prepared.log" 2>&1 &
    agent_pid=$!
    for _ in {1..30}; do
      if ! kill -0 "$agent_pid" 2>/dev/null; then
        echo 'Prepared agent exited during startup' >&2
        # Report only known fixed diagnostics, not raw agent output.
        grep -oE 'prepared candidate store must be separate from other agent state|prepared (candidate store|toolchain) unavailable|HTTPS deploy grant requires its configured backend' "$root/agent-prepared.log" >&2 || true
        exit 1
      fi
      if curl -ksS --max-time 1 "https://$PILOT_AGENT_ADDR/" >/dev/null 2>&1; then return; fi
      sleep 1
    done
    return 1
  }
  start_prepared_agent
  node scripts/released-pair-pilot.cjs --prepared-apply
  kill "$agent_pid"; wait "$agent_pid" || [[ $? == 143 ]]; unset agent_pid
  node scripts/released-pair-pilot.cjs --prepared-offline
  start_prepared_agent
  node scripts/released-pair-pilot.cjs --prepared-restart
  exit
fi
node scripts/released-pair-pilot.cjs
kill "$agent_pid"
wait "$agent_pid" || [[ $? == 143 ]]
unset agent_pid
if [[ ${PILOT_CANDIDATE:-} == true ]]; then
  node scripts/released-pair-pilot.cjs --while-agent-offline
fi
# The metrics job qualifies sampling and outage only; the released candidate
# job separately covers journal restart, cold custody and managed removal.
if [[ ${PILOT_METRICS:-} == true ]]; then exit 0; fi
"${agent[@]}" > "$root/agent-restart.log" 2>&1 &
agent_pid=$!
for _ in {1..30}; do
  kill -0 "$agent_pid" || { echo 'Native Dill agent exited during restart' >&2; exit 1; }
  if curl -ksS --max-time 1 "https://$PILOT_AGENT_ADDR/" >/dev/null 2>&1; then break; fi
  sleep 1
done
curl -ksS --max-time 1 "https://$PILOT_AGENT_ADDR/" >/dev/null
if [[ ${PILOT_CANDIDATE:-} == true ]]; then
  # Cold-copy the Brine custody only. Preserve the original target journal and
  # use the existing exact-request GET below; never resubmit the original write.
  d stop "$(< "$root/container-id")" >/dev/null
  d rm "$(< "$root/container-id")" >/dev/null
  rm "$root/container-id"
  sudo cp -a -- "$root/custody" "$root/custody-backup"
  sudo cp -a -- "$root/custody-backup" "$root/custody-recovered"
  for file in index.json deploy-token; do
    [[ $(sudo stat -c '%u:%a' "$root/custody-recovered/$file") == 0:600 ]]
    sudo cmp -s -- "$root/custody/$file" "$root/custody-recovered/$file"
  done
  sudo install -d -m 0700 -o root -g root "$root/custody-missing"
  # Separate read-only mount of the empty custody dir; no host socket and no
  # published port. Check only the fixed startup reason, not the whole log.
  failed=$(d run -d -v "$volume:/data" -v "$root/custody-missing:/custody:ro" \
    -e BRINE_AUTH_PASSWORD -e BRINE_API_TOKEN "$image" --bind 127.0.0.1 --port 17642 \
    --remote-enabled --remote-timeout 20s --remote-registry-dir /data/remote \
    --remote-deploy-credentials /custody/index.json)
  printf '%s\n' "$failed" > "$root/container-id"
  [[ $(timeout 20s docker --context default wait "$failed") == 1 ]]
  d logs "$failed" > "$root/custody-denial.log" 2>&1
  grep -qF 'separate remote deployment credential unavailable' "$root/custody-denial.log"
  d rm "$failed" >/dev/null
  rm "$root/container-id"
  sudo test ! -e "$root/custody-missing/index.json"
  d run --detach --network host --cidfile "$root/container-id" -v "$volume:/data" \
    -v /var/run/docker.sock:/var/run/docker.sock -v "$root/custody-recovered:/custody:ro" \
    -e BRINE_AUTH_PASSWORD -e BRINE_API_TOKEN "$image" \
    --bind 127.0.0.1 --port 17642 --remote-enabled --remote-timeout 20s \
    --remote-registry-dir /data/remote --remote-deploy-credentials /custody/index.json >/dev/null
  for _ in {1..30}; do
    if curl -fsS "$PILOT_BRINE_URL/api/health" >/dev/null 2>&1; then break; fi
    sleep 1
  done
  curl -fsS "$PILOT_BRINE_URL/api/health" >/dev/null
fi
node scripts/released-pair-pilot.cjs --after-restart
if [[ ${PILOT_CANDIDATE:-} == true ]]; then
  for file in index.json deploy-token; do
    sudo cmp -s -- "$root/custody-backup/$file" "$root/custody-recovered/$file"
  done
  echo 'Recovered external Brine deployment custody; missing index refused; original request GET matched after cold reopen.'
  kill "$agent_pid"; wait "$agent_pid" || [[ $? == 143 ]]; unset agent_pid
  "${agent[@]}" > "$root/agent-removal-restart.log" 2>&1 &
  agent_pid=$!
  d restart "$(< "$root/container-id")" >/dev/null
  for _ in {1..30}; do
    if curl -ksS --max-time 1 "https://$PILOT_AGENT_ADDR/" >/dev/null 2>&1 && curl -fsS "$PILOT_BRINE_URL/api/health" >/dev/null 2>&1; then break; fi
    sleep 1
  done
  node scripts/released-pair-pilot.cjs --after-removal-restart
fi
