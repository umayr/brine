package config

import (
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// PortBinding is the normalized form of a Pkl Port object.
// All fields are strings to match container engine APIs.
type PortBinding struct {
	HostIP    string // "" means 0.0.0.0
	Published string // "" means no host port (container-only)
	Target    string
	Protocol  string // "tcp", "udp", or "sctp"
}

// VolumeMount is the normalized form of a Pkl VolumeMount, BindMount or TmpfsMount object.
type VolumeMount struct {
	Declaration *VolumeDeclaration `json:"-"`
	Type        string             // "volume", "bind", "tmpfs"
	Source      string             // logical source; for volumes, use EngineName for the engine-facing name
	Target      string
	ReadOnly    bool
	// Propagation is the declared bind propagation; empty is the engine default.
	Propagation string `json:",omitempty"`
	// Relabel is the SELinux label a bind source gets: "shared", "private" or none.
	Relabel  string `json:",omitempty"`
	External bool   // existing volume: never created, labelled, or removed
	Name     string // explicit engine volume name
	// Tmpfs holds the normalized options of a tmpfs mount; nil for other types.
	Tmpfs *TmpfsOptions `json:"-"`
	// Expect is the marker the storage must hold before a container is created
	// on it. It is not part of the container, so no hash or diff covers it.
	Expect *StorageMarker `json:"-"`
	// Owner is who a bind source Dill creates belongs to. It is not part of the
	// container either.
	Owner *FolderOwner `json:"-"`
}

// NormalizePorts converts the raw Port objects into concrete PortBinding values.
// The same host port given twice in the same words is one: Docker would refuse
// the second, once the container before it has been stopped.
func NormalizePorts(raw []json.RawMessage) ([]PortBinding, error) {
	out := make([]PortBinding, 0, len(raw))
	for _, r := range raw {
		pb, err := normalizePort(r)
		if err != nil {
			return nil, fmt.Errorf("ports: %w", err)
		}
		if pb.Published != "" && pb.Published != "0" && slices.Contains(out, pb) {
			continue
		}
		out = append(out, pb)
	}
	return out, nil
}

// NormalizeVolumes converts the raw mount objects (VolumeMount, BindMount or
// TmpfsMount) into concrete VolumeMount values and requires distinct targets.
// baseDir is the directory of the config file; relative bind-mount sources are
// resolved against it so that engines always receive absolute host paths.
func NormalizeVolumes(raw []json.RawMessage, baseDir string) ([]VolumeMount, error) {
	out := make([]VolumeMount, 0, len(raw))
	targets := map[string]bool{}
	for _, r := range raw {
		vm, err := normalizeVolume(r, baseDir)
		if err != nil {
			// A mount that cannot be read is still named by the path it is at.
			var at struct{ Target string }
			if json.Unmarshal(r, &at) != nil || at.Target == "" {
				return nil, fmt.Errorf("mounts: %w", err)
			}
			return nil, fmt.Errorf("mount %q: %w", at.Target, err)
		}
		if targets[vm.Target] {
			return nil, fmt.Errorf("two mounts at %q", vm.Target)
		}
		targets[vm.Target] = true
		out = append(out, vm)
	}
	return out, nil
}

// HealthCheckEnabled reports whether an engine health test runs a probe.
func HealthCheckEnabled(test []string) bool {
	return len(test) >= 2 && test[0] != "NONE"
}

// HasHealthCheck reports whether the service declares a health check that runs
// a probe. A declared NoTest is the same as no check: there is no health status
// to wait for.
func (s *Service) HasHealthCheck() bool {
	if s.HealthCheck == nil {
		return false
	}
	test, err := NormalizeHealthCheckTest(s.HealthCheck.Test)
	return err == nil && HealthCheckEnabled(test)
}

// NormalizeHealthCheckTest validates the engine list form of a health test:
// ["NONE"], ["CMD", executable, args...] or ["CMD-SHELL", script].
func NormalizeHealthCheckTest(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var arr []string
	if err := decodeStrictAt(raw, &arr, "healthcheck.test"); err != nil {
		return nil, fmt.Errorf("healthcheck test must be a list of strings: %w", err)
	}
	switch {
	case len(arr) == 1 && arr[0] == "NONE":
	case len(arr) >= 2 && arr[0] == "CMD" && arr[1] != "":
	case len(arr) == 2 && arr[0] == "CMD-SHELL" && strings.TrimSpace(arr[1]) != "":
	default:
		return nil, fmt.Errorf(`healthcheck test must be ["NONE"], ["CMD", executable, ...] or ["CMD-SHELL", script]`)
	}
	return arr, nil
}

// pklDuration is the JSON representation Pkl uses for Duration values.
type pklDuration struct {
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
}

// ParsePklDuration converts a Pkl-serialised Duration ({"value": 30, "unit": "s"})
// into a Go time.Duration. Returns 0 for a nil pointer.
func ParsePklDuration(raw *json.RawMessage) (time.Duration, error) {
	if raw == nil {
		return 0, nil
	}
	var d pklDuration
	if err := requireJSONFields(*raw, "value", "unit"); err != nil {
		return 0, fmt.Errorf("parsing pkl duration: %w", err)
	}
	if err := decodeStrict(*raw, &d); err != nil {
		return 0, fmt.Errorf("parsing pkl duration: %w", err)
	}
	var unit time.Duration
	switch d.Unit {
	case "ns":
		unit = time.Nanosecond
	case "us":
		unit = time.Microsecond
	case "ms":
		unit = time.Millisecond
	case "s":
		unit = time.Second
	case "min":
		unit = time.Minute
	case "h":
		unit = time.Hour
	case "d":
		unit = 24 * time.Hour
	default:
		return 0, fmt.Errorf("unknown pkl duration unit %q", d.Unit)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(*raw, &fields); err != nil {
		return 0, fmt.Errorf("parsing pkl duration: %w", err)
	}
	value, ok := new(big.Rat).SetString(string(fields["value"]))
	if !ok {
		return 0, fmt.Errorf("invalid duration value")
	}
	value.Mul(value, new(big.Rat).SetInt64(int64(unit)))
	if value.Sign() < 0 || value.Cmp(new(big.Rat).SetInt64(1<<63-1)) > 0 {
		return 0, fmt.Errorf("duration must be non-negative and fit in int64 nanoseconds")
	}
	return time.Duration(new(big.Int).Quo(value.Num(), value.Denom()).Int64()), nil
}

func normalizePort(raw json.RawMessage) (PortBinding, error) {
	var p Port
	if err := requireJSONFields(raw, "target"); err != nil {
		return PortBinding{}, fmt.Errorf("invalid Port object: %w", err)
	}
	if err := decodeStrict(raw, &p); err != nil {
		return PortBinding{}, fmt.Errorf("invalid Port object: %w", err)
	}
	pb := PortBinding{
		Target:   strconv.Itoa(p.Target),
		Protocol: p.Protocol,
	}
	if pb.Protocol == "" {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields) // already decoded as an object above
		if _, present := fields["protocol"]; present {
			return PortBinding{}, fmt.Errorf("invalid protocol %q", pb.Protocol)
		}
		pb.Protocol = "tcp"
	}
	if pb.Protocol != "tcp" && pb.Protocol != "udp" && pb.Protocol != "sctp" {
		return PortBinding{}, fmt.Errorf("invalid protocol %q", pb.Protocol)
	}
	if err := validatePort(pb.Target, "target"); err != nil {
		return PortBinding{}, err
	}
	if p.Published != nil {
		pb.Published = strconv.Itoa(*p.Published)
		if err := validatePort(pb.Published, "published"); err != nil {
			return PortBinding{}, err
		}
	}
	if p.HostIP != nil {
		if p.Published == nil {
			return PortBinding{}, fmt.Errorf("hostIp requires published")
		}
		pb.HostIP = *p.HostIP
		if net.ParseIP(pb.HostIP) == nil {
			return PortBinding{}, fmt.Errorf("invalid host IP %q", pb.HostIP)
		}
	}
	return pb, nil
}

func validatePort(raw, field string) error {
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fmt.Errorf("invalid %s port %q", field, raw)
	}
	minPort := 0 // A published port of zero requests a dynamic host port.
	if field == "target" {
		minPort = 1
	}
	if n < minPort || n > 65535 {
		return fmt.Errorf("invalid %s port %q: must be between %d and 65535", field, raw, minPort)
	}
	return nil
}

