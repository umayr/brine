#!/usr/bin/env bash
# What the Full checks workflow runs on real Docker and Podman, for one Linux
# machine. See docs/full-checks.md.
#
#   scripts/full-checks.sh                every part, the three engines side by side
#   scripts/full-checks.sh PART...        some parts (--list names them)
#   scripts/full-checks.sh step NAME      one step's commands; the workflows call this
#
# It deploys and removes on Docker, rootful Podman and rootless Podman: run it
# on a disposable or build machine only. Exit status: 0 everything passed, 1 a
# part failed, 2 a part was skipped or nothing could run.
set -euo pipefail
cd "$(dirname "$0")/.."
export GOFLAGS=${GOFLAGS:--tags=containers_image_openpgp,exclude_graphdriver_devicemapper,exclude_graphdriver_btrfs}

# ---- the steps: the only place their commands are written
#
# A step takes its engine from the environment: DOCKER_HOST, PODMAN_SOCKET,
# PAIRED_SOCKET, E2E_CONTEXT, E2E_LOGS and E2E_PORT_BASE. E2E_FEATURE picks
# the cases of one feature.

build_dill() { [[ -n ${DILL_PREBUILT:-} ]] || make dill; }

step() {
  case $1 in
  privileged-docker) build_dill && bash dill/scripts/qualify-privileged.sh docker ;;
  privileged-podman) build_dill && bash dill/scripts/qualify-privileged.sh podman ;;
  image-lock) build_dill && IMAGE_LOCK_PILOT_DISPOSABLE_DOCKER=yes bash dill/scripts/image-lock-pilot.sh ;;
  private-pull-docker) build_dill && DILL_TEST_PRIVATE_PULL=yes bash dill/scripts/qualify-private-pull.sh docker ;;
  private-pull-podman) build_dill && DILL_TEST_PRIVATE_PULL=yes bash dill/scripts/qualify-private-pull.sh podman ;;
  offsite-docker) bash dill/scripts/qualify-offsite.sh docker ;;
  offsite-podman) bash dill/scripts/qualify-offsite.sh podman ;;
  move) bash dill/scripts/qualify-move.sh ;; # uses all three engines
  reboot) bash dill/scripts/qualify-reboot.sh ;; # engines of its own, in containers
  integration-docker)
    DILL_TEST_ENGINE=docker DOCKER_HOST=unix:///var/run/docker.sock DILL_TEST_TIMEOUT=2m make integration-test
    ;;
  integration-podman) DILL_TEST_ENGINE=podman DILL_TEST_TIMEOUT=2m make integration-test ;;
  realstack-docker)
    DILL_TEST_ENGINE=docker DOCKER_HOST=unix:///var/run/docker.sock DILL_TEST_TIMEOUT=2m make realstack-test
    ;;
  realstack-podman) DILL_TEST_ENGINE=podman DILL_TEST_TIMEOUT=2m make realstack-test ;;
  agent)
    pkl --version
    docker --host unix:///var/run/docker.sock image inspect docker.io/library/alpine:3.22 >/dev/null 2>&1 ||
      docker --host unix:///var/run/docker.sock pull docker.io/library/alpine:3.22
    local log
    log=$(mktemp)
    BRINE_DEPLOY_TEST_HOST=unix:///var/run/docker.sock BRINE_DEPLOY_TEST_KIND=docker \
      go test ./cmd/brine -run '^TestBrinesOwnAgent' -count=1 -v -timeout 10m | tee "$log"
    # A skipped test proves nothing.
    if grep -- '--- SKIP' "$log"; then return 1; fi
    grep -c -- '--- PASS: TestBrinesOwnAgent' "$log"
    rm -f "$log"
    ;;
  release-files) release_files ;; # Docker only runs them; VERSION names them
  e2e-harness) python3 -m unittest discover -s tests/e2e -v ;;
  e2e-docker)
    python3 tests/e2e/run.py --docker-context "$E2E_CONTEXT" --logs "$E2E_LOGS" \
      ${E2E_PORT_BASE:+--port-base "$E2E_PORT_BASE"} ${E2E_FEATURE:+"$E2E_FEATURE"}
    ;;
  e2e-podman)
    python3 tests/e2e/run.py --podman-socket "$PODMAN_SOCKET" --paired-podman-socket "$PAIRED_SOCKET" \
      --logs "$E2E_LOGS" ${E2E_PORT_BASE:+--port-base "$E2E_PORT_BASE"} ${E2E_FEATURE:+"$E2E_FEATURE"}
    ;;
  image-smoke) # of brine:ci, built with VERSION=ci
    docker run --rm brine:ci --version
    test "$(docker run --rm --entrypoint /usr/local/bin/dill brine:ci version)" = ci
    test "$(docker run --rm --entrypoint /usr/local/bin/brinectl brine:ci version)" = ci
    docker run --rm --entrypoint /usr/local/bin/pkl brine:ci --version
    ;;
  image-browser) # packaged checks in Chromium, of brine:ci
    node scripts/ci-container-attachments.cjs
    node scripts/ci-cleanup-recovery.cjs
    timeout 8m node scripts/ci-local-deploy-interruption.cjs
    health_follows_port
    node scripts/ci-registry-pull.cjs
    node scripts/ci-local-console.cjs
    ;;
  *) echo "no step $1" >&2 && return 2 ;;
  esac
}

