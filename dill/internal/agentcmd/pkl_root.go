package agentcmd

import (
	"path/filepath"
	"regexp"

	"github.com/umayr/brine/dill/internal/loader"
)

var snapshotDirectory = regexp.MustCompile(`^snapshot-[0-9a-f]{32}$`)

// pklEnv is the evaluator part of a child's environment: which Pkl to run, and
// the staged snapshot it may read. Outside a snapshot it is the entrypoint's
// own directory, so the limit is never wider than the project.
func pklEnv(pkl, entrypoint string) []string {
	env := []string{"DILL_PKL_PATH=" + pkl}
	if entrypoint == "" {
		return env
	}
	root := filepath.Dir(entrypoint)
	for dir := root; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if snapshotDirectory.MatchString(filepath.Base(dir)) {
			root = dir
			break
		}
	}
	return append(env, loader.RootDirEnv+"="+root)
}
