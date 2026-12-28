#!/usr/bin/env bash
# The demo lab: a real Brine of the version in site.json with two hosts and
# made-up apps. For a throwaway Linux machine with Docker and Podman, run by a
# user who may use Docker and sudo. demo/down.sh removes it.
set -euo pipefail

demo=$(cd "$(dirname "$0")" && pwd)
state=$demo/state
version=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["version"])' "$demo/../site.json")
image=ghcr.io/umayr/brine:v$version
started=$(date +%s)

say() { printf '\n== %s (%ss)\n' "$1" $(($(date +%s) - started)); }
fail() { echo "demo: $*" >&2; exit 1; }

[[ $(uname -s) == Linux ]] || fail "the lab needs Linux"
for tool in docker podman python3 openssl git curl sudo; do
  command -v $tool >/dev/null || fail "$tool is not installed"
done
docker info >/dev/null 2>&1 || fail "this user cannot use Docker"
sudo -n true 2>/dev/null || fail "sudo has to work without a password"
for folder in /var/lib/brine /var/lib/brine-agent /srv/nas; do
  [[ ! -e $folder ]] || fail "$folder exists: run demo/down.sh, or use a clean machine"
done
sudo systemctl enable --quiet --now podman.socket podman-restart.service

say "certificates and a repository"
rm -rf "$state" && mkdir -p "$state/tls" "$state/git/home"
chmod 700 "$state"
(
  cd "$state/tls"
  openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=Demo lab" -keyout ca.key -out ca.crt 2>/dev/null
  openssl req -newkey rsa:2048 -nodes -subj "/CN=git.example.com" -keyout server.key -out server.csr 2>/dev/null
  printf 'subjectAltName=DNS:git.example.com,DNS:auth.example.com\nextendedKeyUsage=serverAuth\n' >server.ext
  openssl x509 -req -in server.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 30 -extfile server.ext -out server.crt 2>/dev/null
  openssl genrsa -out signing.key 2048 2>/dev/null
)
# The recipes, pinned to the schema of the version the lab runs.
cp -R "$demo/stacks" "$state/stacks"
find "$state/stacks" -name '*.pkl' -exec sed -i "s/dill:schema@[0-9.]*/dill:schema@$version/" {} +
python3 "$demo/repo.py" "$state/stacks/repo" "$state/git/home/homelab.git"

python3 - >"$state/credentials.json" <<'EOF'
import json, secrets
print(json.dumps({"url": "http://localhost:8080", "user": "admin",
                  "password": "demo-" + secrets.token_urlsafe(18), "token": "demo-" + secrets.token_urlsafe(30)}))
EOF
password=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["password"])' "$state/credentials.json")
token=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["token"])' "$state/credentials.json")

say "pull $image"
docker pull -q "$image" >/dev/null
# The lab's own certificate authority, beside the ones the image trusts.
docker run --rm --entrypoint cat "$image" /etc/ssl/certs/ca-certificates.crt >"$state/ca-bundle.crt"
cat "$state/tls/ca.crt" >>"$state/ca-bundle.crt"

say "the lab's own services"
gateway=$(docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}')
sudo systemd-run --quiet --unit=brine-demo --uid="$(id -u)" --property=AmbientCapabilities=CAP_NET_BIND_SERVICE \
  --property=Restart=always python3 "$demo/serve.py" "$gateway" "$state"

say "Brine"
sudo install -d -m 0700 /var/lib/brine /var/lib/dill/secrets
sudo install -d -m 0700 /var/lib/brine-demo
openssl rand -hex 24 | sudo install -m 0600 /dev/stdin /var/lib/brine-demo/oidc-secret
# A secret provider that is only a name here: nothing is bound to it.
openssl rand -hex 24 | sudo install -m 0600 /dev/stdin /var/lib/brine-demo/vault-token
sudo install -m 0600 /dev/stdin /var/lib/brine-demo/providers.json <<'EOF'
{"version": 1, "providers": {"version": 1, "connections": {"vault": {"vault": {
  "endpoint": "https://secrets.example.com:8200", "mount": "kv", "pathPrefix": "homelab",
  "tokenFile": {"path": "/var/lib/brine-demo/vault-token"}}}}}}
EOF
# Folders the apps read, with next to nothing in them.
sudo mkdir -p /srv/nas/media/music /srv/nas/photos /srv/nas/files/documents
echo "Washing machine: five years, until 2030." | sudo tee /srv/nas/files/documents/warranty.txt >/dev/null
BRINE_AUTH_PASSWORD=$password BRINE_API_TOKEN=$token docker run -d --name brine --label brine.demo=1 \
  --restart unless-stopped --stop-timeout 200 -p 127.0.0.1:8080:8080 \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v /var/lib/brine:/var/lib/brine \
  -v /var/lib/dill/secrets:/var/lib/dill/secrets \
  -v /var/lib/brine-demo:/var/lib/brine-demo:ro \
  -v "$state/ca-bundle.crt:/etc/ssl/certs/ca-certificates.crt:ro" \
  --add-host "git.example.com:$gateway" --add-host "auth.example.com:$gateway" --add-host "ntfy.example.com:$gateway" \
  -e BRINE_AUTH_PASSWORD -e BRINE_API_TOKEN \
  "$image" --bind 0.0.0.0 --data-dir /var/lib/brine --public-url http://localhost:8080 \
  --oidc-issuer https://auth.example.com --oidc-client-id brine --oidc-client-secret-file /var/lib/brine-demo/oidc-secret \
  --secret-providers /var/lib/brine-demo/providers.json >/dev/null
for _ in $(seq 60); do
  curl -fsS http://127.0.0.1:8080/api/health >/dev/null 2>&1 && break
  sleep 1
done
curl -fsS http://127.0.0.1:8080/api/health >/dev/null || { docker logs --tail 30 brine; fail "Brine does not answer"; }

say "stacks, hosts and their history"
LAB_ADDRESS=$gateway python3 "$demo/seed.py" "$state"

say "done: http://localhost:8080, user admin, password in demo/state/credentials.json"