# What a release attaches, and that this machine's programs work alone: in a
# container with nothing in it and no network.
release_files() (
  make dist
  arch=$(go env GOARCH)
  version=$("bin/dist/dill-linux-$arch" version)
  test "$version" != dev
  test "$version" = "${VERSION:-$version}"
  # The package a release publishes, and its files to compare with the programs'.
  rm -rf bin/schema bin/schema-files
  number=$(grep -xE 'v[0-9]+\.[0-9]+\.[0-9]+' <<<"$version" || echo v0.0.0)
  python3 dill/scripts/install-pkl.py bin/pkl
  PKL="$PWD/bin/pkl" python3 dill/scripts/package-schema.py --version "${number#v}" --output bin/schema
  python3 -m zipfile -e "bin/schema/dill@${number#v}.zip" bin/schema-files
  docker run --rm --network none -v "$PWD/bin/dist:/dist:ro" -v "$PWD/bin/schema-files:/schema:ro" -v "$PWD/scripts/check-release-files.sh:/check.sh:ro" \
    debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979 \
    bash /check.sh "$arch" "$version" "$(python3 dill/scripts/install-pkl.py --version)"
)

# The image's own health check follows --port, not 8080.
health_follows_port() (
  cid=$(docker run -d -v /data -p 127.0.0.1:18089:18089 brine:ci --port 18089 --bind 0.0.0.0 --api-token synthetic-ci-token)
  trap 'docker rm -f -v "$cid" >/dev/null' EXIT
  for _ in $(seq 1 30); do curl -fsS http://127.0.0.1:18089/api/health >/dev/null && break || sleep 1; done
  docker exec "$cid" brine healthcheck
)

if [[ ${1:-} == step ]]; then
  step "${2:?step NAME}"
  exit
fi

# ---- the parts: a step with the engines it uses

# Engines: d Docker, f rootful Podman, r rootless Podman. A part holds them for
# itself: some tests compare everything an engine has before and after. The
# end-to-end cases on Podman use both sockets, the second as the paired host.
# name|lane|engines
PARTS='
integration-docker|d|d
realstack-docker|d|d
privileged-docker|d|d
image-lock|d|d
private-pull-docker|d|d
offsite-docker|d|d
reboot|d|d
agent|d|d
e2e-docker|d|d
image|d|d
integration-podman-rootful|f|f
realstack-podman-rootful|f|f
privileged-podman|f|f
offsite-podman|f|f
e2e-podman-rootful|f|fr
move|f|dfr
integration-podman-rootless|r|r
realstack-podman-rootless|r|r
private-pull-podman|r|dr
e2e-podman-rootless|r|fr
'

names=$(awk -F'|' 'NF {print $1}' <<<"$PARTS")
if [[ ${1:-} == --list ]]; then
  echo "$names"
  exit
fi
wanted=${*:-$names}
for p in $wanted; do
  grep -qx -- "$p" <<<"$names" || { echo "no part $p; see --list" >&2; exit 2; }
done

# A lock handed down by the caller (flock) is the caller's to hold. What Podman
# leaves running, such as its DNS server, must not inherit and keep it.
exec 3>&- 4>&- 5>&- 6>&- 7>&- 8>&- 9>&-

refuse() { echo "full-checks: $*" >&2 && exit 2; }
[[ $(uname -s) == Linux ]] || refuse "needs Linux"
for tool in go make docker podman pkl python3 node npm jq openssl curl git flock; do
  command -v "$tool" >/dev/null || refuse "$tool is not installed"
