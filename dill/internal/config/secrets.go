package config

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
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
		if !secretIdentifier.MatchString(req.Name) {
			return fmt.Errorf("secret %q: a name is lower-case letters, digits and hyphens, starting with a letter, at most 63", req.Name)
		}
		if declared[req.Name] {
			return fmt.Errorf("secret %q is declared twice", req.Name)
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
			return errors.New("a recipe with secrets must name its stack, in lower-case letters, digits and hyphens, starting with a letter, at most 63")
		}
		for _, grant := range svc.Secrets {
			refuse := func(why string, args ...any) error {
				kind := "service"
				if w.Job {
					kind = "job"
				}
				return fmt.Errorf("%s %q: secret %q %s", kind, w.Name, grant.Name, fmt.Sprintf(why, args...))
			}
			switch {
			case !declared[grant.Name]:
				return refuse("is not declared in the recipe's secrets")
			case names[grant.Name]:
				return refuse("is listed twice")
			case !validSecretTarget(grant.Target):
				return refuse("needs a target below /run/secrets/, not %q", grant.Target)
			case grant.UID < 0 || grant.UID > 2147483647 || grant.GID < 0 || grant.GID > 2147483647:
				return refuse("has a uid or gid out of range")
			case grant.Mode != 256 && grant.Mode != 288:
				return refuse("needs mode 256 (0400) or 288 (0440), not %d", grant.Mode)
			}
			names[grant.Name] = true
			for _, t := range targets {
				if pathsOverlap(t, grant.Target) {
					return refuse("and another secret overlap at %s", grant.Target)
				}
			}
			for _, m := range mounts {
				if pathsOverlap(path.Clean(m.Target), grant.Target) {
					return refuse("and another mount overlap at %s", grant.Target)
				}
				if grant.Variable != "" && pathsOverlap(path.Clean(m.Target), VariableHelperTarget) {
					return refuse("has a variable, whose helper and another mount overlap at %s", VariableHelperTarget)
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

// VariableHelperTarget is where a container with secret variables has the
// program that sets them and starts its command.
const VariableHelperTarget = "/run/dill-env"

// HasSecretVariables reports whether any grant names an environment variable.
func HasSecretVariables(grants []SecretGrant) bool {
	return slices.ContainsFunc(grants, func(g SecretGrant) bool { return g.Variable != "" })
}

// ResolvedSecret is authorized metadata. Path must not be rendered in plans or labels.
type ResolvedSecret struct {
	Name, Source, Revision, Target string
	UID, GID, Mode                 int64
	Variable                       string
	HostPath                       string
	HostUID, HostGID, HostMode     int64
}
