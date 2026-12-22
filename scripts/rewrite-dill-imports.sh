#!/usr/bin/env bash
# Rewrite the import paths of the old Dill repository (github.com/umayr/dill) to
# where its packages are in this one, in every tracked Go file. Running it again
# changes nothing.
#
# To bring in a branch of the old repository, start where Dill was imported, so
# that both sides of the last merge have the same rewrite:
#   git switch -c <name> <the commit "Import Dill v0.31.0 with its history into dill/">
#   git merge -X subtree=dill <branch fetched from the old repository>
#   <this script>, then commit
#   git merge main
# Git moves a file the branch added to core/ along, but asks to confirm it: git add.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
old='"github\.com/umayr/dill/'
new='"github.com/umayr/brine/dill/'
{ git grep -lz "$old" -- "*.go" || true; } | while IFS= read -r -d '' file; do
  # core became internal in the move; the other packages kept their place.
  sed -e "s#${old}core\"#${new}internal/core\"#g" -e "s#$old#$new#g" "$file" >"$file.rewritten"
  # Keep the file's mode. gofmt puts the new paths in order.
  cat "$file.rewritten" >"$file"
  rm "$file.rewritten"
  gofmt -w "$file"
done