func normalizeVolume(raw json.RawMessage, baseDir string) (VolumeMount, error) {
	var m Mount
	if err := requireJSONFields(raw, "type", "target"); err != nil {
		return VolumeMount{}, fmt.Errorf("invalid mount object: %w", err)
	}
	if err := decodeStrict(raw, &m); err != nil {
		return VolumeMount{}, fmt.Errorf("invalid mount object: %w", err)
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields) // already decoded as an object above
	forbid := func(names ...string) error {
		for _, n := range names {
			if v, present := fields[n]; present && string(v) != "null" {
				return fmt.Errorf("%s mounts do not support %q", m.Type, n)
			}
		}
		return nil
	}
	if err := validateMountTarget(m.Target); err != nil {
		return VolumeMount{}, err
	}
	vm := VolumeMount{Type: m.Type, Target: m.Target, ReadOnly: m.ReadOnly}
	switch m.Type {
	case "volume":
		if err := forbid("source", "size", "mode", "noexec", "nosuid", "nodev", "propagation", "relabel", "expect", "owner"); err != nil {
			return VolumeMount{}, err
		}
		if m.Volume == nil || len(*m.Volume) > 255 || !resourceName.MatchString(*m.Volume) {
			return VolumeMount{}, fmt.Errorf("volume mount requires a valid volume name")
		}
		vm.Source = *m.Volume
	case "bind":
		if err := forbid("volume", "size", "mode", "noexec", "nosuid", "nodev"); err != nil {
			return VolumeMount{}, err
		}
		if m.Propagation != "" {
			if !slices.Contains(BindPropagations, m.Propagation) {
				return VolumeMount{}, fmt.Errorf("bind propagation must be one of %s", strings.Join(BindPropagations, ", "))
			}
			vm.Propagation = m.Propagation
		}
		if m.Source == nil {
			return VolumeMount{}, fmt.Errorf("bind mount requires a source")
		}
		if err := validateBindSource(*m.Source); err != nil {
			return VolumeMount{}, err
		}
		if err := expectBind(m); err != nil {
			return VolumeMount{}, err
		}
		if o := m.Owner; o != nil {
			if filepath.IsAbs(*m.Source) {
				return VolumeMount{}, fmt.Errorf("owner needs a relative source: Dill creates no other")
			}
			if o.UID < 0 || o.GID < 0 || o.UID > 1<<31-1 || o.GID > 1<<31-1 {
				return VolumeMount{}, fmt.Errorf("owner uid and gid must be from 0 to 2147483647")
			}
		}
		vm.Source, vm.Expect, vm.Owner = resolveBindSource(*m.Source, baseDir), m.Expect, m.Owner
		if m.Relabel != "" {
			if m.Relabel != "shared" && m.Relabel != "private" {
				return VolumeMount{}, fmt.Errorf("relabel must be shared or private")
			}
			if SystemFolder(vm.Source) {
				return VolumeMount{}, fmt.Errorf("relabel is refused for %s: it belongs to the system, and a new label on it can stop the host from working", vm.Source)
			}
			// Docker relabels only what it is given as source:target.
			if strings.Contains(vm.Source+vm.Target, ":") {
				return VolumeMount{}, fmt.Errorf("relabel does not support a path with a colon")
			}
			vm.Relabel = m.Relabel
		}
	case "tmpfs":
		if err := forbid("volume", "source", "readOnly", "propagation", "relabel", "expect", "owner"); err != nil {
			return VolumeMount{}, err
		}
		opts := TmpfsOptions{NoExec: true, NoSuid: true, NoDev: true}
		if m.Size != nil {
			if *m.Size <= 0 {
				return VolumeMount{}, fmt.Errorf("tmpfs size must be positive")
			}
			opts.Size = *m.Size
		}
		if m.Mode != nil {
			if *m.Mode < 0 || *m.Mode > 0o7777 {
				return VolumeMount{}, fmt.Errorf("tmpfs mode must be between 0 and 0o7777")
			}
			mode := *m.Mode
			opts.Mode = &mode
		}
		for _, f := range []struct {
			src *bool
			dst *bool
		}{{m.Noexec, &opts.NoExec}, {m.Nosuid, &opts.NoSuid}, {m.Nodev, &opts.NoDev}} {
			if f.src != nil {
				*f.dst = *f.src
			}
		}
		vm.Tmpfs = &opts
	default:
		return VolumeMount{}, fmt.Errorf("invalid mount type %q", m.Type)
	}
	return vm, nil
}

