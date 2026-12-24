package main

import (
	"os"
	"path/filepath"

	"github.com/umayr/brine/dill/host"
)

// fakeDraftPkl answers for the drafts by what their text holds. Nothing is
// evaluated.
const fakeDraftPkl = `#!/bin/sh
for last; do :; done
if grep -q '// not valid' "$last"; then
	cat >&2 <<ERR
–– Pkl Error ––
Cannot find property 'servces'.

6 | servces {
    ^^^^^^^
at config (file://$last, line 6)
ERR
	exit 1
fi
if grep -q 'docker.sock' "$last"; then
	echo '{"config":{"name":"","engine":"docker","services":{"web":{"image":"registry.example.com/synthetic/homepage-with-a-long-name:2.0.0","ports":[{"target":80,"published":8080,"protocol":"tcp","hostIp":null}],"mounts":[{"type":"bind","source":"/var/run/docker.sock","target":"/var/run/docker.sock","readOnly":true}]}}}}'
	exit 0
fi
echo '{"config":{"name":"","engine":"docker","services":{}}}'
`

func fixtureDraftOptions(dir string) (*host.ValidateOptions, error) {
	bin := filepath.Join(dir, "fixture-draft-pkl")
	if err := os.WriteFile(bin, []byte(fakeDraftPkl), 0o700); err != nil {
		return nil, err
	}
	return &host.ValidateOptions{PklPath: bin, PklCacheDir: dir}, nil
}
