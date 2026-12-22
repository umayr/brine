package orchestrator

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
)

type platformKey struct{}

// WithPlatform returns a context that makes image pulls and lookups use the
// platform ("linux/arm64"). The empty platform leaves them at the engine default.
func WithPlatform(ctx context.Context, platform string) context.Context {
	if platform == "" {
		return ctx
	}
	return context.WithValue(ctx, platformKey{}, platform)
}

// PlatformFrom returns the platform set by WithPlatform, or "".
func PlatformFrom(ctx context.Context) string {
	p, _ := ctx.Value(platformKey{}).(string)
	return p
}

// tmpfsOptions returns the normalized options of a tmpfs mount.
func tmpfsOptions(v config.VolumeMount) config.TmpfsOptions {
	if v.Tmpfs != nil {
		return *v.Tmpfs
	}
	return config.TmpfsOptions{NoExec: true, NoSuid: true, NoDev: true}
}

// platformMatches reports whether an image of the given OS, architecture and
// variant satisfies the context's platform. Podman does not report an image
// variant, so it passes checkVariant = false.
func platformMatches(ctx context.Context, os, arch, variant string, checkVariant bool) bool {
	want := PlatformFrom(ctx)
	if want == "" {
		return true
	}
	wantOS, wantArch, wantVariant := config.SplitPlatform(want)
	if wantOS != os || wantArch != arch {
		return false
	}
	return !checkVariant || wantArch != "arm" || wantVariant == variant
}

// livePlatform renders an inspected image platform for drift comparison. The
// variant is dropped where the schema has none (arm64 "v8") or the engine
// does not report it.
func livePlatform(os, arch, variant string, hasVariant bool) string {
	if os == "" || arch == "" {
		return ""
	}
	if arch == "arm" && hasVariant && variant != "" {
		return os + "/" + arch + "/" + variant
	}
	return os + "/" + arch
}

// groupEntries returns the supplementary groups in declaration order.
func groupEntries(svc *config.Service) []string {
	var out []string
	for _, g := range svc.GroupAdd {
		out = append(out, string(g))
	}
	return out
}

// NoNewPrivilegesOption is the engine security option behind noNewPrivileges.
const NoNewPrivilegesOption = "no-new-privileges"

// securityOptions returns the security options Dill sets.
func securityOptions(svc *config.Service) []string {
	if svc.NoNewPrivileges {
		return []string{NoNewPrivilegesOption}
	}
	return nil
}

// parseNoNewPrivileges reports whether inspected security options enable
// no-new-privileges. Engines echo the option as given: "no-new-privileges",
// "no-new-privileges=true" or "no-new-privileges:true".
func parseNoNewPrivileges(opts []string) bool {
	for _, o := range opts {
		name, value, found := strings.Cut(o, "=")
		if !found {
			name, value, found = strings.Cut(o, ":")
		}
		if name != NoNewPrivilegesOption {
			continue
		}
		return !found || value == "true"
	}
	return false
}

// normalizeCaps strips the CAP_ prefix some engines report and sorts the names.
func normalizeCaps(in []string) []string {
	var out []string
	for _, c := range in {
		out = append(out, strings.TrimPrefix(strings.ToUpper(c), "CAP_"))
	}
	sort.Strings(out)
	return out
}

func extraHostEntries(svc *config.Service) []string {
	var out []string
	for _, h := range svc.NormalizedExtraHosts() {
		out = append(out, h.Entry())
	}
	return out
}

func sortedTmpfs(in []LiveTmpfs) []LiveTmpfs {
	sort.Slice(in, func(i, j int) bool { return in[i].Target < in[j].Target })
	return in
}

// parseDockerTmpfs converts an inspected HostConfig.Tmpfs map. Docker reports
// the option string it was given and mounts a flag absent from it as noexec,
// nosuid and nodev.
func parseDockerTmpfs(m map[string]string) []LiveTmpfs {
	var out []LiveTmpfs
	for target, opts := range m {
		var list []string
		if opts != "" {
			list = strings.Split(opts, ",")
		}
		out = append(out, LiveTmpfs{Target: target, Options: config.ParseTmpfsOptions(list, true, true, true)})
	}
	return sortedTmpfs(out)
}

// propagationRejected turns an engine refusal of a non-default bind propagation
// into an explicit capability error. The engines reject shared and slave
// propagation when the host source is not on a shared mount (and rootless Podman
// may not support it at all); Dill never retries without it.
func propagationRejected(service string, volumes []config.VolumeMount, err error) error {
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "propagation") && !strings.Contains(msg, "shared") && !strings.Contains(msg, "slave") {
		return err
	}
	for _, v := range volumes {
		if p := v.EffectivePropagation(); p != "" && p != config.DefaultBindPropagation {
			return fmt.Errorf("service %s: the engine rejected bind propagation %q for %s (shared and slave propagation need the host source on a shared mount, and rootless Podman may not support it): %w", service, p, v.Target, err)
		}
	}
	return err
}
