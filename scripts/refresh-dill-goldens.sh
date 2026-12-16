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
git -C "$dill" show "$commit:testdata/golden/manifest.json" >"$tmp/manifest.json"
grep -q '"version": "dill.golden-manifest/1"' "$tmp/manifest.json" || { echo "unknown golden manifest at $tag" >&2; exit 1; }
# The manifest lists one set per line.
sets=$(sed -n 's/.*"name": "\([a-z-]*\)".*"path": "\([A-Za-z0-9/_-]*\)".*/\1 \2/p' "$tmp/manifest.json")
[[ -n $sets ]] || { echo "no golden sets at $tag" >&2; exit 1; }
while read -r set dir; do
  mkdir "$tmp/$set"
  git -C "$dill" ls-tree -r --name-only "$commit" "$dir/" >"$tmp/$set.list"
  [[ -s "$tmp/$set.list" ]] || { echo "no $set fixtures at $tag" >&2; exit 1; }
  while IFS= read -r path; do
    file="$tmp/$set/${path#"$dir/"}"
    mkdir -p "${file%/*}"
    git -C "$dill" show "$commit:$path" >"$file"
  done <"$tmp/$set.list"
  rm "$tmp/$set.list"
done <<<"$sets"

cat >"$tmp/README.md" <<README
# Dill golden fixtures

Byte-for-byte copies from Dill tag \`$tag\`, commit \`$commit\`.
Do not edit them. Refresh with \`make dill-goldens DILL=<dill-checkout>\`.

\`manifest.json\` is Dill's \`testdata/golden/manifest.json\`. Each set it names is a directory here, with its contract and source path.

Brine has no \`dill.operation/1\` decoder: \`operation/\` holds denial inputs, and every Dill-output decoder must refuse them.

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
