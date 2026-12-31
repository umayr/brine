package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/umayr/brine/dill/host"
)

// fakePkl stands in for the pkl program, so that validation runs through Dill's
// host package without evaluating anything or reaching a package server. It
// reports an evaluator failure with Pkl's own error layout, with frames in two
// files, for the homepage stack; and a plain failure for every other. The saved
// recipe of a stack given jobs instead evaluates, with those, and with a
// snapshot block where the stack is one of blocks.
const fakePkl = `#!/bin/sh
for last; do :; done
if [ "$1" = format ]; then cat; exit 0; fi
if [ "$1" = analyze ]; then
	folder=${last%/*}
	printf "$(cat "$0.imports-${folder##*/}")" "$folder"; exit 0
fi
case "$last" in
*/compose.pkl)
	folder=${last%/compose.pkl}
	saved="$0.jobs-${folder##*/}"
	if [ -f "$saved" ]; then cat "$saved"; exit 0; fi
esac
case "$last" in
*/homepage/*)
	dir=$(dirname "$last")
	cat >&2 <<ERR
–– Pkl Error ––
Type mismatch: expected String, got Int <b>not markup</b> <img src=x onerror=window.injected=true>

5 | engine = 1
           ^
at compose#engine (file://$last, line 5)
at compose (file://$last, line 3)
at shared (file://$dir/modules/shared.pkl, line 2)
ERR
	exit 1;;
esac
echo "Cannot evaluate this synthetic stack" >&2
exit 1
`

func fixtureValidateOptions(dir string, jobs map[string][]string, blocks []string) (*host.ValidateOptions, error) {
	bin := filepath.Join(dir, "fixture-pkl")
	if err := os.WriteFile(bin, []byte(fakePkl), 0o700); err != nil {
		return nil, err
	}
	for stack, names := range jobs {
		recipe := map[string]any{}
		for _, name := range names {
			recipe[name] = map[string]any{"image": "busybox", "command": []string{"true"}}
		}
		web := map[string]any{"image": "busybox"}
		if slices.Contains(blocks, stack) {
			web["snapshot"] = map[string]any{"image": "busybox", "save": []string{"true"}, "restore": []string{"true"}, "keep": map[string]any{"count": 1}}
		}
		answer, err := json.Marshal(map[string]any{"config": map[string]any{"name": stack, "engine": "docker", "services": map[string]any{"web": web}, "jobs": recipe}})
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(bin+".jobs-"+stack, answer, 0o600); err != nil {
			return nil, err
		}
	}
	return &host.ValidateOptions{PklPath: bin}, nil
}
