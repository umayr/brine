package config

import (
	"context"
	"path/filepath"
	"strings"
)

// SecretFileTarget is the hash target of secrets delivered from target files.
const SecretFileTarget = "file"

// SecretFiles are the validated secret files of one stack. An entry point that
// accepts file secrets puts them on its context before touching an engine;
// every other path keeps rejecting configurations that declare secrets.
type SecretFiles struct {
	Dir    string                      // <root>/<stack>
	Mounts map[string][]ResolvedSecret // by service
	// JobMounts is by job. A job and a service may share a name, and a secret
	// granted to both is one file.
	JobMounts map[string][]ResolvedSecret
	// Unread marks mounts that only name the granted files, for operations that
	// create and start nothing. No service can be started from them.
	Unread bool
}

type secretFilesKey struct{}

// WithSecretFiles authorizes delivery of exactly these files.
func WithSecretFiles(ctx context.Context, files SecretFiles) context.Context {
	return context.WithValue(ctx, secretFilesKey{}, files)
}

// Any reports whether any service or job mounts a file.
func (f SecretFiles) Any() bool { return len(f.Mounts)+len(f.JobMounts) > 0 }

// ForJob is f as the files of one workload, so that engine code finds a job's
// files as it does a service's.
func (f SecretFiles) ForJob(job string) SecretFiles {
	out := SecretFiles{Dir: f.Dir, Unread: f.Unread}
	if mounts := f.JobMounts[job]; len(mounts) > 0 {
		out.Mounts = map[string][]ResolvedSecret{job: mounts}
	}
	return out
}

// SecretFilesFrom returns the files resolved for this invocation.
func SecretFilesFrom(ctx context.Context) (SecretFiles, bool) {
	files, ok := ctx.Value(secretFilesKey{}).(SecretFiles)
	return files, ok
}

// RejectUnresolvedSecretDelivery is RejectUncheckedSecretDelivery for paths
// that can mount resolved secret files.
func RejectUnresolvedSecretDelivery(ctx context.Context, cfg *DillConfig) error {
	if _, ok := SecretFilesFrom(ctx); ok && cfg != nil {
		return nil
	}
	return RejectUncheckedSecretDelivery(cfg)
}

// Owns reports whether a live mount is a read-only secret file of this stack,
// whether or not the current configuration still grants it.
func (f SecretFiles) Owns(mount VolumeMount) bool {
	return f.Dir != "" && mount.Type == "bind" && mount.ReadOnly && filepath.Dir(mount.Source) == f.Dir && strings.HasPrefix(mount.Target, "/run/secrets/")
}
