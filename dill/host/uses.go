package host

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
)

// ProjectBind is a path of the project that services or jobs bind relatively. It holds
// names only, never content.
type ProjectBind struct {
	// Path is relative to the entrypoint's folder, with slashes, and "." for the
	// folder itself. It need not exist, and a link is named, not followed.
	Path string
	// Services and Jobs are the names that bind it, sorted. What a service's
	// snapshot block binds counts as the service's.
	Services, Jobs []string
}

// Covers reports whether binding b gives its users the file, which is named as
// [ProjectBind.Path] is.
func (b ProjectBind) Covers(file string) bool { return covers(b.Path, file) }

// binds lists the relative binds of every service and job of cfg, those that
// resolve inside base, sorted by path.
func binds(cfg *config.DillConfig, base string) ([]ProjectBind, error) {
	services, jobs := map[string]map[string]bool{}, map[string]map[string]bool{}
	use := func(by map[string]map[string]bool, path, name string) {
		if by[path] == nil {
			by[path] = map[string]bool{}
		}
		by[path][name] = true
	}
	paths := map[string]bool{}
	for _, w := range cfg.StorageWorkloads() {
		if w.Workload == nil {
			continue
		}
		volumes, err := w.Workload.NormalizedVolumes()
		if err != nil {
			return nil, err
		}
		by, name := services, w.Name
		if of, ok := strings.CutPrefix(name, config.SnapshotWorkload("")); ok {
			name = of
		} else if w.Job {
			by = jobs
		}
		for _, v := range volumes {
			if path, ok := insideOf(base, v.Source); ok && v.Type == "bind" {
				paths[path] = true
				use(by, path, name)
			}
		}
	}
	var out []ProjectBind
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		out = append(out, ProjectBind{Path: path, Services: slices.Sorted(maps.Keys(services[path])), Jobs: slices.Sorted(maps.Keys(jobs[path]))})
	}
	return out, nil
}

// insideOf is source relative to base, with slashes, when it is an absolute path
// that is base or below it: what a relative bind resolves to.
func insideOf(base, source string) (string, bool) {
	if !filepath.IsAbs(source) {
		return "", false
	}
	rel, err := filepath.Rel(base, filepath.Clean(source))
	if err != nil || !filepath.IsLocal(rel) && rel != "." {
		return "", false
	}
	return filepath.ToSlash(rel), true
}
