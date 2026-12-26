#!/usr/bin/env bash
# Inside a container with no network and nothing but the released programs:
#   check-release-files.sh ARCH VERSION PKL_VERSION
# Both evaluate a recipe that needs no package, with the Pkl inside them.
set -euo pipefail
arch=$1 version=$2 pkl=$3
cp "/dist/dill-linux-$arch" /usr/local/bin/dill
cp "/dist/brine-linux-$arch" /usr/local/bin/brine
export HOME=/root

recipe='output { renderer = new JsonRenderer {} }
config = new Dynamic { name = "alone"; engine = "docker"; services = new Mapping { ["app"] = new Dynamic { image = "busybox" } } }'
printf '%s\n' "$recipe" >/tmp/compose.pkl

test "$(dill version)" = "$version"
dill validate -f /tmp/compose.pkl
test -x "$HOME/.local/share/dill/$pkl/pkl"
grep -q 'Apache License' <<<"$(dill licenses)"

about=$(brine --data-dir /tmp/data --version)
test "$(head -n 1 <<<"$about")" = "$version"
grep -qF "Pkl $pkl, inside this program" <<<"$about"
grep -q 'Apache License' <<<"$(brine licenses)"

BRINE_API_TOKEN=check BRINE_AUTH_PASSWORD=synthetic-check-password brine --data-dir /tmp/data \
  --engine-socket /tmp/no-engine.sock >/tmp/log 2>&1 &
request() { # method, path, body
  exec 3<>/dev/tcp/127.0.0.1/8080
  printf '%s %s HTTP/1.0\r\nHost: 127.0.0.1:8080\r\nAuthorization: Bearer check\r\nContent-Length: %s\r\n\r\n%s' \
    "$1" "$2" "${#3}" "$3" >&3
  cat <&3
}
for _ in $(seq 1 60); do request GET /api/health '' 2>/dev/null | grep -q ok && break || sleep 1; done
body=${recipe//\"/\\\"}
request POST /api/stacks "{\"name\":\"alone\",\"pkl_content\":\"${body//$'\n'/\\n}\"}" | grep -q '"name":"alone"'
request GET /api/stacks/alone/validate '' | grep -q '"valid":true' || { cat /tmp/log; exit 1; }
grep -F "using Pkl $pkl " /tmp/log | grep -qF "at /tmp/data/pkl/$pkl/pkl"
echo "the released programs work alone"