done
[[ $(pkl --version) == "Pkl $(python3 dill/scripts/install-pkl.py --version) "* ]] || refuse "needs the pinned Pkl"
[[ -z ${DOCKER_HOST:-}${DOCKER_CONTEXT:-}${CONTAINER_HOST:-} ]] || refuse "unset DOCKER_HOST, DOCKER_CONTEXT and CONTAINER_HOST"
sudo -n true 2>/dev/null || refuse "rootful Podman needs sudo without a password"
export XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}

run=$(mktemp -d "${TMPDIR:-/tmp}/full-checks.XXXXXX")
logs=$run/logs
mkdir "$logs" "$run/rootful" "$run/rootless" "$run/bin"
: >"$run/results"
: >"$run/left"
rootful=$run/rootful/podman.sock
rootless=$run/rootless/podman.sock

# What the Podman suites need of the registries, for services of our own, so
# that nothing of the machine's configuration changes. The end-to-end cases run
# plain-HTTP registries on their port base plus 1 and plus 3.
cat >"$run/registries.conf" <<'EOF'
unqualified-search-registries = ["docker.io"]
# Google's public copy of Docker Hub first, and Docker Hub when it cannot serve
# an image: Docker Hub limits how much is pulled without an account.
[[registry]]
prefix = "docker.io"
location = "docker.io"
[[registry.mirror]]
location = "mirror.gcr.io"
[[registry]]
location = "localhost:23001"
insecure = true
[[registry]]
location = "localhost:23003"
insecure = true
[[registry]]
location = "localhost:24001"
insecure = true
[[registry]]
location = "localhost:24003"
insecure = true
EOF
export CONTAINERS_REGISTRIES_CONF=$run/registries.conf

# The command line of each engine. Rootful Podman is asked directly: an
# interrupt ends our service before the sweep.
engine_cli() {
  case $1 in
  d) shift && docker "$@" ;;
  f) shift && sudo podman "$@" ;;
  r) shift && podman "$@" ;;
  esac
}
# Containers, volumes and networks, and the images made here rather than pulled.
inventory() {
  engine_cli "$1" ps -a --format 'container {{.Names}}'
  engine_cli "$1" volume ls -q | sed 's/^/volume /'
  engine_cli "$1" network ls --format 'network {{.Name}}'
  engine_cli "$1" images --format '{{.Repository}}:{{.Tag}} {{.ID}}' |
    awk '$1 ~ /^<none>/ || $1 ~ /^(localhost|127\.).*:<none>$/ {print "image " $2; next}
         $1 !~ /^(docker\.io\/|ghcr\.io\/|quay\.io\/)/ && $1 ~ /^(localhost|127\.|brine:)/ {print "image " $1}'
}

# A part that does not remove what it made is a finding, and an interrupted one
# cannot: note what is left, then remove it by name. The caller holds the engine.
sweep() { # engine, part
  local e=$1 new kind name
  [[ -f $run/before-$e ]] || return 0
  new=$(comm -13 "$run/before-$e" <(inventory "$e" | sort))
  [[ -n $new ]] || return 0
  while read -r kind name; do
    echo "$2: $e $kind $name" >>"$run/left"
    case $kind in
    container) engine_cli "$e" rm -f -v "$name" ;;
    volume) engine_cli "$e" volume rm "$name" ;;
    network) engine_cli "$e" network rm "$name" ;;
    image) engine_cli "$e" rmi "$name" ;;
    esac >/dev/null 2>&1 || echo "$2: $e could not remove it" >>"$run/left"
  done <<<"$(sort -k1,1 <<<"$new")" # containers, images, networks, volumes
}
stop_tree() {
  local child
  for child in $(pgrep -P "$1"); do stop_tree "$child"; done
  kill -TERM "$1" 2>/dev/null || :
}

