package config

// SecretFileTarget is the hash target of secrets delivered from target files.
const SecretFileTarget = "file"

// SecretFiles are the validated secret files of one stack.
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

// Any reports whether any service or job mounts a file.
func (f *SecretFiles) Any() bool { return f != nil && len(f.Mounts)+len(f.JobMounts) > 0 }

// ForJob is f as the files of one workload, so that engine code finds a job's
// files as it does a service's.
func (f *SecretFiles) ForJob(job string) *SecretFiles {
	if f == nil {
		return nil
	}
	out := &SecretFiles{Dir: f.Dir, Unread: f.Unread}
	if mounts := f.JobMounts[job]; len(mounts) > 0 {
		out.Mounts = map[string][]ResolvedSecret{job: mounts}
	}
	return out
}

// RejectUnresolvedSecretDelivery is RejectUncheckedSecretDelivery for paths
// that can mount resolved secret files.
func RejectUnresolvedSecretDelivery(cfg *DillConfig) error {
	if cfg != nil && cfg.Files != nil {
		return nil
	}
	return RejectUncheckedSecretDelivery(cfg)
}