// BindPropagations lists the bind propagation modes, mirroring the Pkl BindPropagation type.
var BindPropagations = []string{"private", "rprivate", "shared", "rshared", "slave", "rslave"}

// SystemFolder is whether a path of the host is the system's own: the folders
// named here, a user's home, and all in those that hold nothing else.
func SystemFolder(p string) bool {
	if slices.Contains([]string{"/", "/home", "/media", "/mnt", "/opt", "/root", "/srv", "/tmp", "/var", "/var/cache", "/var/home", "/var/lib", "/var/log", "/var/tmp"}, p) ||
		path.Dir(p) == "/home" || path.Dir(p) == "/var/home" {
		return true
	}
	return slices.ContainsFunc([]string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib64", "/proc", "/run", "/sbin", "/sys", "/usr",
		"/var/lib/containers", "/var/lib/docker", "/var/run"}, func(dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") })
}

// RelabelOption is Relabel as engines and Compose write it.
func (v VolumeMount) RelabelOption() string {
	return map[string]string{"shared": "z", "private": "Z"}[v.Relabel]
}

// RelabelOf is the relabelling among an engine's options of a mount.
func RelabelOf(options string) string {
	for _, o := range strings.Split(options, ",") {
		switch o {
		case "z":
			return "shared"
		case "Z":
			return "private"
		}
	}
	return ""
}

// DefaultBindPropagation is what both engines apply to a bind mount that does not set one.
const DefaultBindPropagation = "rprivate"

// EffectivePropagation returns the propagation a bind mount runs with, naming
// the engine default when none is declared. Other mount types have none.
func (v VolumeMount) EffectivePropagation() string {
	if v.Type != "bind" {
		return ""
	}
	if v.Propagation == "" {
		return DefaultBindPropagation
	}
	return v.Propagation
}

var resourceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// validateAbsolutePath mirrors the Pkl AbsolutePath type alias.
func validateAbsolutePath(p string) error {
	if !strings.HasPrefix(p, "/") || (p != "/" && strings.HasSuffix(p, "/")) || strings.Contains(p, "//") {
		return fmt.Errorf("%q must be an absolute normalized path", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("%q must be an absolute normalized path", p)
		}
	}
	return nil
}

// validateMountTarget mirrors the Pkl MountTarget type alias.
func validateMountTarget(p string) error {
	if err := validateAbsolutePath(p); err != nil || p == "/" {
		return fmt.Errorf("mount target %q must be an absolute container path other than /", p)
	}
	return nil
}

// validateBindSource mirrors AbsolutePath | RelativePath.
func validateBindSource(p string) error {
	if strings.HasPrefix(p, "/") {
		return validateAbsolutePath(p)
	}
	if (strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../")) && !strings.HasSuffix(p, "/") && !strings.Contains(p, "//") {
		return nil
	}
	return fmt.Errorf("bind source %q must be an absolute path or start with ./ or ../", p)
}

// EngineName resolves the volume name used by the container engine.
// Non-volume mounts return their host path. Anonymous volumes return "".
func (v VolumeMount) EngineName(stackName string) string {
	if v.Type != "volume" {
		return v.Source
	}
	if v.Name != "" {
		return v.Name
	}
	if v.External {
		return v.Source
	}
	if v.Source == "" {
		return ""
	}
	return stackName + "_" + v.Source
}

// ResolveVolumes returns copies with Source set to the engine-facing name.
// This is the form used for hashing, planning, and mounting.
func ResolveVolumes(vols []VolumeMount, stackName string) []VolumeMount {
	out := make([]VolumeMount, len(vols))
	copy(out, vols)
	for i := range out {
		out[i].Source = out[i].EngineName(stackName)
		out[i].Name = ""
		out[i].External = false
	}
	return out
}

// resolveBindSource converts a potentially relative bind-mount host path to an
// absolute path anchored at baseDir (the config file's directory).
func resolveBindSource(source, baseDir string) string {
	if filepath.IsAbs(source) {
		return source
	}
	return filepath.Join(baseDir, source)
}
