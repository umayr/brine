#!/usr/bin/env bash
# A hint, never a failure: a GitHub notice for each Go function that HEAD adds,
# or makes more complex, over a cognitive complexity of 50, compared with where
# HEAD left BASE. It reads what is committed. Tests, generated code and fixtures
# are left out.
#   scripts/complexity-hint.sh origin/main
set -euo pipefail

limit=50
tool=github.com/uudashr/gocognit/cmd/gocognit@v1.3.0

skip() {
  echo "::notice::No complexity hint: $1."
  exit 0
}

cd "$(git rev-parse --show-toplevel)"
base=$(git merge-base "${1:-origin/main}" HEAD) || skip "the base to compare with is missing"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/base" "$tmp/head"
: >"$tmp/renamed"

left_out() {
  case "/$1" in
    *_test.go | *.pb.go | */testdata/* | /cmd/brine-fixture/* | /internal/hosttest/* | /internal/testutil/*) return 0 ;;
  esac
  return 1
}

# take REV PATH SIDE: PATH as it is in REV, unless it is left out.
take() {
  if left_out "$2"; then return; fi
  mkdir -p "$tmp/$3/$(dirname "$2")"
  git show "$1:$2" >"$tmp/$3/$2"
  if grep -qE '^// Code generated .* DO NOT EDIT\.$' "$tmp/$3/$2"; then rm "$tmp/$3/$2"; fi
}

git -c core.quotePath=false diff --name-status --find-renames --diff-filter=AMDR "$base" HEAD -- '*.go' >"$tmp/changed"
while IFS=$'\t' read -r status from to; do
  to=${to:-$from}
  case $status in
    A) take HEAD "$to" head ;;
    D) take "$base" "$from" base ;;
    *)
      take "$base" "$from" base
      take HEAD "$to" head
      printf '%s\t%s\n' "$to" "$from" >>"$tmp/renamed"
      ;;
  esac
done <"$tmp/changed"
[ -n "$(find "$tmp/head" -name '*.go')" ] || exit 0

go run "$tool" -f $'{{.Complexity}}\t{{.Pos.Filename}}\t{{.Pos.Line}}\t{{.FuncName}}' \
  "$tmp/base" "$tmp/head" >"$tmp/found" || skip "gocognit could not be run"

# A function is the one before of the same name in the same file, or in the file
# that was renamed to it. One that moved or was renamed is found among those that
# are gone from their place: by its name, or else by its body.
awk -F '\t' -v limit="$limit" -v tmp="$tmp/" '
  function body(path, at,   line, n, text) {
    while ((getline line < path) > 0) {
      if (++n <= at) continue
      text = text line "\n"
      if (line ~ /^}/) break
    }
    close(path)
    return text
  }
  FILENAME == tmp "renamed" { was[$1] = $2; next }
  {
    path = substr($2, length(tmp) + 1)
    side = substr(path, 1, 4)
    file = substr(path, 6)
    key = file SUBSEP $4
  }
  side == "base" {
    if (!(key in before) || $1 + 0 > before[key]) before[key] = $1 + 0
    if ($1 + 0 > limit) text[key] = body($2, $3)
    next
  }
  {
    from = (file in was) ? was[file] : file
    kept[from SUBSEP $4] = 1
    if ($1 + 0 <= limit) next
    n++
    score[n] = $1 + 0; at[n] = $3; name[n] = $4; in_file[n] = file
    old[n] = from SUBSEP $4; code[n] = body($2, $3)
  }
  END {
    for (key in before) {
      if (key in kept) continue
      split(key, part, SUBSEP)
      if (!(part[2] in named) || before[key] > named[part[2]]) named[part[2]] = before[key]
      if (key in text) bodied[text[key]] = before[key]
    }
    for (i = 1; i <= n; i++) {
      prior = ""
      if (old[i] in before) prior = before[old[i]]
      else if (name[i] in named) prior = named[name[i]]
      else if (code[i] in bodied) prior = bodied[code[i]]
      if (prior != "" && score[i] <= prior) continue
      printf "::notice file=%s,line=%d::%s has cognitive complexity %d (%s), over %d: it may be hard to follow.\n", \
        in_file[i], at[i], name[i], score[i], (prior == "" ? "new" : "was " prior), limit
    }
  }
' "$tmp/renamed" "$tmp/found"
