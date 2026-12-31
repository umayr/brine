#!/usr/bin/env bash
# Inside a container with no network and nothing but the released programs:
#   check-release-files.sh ARCH VERSION PKL_VERSION
# Both evaluate a recipe with the Pkl and the schema inside them, which has to be
# the published one, in /schema.
set -euo pipefail
arch=$1 version=$2 pkl=$3
cp "/dist/dill-linux-$arch" /usr/local/bin/dill
cp "/dist/brine-linux-$arch" /usr/local/bin/brine
cp "/dist/brinectl-linux-$arch" /usr/local/bin/brinectl
export HOME=/root
test "$(brinectl version)" = "$version"

uri=$(brine --print-schema)
# The package that holds the program's own files; the name, and the address of
# the published one, lead to it.
package=package://pkg.ushd.ca/dill@${uri#dill:schema@}-bundled
same=true
for file in /schema/*.pkl; do
  same+=" && read(\"$package#/${file##*/}\").bytes.sha256 == \"$(sha256sum <"$file" | cut -d ' ' -f 1)\""
done
recipe="amends \"$uri\"
name = \"alone\"
engine = \"docker\"
services { [\"app\"] { image = if ($same) \"busybox\" else throw(\"not the published schema\") } }"
printf '%s\n' "$recipe" >/tmp/compose.pkl

test "$(dill version)" = "$version"
dill validate -f /tmp/compose.pkl
test -x "$HOME/.local/share/dill/$pkl/pkl"
grep -q 'Apache License' <<<"$(dill licenses)"

about=$(brine --data-dir "$HOME/data" --version)
test "$(head -n 1 <<<"$about")" = "$version"
grep -qF "Pkl $pkl, inside this program" <<<"$about"
grep -q 'Apache License' <<<"$(brine licenses)"

BRINE_API_TOKEN=check BRINE_AUTH_PASSWORD=synthetic-check-password brine --data-dir "$HOME/data" \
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
request GET /api/stacks/local/alone/validate '' | grep -q '"valid":true' || { cat /tmp/log; exit 1; }
grep -F "using Pkl $pkl " /tmp/log | grep -qF "at $HOME/data/pkl/$pkl/pkl"
printf 'check\n' | brinectl login http://127.0.0.1:8080
grep -q 'local/alone' <<<"$(brinectl stacks)"
echo "the released programs work alone"
