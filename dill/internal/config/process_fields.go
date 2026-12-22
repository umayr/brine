package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// GroupID is a supplementary group: a numeric ID (canonical decimal text) or a
// group name. Names start with a letter or "_", so the two never collide.
type GroupID string

var groupNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*\$?$`)

// ValidGroupName mirrors the Pkl GroupName type alias.
func ValidGroupName(s string) bool { return len(s) <= 32 && groupNameRE.MatchString(s) }

func (g GroupID) numeric() bool { return g != "" && strings.TrimLeft(string(g), "0123456789") == "" }

// UnmarshalJSON accepts an unsigned 32-bit integer or a group name.
func (g *GroupID) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return errors.New("group must be a numeric ID or a group name")
		}
		if !ValidGroupName(s) {
			return errors.New("group name is not valid")
		}
		*g = GroupID(s)
		return nil
	}
	n, err := strconv.ParseUint(string(data), 10, 32)
	if err != nil {
		return errors.New("group must be a numeric ID between 0 and 4294967295 or a group name")
	}
	*g = GroupID(strconv.FormatUint(n, 10))
	return nil
}

// MarshalJSON writes numeric IDs as numbers, like the Pkl schema.
func (g GroupID) MarshalJSON() ([]byte, error) {
	if g.numeric() {
		return []byte(g), nil
	}
	return json.Marshal(string(g))
}

// Platforms mirrors the Pkl Platform type alias.
var Platforms = []string{"linux/amd64", "linux/arm64", "linux/arm/v7", "linux/arm/v6", "linux/386", "linux/ppc64le", "linux/s390x", "linux/riscv64"}

// SplitPlatform returns the OS, architecture and variant of a Platform value.
func SplitPlatform(p string) (os, arch, variant string) {
	parts := strings.Split(p, "/")
	os, arch = parts[0], parts[1]
	if len(parts) == 3 {
		variant = parts[2]
	}
	return
}

// ExtraHost mirrors the Pkl ExtraHost class.
type ExtraHost struct {
	Hostname string `json:"hostname"`
	Address  string `json:"address"`
}

// HostGateway is the ExtraHost address that maps to the host's gateway.
const HostGateway = "host-gateway"

var hostnameRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

// ValidHostname mirrors the Pkl Hostname type alias.
func ValidHostname(s string) bool { return len(s) <= 253 && hostnameRE.MatchString(s) }

// CanonicalIPAddress mirrors the Pkl IpAddress type alias: dotted-decimal IPv4
// or IPv6 text without a zone. It returns the canonical spelling.
func CanonicalIPAddress(s string) (string, bool) {
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return "", false
	}
	if a.Is4() {
		return a.String(), true
	}
	if !strings.Contains(s, ":") {
		return "", false
	}
	return a.String(), true
}

// Normalized lower-cases the host name and writes the address canonically.
func (h ExtraHost) Normalized() ExtraHost {
	h.Hostname = strings.ToLower(h.Hostname)
	if ip, ok := CanonicalIPAddress(h.Address); ok {
		h.Address = ip
	}
	return h
}

// Entry is the engine's "host:address" form. IPv6 addresses are not bracketed.
func (h ExtraHost) Entry() string { h = h.Normalized(); return h.Hostname + ":" + h.Address }

// ParseExtraHostEntry parses an engine "host:address" entry, as reported by inspect.
func ParseExtraHostEntry(s string) (ExtraHost, bool) {
	host, addr, ok := strings.Cut(s, ":")
	if !ok || host == "" || addr == "" {
		return ExtraHost{}, false
	}
	return ExtraHost{Hostname: host, Address: addr}.Normalized(), true
}

// Logging mirrors the Pkl Logging union: one of JsonFileLogging, LocalLogging,
// JournaldLogging or NoLogging, discriminated by Driver.
type Logging struct {
	Driver   string `json:"driver"`
	MaxSize  *int64 `json:"maxSize"` // bytes
	MaxFile  *int   `json:"maxFile"`
	Compress *bool  `json:"compress"`
}

// LoggingDrivers mirrors the Pkl Logging classes.
var LoggingDrivers = []string{"json-file", "local", "journald", "none"}

// RotatesLogs reports whether the driver accepts maxSize, maxFile and compress.
func (l Logging) RotatesLogs() bool { return l.Driver == "json-file" || l.Driver == "local" }

// Normalized drops options equal to the engine default: compress = false is the same as unset.
func (l Logging) Normalized() Logging {
	if l.Compress != nil && !*l.Compress {
		l.Compress = nil
	}
	return l
}

// Options renders the engine log options. max-size is a byte count.
func (l Logging) Options() map[string]string {
	l = l.Normalized()
	out := map[string]string{}
	if l.MaxSize != nil {
		out["max-size"] = strconv.FormatInt(*l.MaxSize, 10)
	}
	if l.MaxFile != nil {
		out["max-file"] = strconv.Itoa(*l.MaxFile)
	}
	if l.Compress != nil {
		out["compress"] = strconv.FormatBool(*l.Compress)
	}
	return out
}

// TmpfsOptions are the normalized tmpfs mount settings.
type TmpfsOptions struct {
	Size   int64 `json:",omitempty"` // bytes; 0 means the engine default
	Mode   *int  `json:",omitempty"` // nil means the engine default
	NoExec bool
	NoSuid bool
	NoDev  bool
}

// IsDefault reports whether the options equal the schema defaults.
func (o TmpfsOptions) IsDefault() bool {
	return o.Size == 0 && o.Mode == nil && o.NoExec && o.NoSuid && o.NoDev
}

// EngineOptions renders the mount options both engines accept. The exec, suid
// and dev flags are always explicit so the engines' differing defaults never apply.
func (o TmpfsOptions) EngineOptions() []string {
	var out []string
	flag := func(set bool, on, off string) {
		if set {
			out = append(out, on)
		} else {
			out = append(out, off)
		}
	}
	flag(o.NoExec, "noexec", "exec")
	flag(o.NoSuid, "nosuid", "suid")
	flag(o.NoDev, "nodev", "dev")
	if o.Size > 0 {
		out = append(out, "size="+strconv.FormatInt(o.Size, 10))
	}
	if o.Mode != nil {
		out = append(out, "mode="+strconv.FormatInt(int64(*o.Mode), 8))
	}
	return out
}

// ParseTmpfsOptions reads engine mount options such as "rw,noexec,size=64m,mode=1777".
// defaultNoExec, defaultNoSuid and defaultNoDev apply when the option string names neither
// form of a flag, which differs between engines.
func ParseTmpfsOptions(options []string, defaultNoExec, defaultNoSuid, defaultNoDev bool) TmpfsOptions {
	o := TmpfsOptions{NoExec: defaultNoExec, NoSuid: defaultNoSuid, NoDev: defaultNoDev}
	for _, opt := range options {
		key, val, _ := strings.Cut(opt, "=")
		switch key {
		case "noexec":
			o.NoExec = true
		case "exec":
			o.NoExec = false
		case "nosuid":
			o.NoSuid = true
		case "suid":
			o.NoSuid = false
		case "nodev":
			o.NoDev = true
		case "dev":
			o.NoDev = false
		case "size":
			if n, ok := ParseTmpfsSize(val); ok {
				o.Size = n
			}
		case "mode":
			if n, err := strconv.ParseUint(val, 8, 32); err == nil {
				m := int(n)
				o.Mode = &m
			}
		}
	}
	return o
}

// ParseTmpfsSize parses a kernel tmpfs size: bytes, or a number with a k, m or g suffix (binary units).
func ParseTmpfsSize(s string) (int64, bool) {
	mult := int64(1)
	if n := len(s); n > 0 {
		switch s[n-1] {
		case 'k', 'K':
			mult, s = 1<<10, s[:n-1]
		case 'm', 'M':
			mult, s = 1<<20, s[:n-1]
		case 'g', 'G':
			mult, s = 1<<30, s[:n-1]
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v <= 0 || v > (1<<62)/mult {
		return 0, false
	}
	return v * mult, true
}

// NormalizedGroups returns the supplementary groups sorted, or nil.
func (s *Service) NormalizedGroups() []string {
	if len(s.GroupAdd) == 0 {
		return nil
	}
	out := make([]string, len(s.GroupAdd))
	for i, g := range s.GroupAdd {
		out[i] = string(g)
	}
	slices.Sort(out)
	return out
}

// NormalizedExtraHosts returns the extra hosts in declaration order, normalized.
func (s *Service) NormalizedExtraHosts() []ExtraHost {
	if len(s.ExtraHosts) == 0 {
		return nil
	}
	out := make([]ExtraHost, len(s.ExtraHosts))
	for i, h := range s.ExtraHosts {
		out[i] = h.Normalized()
	}
	return out
}

// maxHostnameLength is the Linux limit on a hostname (HOST_NAME_MAX).
const maxHostnameLength = 64

// NormalizedHostname returns the declared hostname in lower case, or "".
func (s *Service) NormalizedHostname() string { return strings.ToLower(s.Hostname) }

// validateHostname mirrors the Pkl constraints on hostname.
func validateHostname(svc *Service) error {
	if svc.Hostname == "" {
		return nil
	}
	if !ValidHostname(svc.Hostname) || len(svc.Hostname) > maxHostnameLength {
		return fmt.Errorf("hostname must be dot-separated RFC 1123 labels of at most %d characters", maxHostnameLength)
	}
	if svc.NetworkMode == "host" {
		return errors.New(`hostname cannot be combined with networkMode "host"`)
	}
	if svc.NetworkOwner != "" {
		return errors.New("hostname cannot be combined with networkOwner")
	}
	return nil
}

// CapDropAll is the capDrop entry that drops every capability.
const CapDropAll = "ALL"

// NormalizedCapDrop returns the dropped capabilities sorted, or nil.
func (s *Service) NormalizedCapDrop() []string {
	if len(s.CapDrop) == 0 {
		return nil
	}
	out := slices.Clone(s.CapDrop)
	slices.Sort(out)
	return out
}

// validateCapDrop mirrors the Pkl constraints on capDrop: known names or
// "ALL", distinct, and no capability both added and dropped.
func validateCapDrop(capAdd, capDrop []string) error {
	seen := map[string]bool{}
	for _, c := range capDrop {
		if c != CapDropAll && !slices.Contains(Capabilities, c) {
			return fmt.Errorf("capDrop %q is not a supported capability name", c)
		}
		if seen[c] {
			return fmt.Errorf("capDrop %q is duplicated", c)
		}
		seen[c] = true
	}
	for _, c := range capAdd {
		if seen[c] {
			return fmt.Errorf("capability %q is in both capAdd and capDrop", c)
		}
	}
	return nil
}

// HasProcessFields reports whether the service sets any of readOnlyRootFilesystem,
// groupAdd, platform, workingDir, extraHosts, logging, capDrop, noNewPrivileges,
// pidMode, hostname or one of the runtime fields.
func (s *Service) HasProcessFields() bool {
	return s.hasRuntimeFields() || s.Hostname != "" || len(s.CapDrop) > 0 || s.NoNewPrivileges || s.PidMode != "" || s.ReadOnlyRootFilesystem || len(s.GroupAdd) > 0 || s.Platform != "" || s.WorkingDir != "" || len(s.ExtraHosts) > 0 || s.Logging != nil
}

// validateProcessFields mirrors the Pkl constraints on the process fields for
// configurations that did not come through Pkl.
func validateProcessFields(svc *Service) error {
	if err := validateHostname(svc); err != nil {
		return err
	}
	seen := map[GroupID]bool{}
	for _, g := range svc.GroupAdd {
		if !g.numeric() && !ValidGroupName(string(g)) {
			return errors.New("groupAdd contains an invalid group")
		}
		if g.numeric() {
			if _, err := strconv.ParseUint(string(g), 10, 32); err != nil {
				return errors.New("groupAdd contains a group ID out of range")
			}
		}
		if seen[g] {
			return errors.New("groupAdd contains a duplicate group")
		}
		seen[g] = true
	}
	if svc.Platform != "" && !slices.Contains(Platforms, svc.Platform) {
		return fmt.Errorf("platform must be one of %s", strings.Join(Platforms, ", "))
	}
	if svc.WorkingDir != "" && !validAbsolutePath(svc.WorkingDir) {
		return errors.New("workingDir must be an absolute normalized path")
	}
	hosts := map[ExtraHost]bool{}
	for i, h := range svc.ExtraHosts {
		if !ValidHostname(h.Hostname) {
			return fmt.Errorf("extraHosts[%d]: hostname is not valid", i)
		}
		if h.Address != HostGateway {
			if _, ok := CanonicalIPAddress(h.Address); !ok {
				return fmt.Errorf("extraHosts[%d]: address must be an IPv4 or IPv6 address or %q", i, HostGateway)
			}
		}
		n := h.Normalized()
		if hosts[n] {
			return fmt.Errorf("extraHosts[%d]: duplicate entry", i)
		}
		hosts[n] = true
	}
	if l := svc.Logging; l != nil {
		if !slices.Contains(LoggingDrivers, l.Driver) {
			return fmt.Errorf("logging driver must be one of %s", strings.Join(LoggingDrivers, ", "))
		}
		if !l.RotatesLogs() && (l.MaxSize != nil || l.MaxFile != nil || l.Compress != nil) {
			return fmt.Errorf("logging driver %q does not take maxSize, maxFile or compress", l.Driver)
		}
		if l.MaxSize != nil && *l.MaxSize <= 0 {
			return errors.New("logging maxSize must be positive")
		}
		if l.MaxFile != nil && (*l.MaxFile < 1 || *l.MaxFile > 1000) {
			return errors.New("logging maxFile must be between 1 and 1000")
		}
		if l.MaxSize == nil && (l.MaxFile != nil || l.Compress != nil) {
			return errors.New("logging maxFile and compress require maxSize")
		}
	}
	return nil
}
