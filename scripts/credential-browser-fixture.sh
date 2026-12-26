#!/usr/bin/env bash
# Run the production server against unique synthetic credentials and no engine.
set -euo pipefail
umask 077
root=${BRINE_CREDENTIAL_FIXTURE_DIR:?Provide a private, canonical fixture directory}
state=$(mktemp -d "$root/general.XXXXXXXX")
unset BRINE_AUTH_USER BRINE_AUTH_PASSWORD BRINE_API_TOKEN
# The hashes of "fixture-only-not-a-secret" and "fixture-only-token".
printf '%s\n' '{"user":"admin","password_hash":{"salt":"Zml4dHVyZS1zYWx0LTAxNg==","key":"fJpTm3nRU6SuchG9wRg5NqtbBlyofWLTU7WRCT7aqsE="},"api_token_hash":"wJ6zb8xq91kyVpma+TYDoepHwgT9u8FjG/l7xyV69m8="}' > "$state/credentials.json"
# The browser tests build Brine once and name it here.
if [ -n "${BRINE_CREDENTIAL_FIXTURE_PROGRAM:-}" ]; then brine=("$BRINE_CREDENTIAL_FIXTURE_PROGRAM"); else brine=(go run ./cmd/brine); fi
exec "${brine[@]}" --bind 127.0.0.1 --port "${BRINE_CREDENTIAL_FIXTURE_PORT:-18085}" --data-dir "$state" --metrics --engine-socket "unix://$state/no-engine.sock"