started_services='' lanes=()
cleanup() {
  status=$?
  trap - EXIT
  trap '' INT TERM HUP
  local lane e
  for lane in ${lanes[@]+"${lanes[@]}"}; do stop_tree "$lane"; done
  if ((${#lanes[@]})); then # interrupted: its parts did not sweep
    for e in d f r; do sweep "$e" interrupted || echo "full-checks: could not look for leftovers ($e)" >&2; done
    cat "$run/left"
  fi
  if [[ -n $started_services ]]; then
    # By the socket's path, which only these two processes have.
    sudo pkill -f -- "system service --time=0 unix://$rootful" || :
    pkill -f -- "system service --time=0 unix://$rootless" || :
  fi
  docker context rm -f brine-full-checks >/dev/null 2>&1 || :
  sudo rm -rf -- "$run/rootful" "$run/rootless" "$run/bin"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM HUP

# Beside Docker, which drops what is forwarded, netavark's nftables rules leave
# rootful containers without a network: it has to write iptables rules.
sudo env CONTAINERS_REGISTRIES_CONF="$CONTAINERS_REGISTRIES_CONF" NETAVARK_FW=iptables \
  podman system service --time=0 "unix://$rootful" >"$logs/service-rootful.log" 2>&1 &
podman system service --time=0 "unix://$rootless" >"$logs/service-rootless.log" 2>&1 &
started_services=1
for socket in "$rootful" "$rootless"; do
  for _ in $(seq 1 30); do [[ -S $socket ]] && break || sleep 1; done
  [[ -S $socket ]] || refuse "no Podman socket appeared; see $logs"
done
sudo chown "$(id -u):$(id -g)" "$rootful"
docker context rm -f brine-full-checks >/dev/null 2>&1 || :
docker context create brine-full-checks --docker host=unix:///var/run/docker.sock >/dev/null

# Everything a run adds is removed, so it starts only where nothing runs.
used=$(awk -F'|' -v wanted="$(echo $wanted)" 'BEGIN {n = split(wanted, w, " "); for (i = 1; i <= n; i++) want[w[i]] = 1}
  $1 in want {print $3}' <<<"$PARTS")
for e in d f r; do
  [[ $used == *$e* ]] || continue
  [[ -z $(engine_cli "$e" ps -aq) ]] || refuse "an engine ($e) has containers; use one with nothing to keep"
  inventory "$e" | sort >"$run/before-$e"
done

# A rootless Podman that started before / was shared keeps it private, and a
# bind mount then cannot follow the host's.
if [[ $used == *r* && $(podman unshare awk '$5 == "/" {print $7}' /proc/self/mountinfo) == - ]]; then
  refuse "rootless Podman sees / as private: run 'sudo mount --make-rshared /', then 'podman system migrate'"
fi
if [[ $used == *d* && $(docker info --format '{{json .RegistryConfig.Mirrors}}') != *mirror.gcr.io* ]]; then
  echo "full-checks: Docker has no mirror, so Docker Hub's pull limit can fail this run; see docs/full-checks.md" >&2
fi

# The rootful tests call "podman" themselves. Some serve a Podman of their own,
# with storage of its own, which only the local program can.
podman=$(command -v podman)
printf '#!/bin/sh\ncase $1 in --root | unshare) exec %s "$@" ;; esac\nexec %s --remote --url unix://%s "$@"\n' \
  "$podman" "$podman" "$rootful" >"$run/bin/podman"
chmod +x "$run/bin/podman"

# The end-to-end upgrade case reads the last release from Git. A copy of the
# sources without history reads the public repository's.
history=
if [[ $wanted == *e2e-* ]] && ! git rev-parse --git-dir >/dev/null 2>&1; then
  history=$run/history.git
  git clone -q --bare --filter=blob:none https://github.com/umayr/brine "$history" ||
    refuse "no Git history, and the repository could not be cloned"
fi

echo "full-checks: preparing; logs in $logs"
{
  [[ -d node_modules ]] || npm ci
  npm run -s build:web
  make dill
} >"$logs/prepare.log" 2>&1 || { tail -30 "$logs/prepare.log"; refuse "could not prepare"; }
export DILL_PREBUILT=1 DILL_BINARY=$PWD/bin/dill BRINE_DISPOSABLE_ENGINE=yes

# The commands of one part, in the environment of its engine.
part() {
  local name=$1
  case $name in
  *-podman-rootful | privileged-podman | offsite-podman | move)
    export PODMAN_SOCKET=unix://$rootful PAIRED_SOCKET=unix://$rootless E2E_PORT_BASE=23000 ;;
  *-podman-rootless | private-pull-podman)
    export PODMAN_SOCKET=unix://$rootless PAIRED_SOCKET=unix://$rootful E2E_PORT_BASE=24000 ;;
  esac
  export E2E_LOGS=$logs/$name E2E_CONTEXT=brine-full-checks E2E_PORT_BASE=${E2E_PORT_BASE:-22000}
  case $name in
  integration-podman-rootful) PATH=$run/bin:$PATH step integration-podman ;;
  realstack-podman-rootful) PATH=$run/bin:$PATH step realstack-podman ;;
  integration-podman-rootless) step integration-podman ;;
  realstack-podman-rootless) step realstack-podman ;;
  e2e-podman-*)
    step e2e-harness
    if [[ -n $history ]]; then export GIT_DIR=$history; fi # not for the harness's own tests
    step e2e-podman
    ;;
  e2e-docker)
    step e2e-harness
    if [[ -n $history ]]; then export GIT_DIR=$history; fi
    step e2e-docker
    ;;
  image)
    make docker IMAGE=brine TAG=ci VERSION=ci
    step image-smoke
    step image-browser
    docker rmi brine:ci
    ;;
  *) step "$name" ;;
  esac
}

