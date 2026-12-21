package config

import (
	"errors"
	"path"
	"regexp"
	"strings"
)

// ErrSecretUnavailable deliberately does not disclose input or policy details.
var ErrSecretUnavailable = errors.New("Secret configuration or source unavailable.")

var secretIdentifier = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// ValidateSecretStackName validates a stack identifier without evaluating a
// recipe or acquiring any source availability.
func ValidateSecretStackName(name string) error {
	if !secretIdentifier.MatchString(name) {
		return ErrSecretUnavailable
	}
	return nil
}

// ValidateSecrets validates authoring without accessing policy or source files.
func ValidateSecrets(cfg *DillConfig) error {
	if cfg == nil {
		return ErrSecretUnavailable
	}
	declared := map[string]bool{}
	for _, req := range cfg.Secrets {
		if !secretIdentifier.MatchString(req.Name) || declared[req.Name] {
			return ErrSecretUnavailable
		}
		declared[req.Name] = true
	}
	for _, w := range cfg.StorageWorkloads() {
		svc := w.Workload
		if svc == nil {
			return ErrSecretUnavailable
		}
		names := map[string]bool{}
		targets := []string{}
		mounts, err := svc.NormalizedVolumes()
		if err != nil {
			return err
		}
		if len(svc.Secrets) > 0 && ValidateSecretStackName(cfg.Name) != nil {
			return ErrSecretUnavailable
		}
		for _, grant := range svc.Secrets {
			if !declared[grant.Name] || names[grant.Name] || !validSecretTarget(grant.Target) || grant.UID < 0 || grant.UID > 2147483647 || grant.GID < 0 || grant.GID > 2147483647 || (grant.Mode != 256 && grant.Mode != 288) {
				return ErrSecretUnavailable
			}
			names[grant.Name] = true
			for _, t := range targets {
				if pathsOverlap(t, grant.Target) {
					return ErrSecretUnavailable
				}
			}
			for _, m := range mounts {
				if pathsOverlap(path.Clean(m.Target), grant.Target) {
					return ErrSecretUnavailable
				}
			}
			targets = append(targets, grant.Target)
		}
	}
	return nil
}
func validSecretTarget(s string) bool {
	return strings.HasPrefix(s, "/run/secrets/") && path.Clean(s) == s && !strings.ContainsRune(s, '\x00')
}
func pathsOverlap(a, b string) bool {
	return a == b || a == "/" || b == "/" || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// HasSecretDeclarations identifies declared requirements and the grants of
// services and jobs.
func HasSecretDeclarations(cfg *DillConfig) bool {
	if cfg == nil {
		return false
	}
	if len(cfg.Secrets) > 0 {
		return true
	}
	for _, w := range cfg.StorageWorkloads() {
		if w.Workload != nil && len(w.Workload.Secrets) > 0 {
			return true
		}
	}
	return false
}

// RejectUncheckedSecretDelivery prevents unchecked entrypoints from silently
// ignoring declarations or grants. Checked delivery must consume evidence.
func RejectUncheckedSecretDelivery(cfg *DillConfig) error {
	if cfg == nil || HasSecretDeclarations(cfg) {
		return ErrSecretUnavailable
	}
	for _, w := range cfg.StorageWorkloads() {
		if w.Workload == nil {
			return ErrSecretUnavailable
		}
	}
	return nil
}

// ResolvedSecret is authorized metadata. Path must not be rendered in plans or labels.
type ResolvedSecret struct {
	Name, Source, Revision, Target string
	UID, GID, Mode                 int64
	HostPath                       string
	HostUID, HostGID, HostMode     int64
}
