package secretfiles

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/umayr/dill/internal/config"
)

// UnavailableError lists the granted secrets whose files cannot be mounted. It
// carries names and reason codes only.
type UnavailableError struct{ Secrets []string }

func (e *UnavailableError) Error() string {
	return "SECRET_FILE_UNAVAILABLE: Secret files unavailable: " + strings.Join(e.Secrets, ", ") + "."
}

// Resolve validates the file of every secret the configuration grants and
// returns the mounts of each service.
func (r Root) Resolve(stack string, cfg *config.DillConfig) (config.SecretFiles, error) {
	if !identifier.MatchString(stack) {
		// Such a stack cannot have secret files, which matters only if it asks for one.
		reqs := Requirements(cfg)
		if len(reqs) == 0 {
			return config.SecretFiles{}, nil
		}
		bad := &UnavailableError{}
		for _, req := range reqs {
			bad.Secrets = append(bad.Secrets, req.Name+" ("+string(InvalidRequest)+")")
		}
		return config.SecretFiles{}, fmt.Errorf("%w The stack name must be a lowercase letter followed by up to 62 lowercase letters, digits or '-'.", bad)
	}
	files := config.SecretFiles{Dir: filepath.Join(r.path, stack), Mounts: map[string][]config.ResolvedSecret{}}
	revisions := map[string]string{}
	var bad []string
	for _, req := range Requirements(cfg) {
		if req.Conflict {
			bad = append(bad, req.Name+" ("+string(ConflictingGrants)+")")
			continue
		}
		data, rev, err := r.Read(stack, req.Name, req.Grant)
		clear(data)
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
	if len(bad) > 0 {
		return config.SecretFiles{}, &UnavailableError{bad}
	}
	for name, svc := range cfg.Services {
		for _, g := range svc.Secrets {
			path, err := r.Path(stack, g.Name)
			if err != nil {
				return config.SecretFiles{}, err
			}
			files.Mounts[name] = append(files.Mounts[name], config.ResolvedSecret{
				Name: g.Name, Source: config.SecretFileTarget, Revision: revisions[g.Name], Target: g.Target,
				UID: g.UID, GID: g.GID, Mode: g.Mode,
				HostPath: path, HostUID: g.UID, HostGID: g.GID, HostMode: g.Mode,
			})
		}
	}
	return files, nil
}
