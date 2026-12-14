package orchestrator

import (
	"context"
	"sort"
	"strings"

	"github.com/umayr/dill/internal/config"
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
