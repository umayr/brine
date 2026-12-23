package main

import (
	"os"
	"path/filepath"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/editorschema"
)

// fakePkl stands in for the pkl program, so that validation runs through Dill's
// host package without evaluating anything or reaching a package server. It
// reports an evaluator failure with Pkl's own error layout, with frames in two
// files, for the homepage stack; and a plain failure for every other. With
// withJobs the saved homepage recipe instead evaluates, with two jobs.
const fakePkl = `#!/bin/sh
for last; do :; done
if [ "$1" = format ]; then cat; exit 0; fi
# Reading a published schema: every version but 9.x answers with this build's.
case "$last" in
*/reflect.pkl)
	if grep -q 'dill@9\.' "$last"; then exit 1; fi
	cat "$0.schema"
	exit 0
esac
case "$last" in
*/homepage/compose.pkl)
	if [ -f "$0.jobs" ]; then
		echo '{"config":{"name":"homepage","engine":"docker","services":{"web":{"image":"busybox"}},"jobs":{"migrate":{"image":"busybox","command":["true"]},"seed":{"image":"busybox","command":["true"]}}}}'
		exit 0
	fi
esac
case "$last" in
*/homepage/*)
	dir=$(dirname "$last")
	cat >&2 <<ERR
–– Pkl Error ––
Type mismatch: expected String, got Int <b>not markup</b> <img src=x onerror=window.injected=true>

5 | engine = 1
           ^
at config#engine (file://$last, line 5)
at config (file://$last, line 3)
at shared (file://$dir/modules/shared.pkl, line 2)
ERR
	exit 1;;
esac
echo "Cannot evaluate this synthetic stack" >&2
exit 1
`

func fixtureValidateOptions(dir string, withJobs bool) (*host.ValidateOptions, error) {
	bin := filepath.Join(dir, "fixture-pkl")
	if err := os.WriteFile(bin, []byte(fakePkl), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(bin+".schema", editorschema.Built, 0o600); err != nil {
		return nil, err
	}
	if withJobs {
		if err := os.WriteFile(bin+".jobs", nil, 0o600); err != nil {
			return nil, err
		}
	}
	cache := filepath.Join(dir, "pkl-cache")
	if err := os.Mkdir(cache, 0o700); err != nil {
		return nil, err
	}
	return &host.ValidateOptions{PklPath: bin, PklCacheDir: cache}, nil
}
