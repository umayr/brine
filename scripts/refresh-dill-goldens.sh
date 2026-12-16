#!/usr/bin/env bash
# Vendor Dill's golden fixtures for the release the Dockerfile bundles.
# Usage: scripts/refresh-dill-goldens.sh <dill-checkout> (or: make dill-goldens DILL=<dill-checkout>)
set -euo pipefail

dill=${1:?usage: $0 <dill-checkout>}
cd "$(dirname "$0")/.."
version=$(sed -n 's/^ARG DILL_VERSION=//p' Dockerfile)
tag="v$version"
commit=$(git -C "$dill" rev-parse --verify "$tag^{commit}")
out="internal/dill/testdata/dill-$version"

# Extract everything first so a missing file leaves the current copy untouched.
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
for set in preflight operation; do
  mkdir "$tmp/$set"
  git -C "$dill" ls-tree --name-only "$commit" "internal/$set/testdata/" >"$tmp/$set.list"
  [[ -s "$tmp/$set.list" ]] || { echo "no $set fixtures at $tag" >&2; exit 1; }
  while IFS= read -r path; do
    git -C "$dill" show "$commit:$path" >"$tmp/$set/${path##*/}"
  done <"$tmp/$set.list"
  rm "$tmp/$set.list"
done

cat >"$tmp/README.md" <<README
# Dill golden fixtures

Byte-for-byte copies from Dill tag \`$tag\`, commit \`$commit\`.
Do not edit them. Refresh with \`make dill-goldens DILL=<dill-checkout>\`.

- \`preflight/\` (\`internal/preflight/testdata\`): the contract set. Brine decodes the \`preview-*\` results with its \`dill.preflight/1\` decoder.
- \`operation/\` (\`internal/operation/testdata\`): denial inputs only. Brine has no \`dill.operation/1\` decoder, and every Dill-output decoder must refuse these.

The data is synthetic. It is not runtime output and does not qualify any target.
README

mkdir -p internal/dill/testdata
rm -rf internal/dill/testdata/dill-*
mv "$tmp" "$out"
chmod 755 "$out"

# Tests name the versioned directory; point them at the new one.
git grep -lE 'testdata/dill-[0-9.]+' -- '*_test.go' | while IFS= read -r file; do
  sed -E "s#testdata/dill-[0-9]+\.[0-9]+\.[0-9]+#testdata/dill-$version#g" "$file" >"$file.tmp"
  cat "$file.tmp" >"$file"
  rm "$file.tmp"
done
echo "vendored Dill $tag ($commit) into $out"
