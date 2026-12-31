package secretfiles

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
)

// UnavailableError lists the granted secrets whose files cannot be mounted. It
// carries names and reason codes, and for conflicting grants who has what.
type UnavailableError struct {
	Secrets []string
	// Conflicts are the [Requirement.ConflictText] of those no file can satisfy.
	Conflicts []string
}

func (e *UnavailableError) Error() string {
	said := []string{"SECRET_FILE_UNAVAILABLE:"}
	if len(e.Secrets) > 0 {
		said = append(said, "Secret files unavailable: "+strings.Join(e.Secrets, ", ")+".")
	}
	return strings.Join(append(said, e.Conflicts...), " ")
}

// Resolve validates the file of every secret the configuration grants and
// returns the mounts of each service and job.
func (r Root) Resolve(stack string, cfg *config.DillConfig) (config.SecretFiles, error) {
	files, _, err := r.resolve(stack, cfg, false)
	return files, err
}

// ResolveFound is Resolve for a plan that nothing is started from: a file that
// is not there or not as granted gets a fixed revision and is named instead.
func (r Root) ResolveFound(stack string, cfg *config.DillConfig) (config.SecretFiles, []string, error) {
	return r.resolve(stack, cfg, true)
}

func (r Root) resolve(stack string, cfg *config.DillConfig, found bool) (config.SecretFiles, []string, error) {
	if !identifier.MatchString(stack) {
		// Such a stack cannot have secret files, which matters only if it asks for one.
		reqs := Requirements(cfg)
		if len(reqs) == 0 {
			return config.SecretFiles{}, nil, nil
		}
		bad := &UnavailableError{}
		for _, req := range reqs {
			bad.Secrets = append(bad.Secrets, req.Name+" ("+string(InvalidRequest)+")")
		}
		return config.SecretFiles{}, nil, fmt.Errorf("%w The stack name must be a lowercase letter followed by up to 62 lowercase letters, digits or '-'.", bad)
	}
	files := config.SecretFiles{Dir: filepath.Join(r.path, stack), Mounts: map[string][]config.ResolvedSecret{}, JobMounts: map[string][]config.ResolvedSecret{}}
	revisions := map[string]string{}
	var bad, conflicts, missing []string
	for _, req := range Requirements(cfg) {
		if req.Conflict {
			conflicts = append(conflicts, req.ConflictText)
			continue
		}
		data, rev, err := r.Read(stack, req.Name, req.Grant)
		clear(data)
		if err != nil && found {
			revisions[req.Name] = unreadRevision
			missing = append(missing, req.Name)
			continue
		}
		if err != nil {
			var reason Error
			if !errors.As(err, &reason) {
				reason = Unavailable
			}
			bad = append(bad, req.Name+" ("+string(reason)+")")
			continue
		}
		revisions[req.Name] = rev
	}
	if len(bad)+len(conflicts) > 0 {
		return config.SecretFiles{}, nil, &UnavailableError{Secrets: bad, Conflicts: conflicts}
	}
	if err := r.addMounts(&files, stack, cfg, revisions); err != nil {
		return config.SecretFiles{}, nil, err
	}
	slices.Sort(missing)
	return files, missing, nil
}

// unreadRevision stands for a file that was not read: nothing is started from
// it, and reviews must be repeatable.
var unreadRevision = "f" + strings.Repeat("0", 40)

// Unread names the files a configuration grants without opening them, so that a
// stack can be stopped and removed after its files are gone.
func (r Root) Unread(stack string, cfg *config.DillConfig) config.SecretFiles {
	files := config.SecretFiles{Unread: true, Mounts: map[string][]config.ResolvedSecret{}, JobMounts: map[string][]config.ResolvedSecret{}}
	if !identifier.MatchString(stack) {
		return files
	}
	files.Dir = filepath.Join(r.path, stack)
	revisions := map[string]string{}
	for _, req := range Requirements(cfg) {
		revisions[req.Name] = unreadRevision
	}
	if err := r.addMounts(&files, stack, cfg, revisions); err != nil {
		return config.SecretFiles{Unread: true}
	}
	return files
}

func (r Root) addMounts(files *config.SecretFiles, stack string, cfg *config.DillConfig, revisions map[string]string) error {
	for _, w := range cfg.StorageWorkloads() {
		mounts := files.Mounts
		if w.Job {
			mounts = files.JobMounts
		}
		for _, g := range w.Workload.Secrets {
			path, err := r.Path(stack, g.Name)
			if err != nil {
				return err
			}
			mounts[w.Name] = append(mounts[w.Name], config.ResolvedSecret{
				Name: g.Name, Source: config.SecretFileTarget, Revision: revisions[g.Name], Target: g.Target,
				UID: g.UID, GID: g.GID, Mode: g.Mode, Variable: g.Variable,
				HostPath: path, HostUID: g.UID, HostGID: g.GID, HostMode: g.Mode,
			})
		}
	}
	return nil
}