# Why a part failed, or what it left out when it passed.
reason() {
  local state=$1 log=$2 summary=$3 n
  if [[ $state == failed ]]; then
    { grep -E -- '^ *--- FAIL|^FAILED |^FAIL|[Ee]rror|AssertionError' "$log" || tail -3 "$log"; } |
      head -4 | cut -c1-200 | tr '\n|' '; '
    return
  fi
  n=$(grep -c -- '--- SKIP' "$log" || :)
  if ((n > 0)); then echo -n "$n tests skipped (see log) "; fi
  if [[ -f $summary ]]; then awk -F'|' '$3 == " skipped " {printf "skipped:%s(%s) ", $2, $5}' "$summary"; fi
}

# Where a Dill state folder claims an engine, dill refuses to run from outside
# it. Such a volume may be a host agent's, so it is not removed; the parts that
# run Dill on their own are skipped. Brine under test claims what it likes.
claimed_engine() { # part, engines
  local e engines=$2
  [[ $1 != e2e-* && $1 != image && $1 != move ]] || return 0
  if [[ $1 == private-pull-podman ]]; then engines=r; fi # Docker only holds its registry
  for e in d f r; do
    [[ $engines == *$e* && -n $(engine_cli "$e" volume ls -q --filter label=dill.state-marker) ]] && echo "$e" && return
  done
  return 0
}

# A lane holds its part's engines, always taken in one order.
lane() {
  local name engines e log started state status fds fd claimed why
  while IFS='|' read -r name _ engines; do
    grep -qx -- "$name" <<<"$(tr ' ' '\n' <<<"$wanted")" || continue
    log=$logs/$name.log
    fds=()
    for e in d f r; do
      [[ $engines == *$e* ]] || continue
      exec {fd}>"$run/lock-$e"
      flock "$fd"
      fds+=("$fd")
    done
    started=$SECONDS
    claimed=$(claimed_engine "$name" "$engines")
    if [[ -n $claimed ]]; then
      state=skipped
      why="engine $claimed has a dill-state volume; remove it if no host agent uses that engine"
    else
      echo "started $name"
      status=0
      # Not in a condition, so that set -e holds inside the part.
      set +e
      (set -e; part "$name") >"$log" 2>&1 </dev/null
      status=$?
      set -e
      state=passed
      ((status == 0)) || state=failed
      why=$(reason "$state" "$log" "$logs/$name/summary.md")
      for e in d f r; do
        if [[ $engines == *$e* ]]; then sweep "$e" "$name"; fi
      done
    fi
    for fd in "${fds[@]}"; do exec {fd}>&-; done
    echo "$name|$state|$((SECONDS - started))|$why" >>"$run/results"
    echo "${state^^} $name ($((SECONDS - started))s)"
  done <<<"$(awk -F'|' -v lane="$1" '$2 == lane' <<<"$PARTS")"
}

begun=$SECONDS
for l in d f r; do
  lane "$l" &
  lanes+=($!)
done
wait "${lanes[@]}" # not the services, which run until cleanup
lanes=()

echo
printf '| Part | Result | Seconds | Why or what was left out |\n|---|---|---|---|\n'
failed=0 skipped=0
for name in $wanted; do
  row=$(grep "^$name|" "$run/results" || echo "$name|skipped|0|it never started")
  echo "| ${row//|/ | } |"
  case $row in
  *'|failed|'*) failed=$((failed + 1)) ;;
  *'|skipped|'*) skipped=$((skipped + 1)) ;;
  esac
done
if [[ -s $run/left ]]; then
  printf '\nLeft behind by parts and removed (d Docker, f rootful, r rootless):\n'
  cat "$run/left"
fi
printf '\n%s failed, %s skipped in %ss. Logs: %s\n' "$failed" "$skipped" "$((SECONDS - begun))" "$logs"
printf 'Not run here: the checks that need no engine (make build test vet), macOS and arm64.\n'
((failed == 0)) || exit 1
((skipped == 0)) || exit 2
