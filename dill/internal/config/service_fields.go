package config

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Capabilities mirrors the Pkl Capability type alias.
var Capabilities = []string{
	"AUDIT_CONTROL", "AUDIT_READ", "AUDIT_WRITE", "BLOCK_SUSPEND", "BPF", "CHECKPOINT_RESTORE",
	"CHOWN", "DAC_OVERRIDE", "DAC_READ_SEARCH", "FOWNER", "FSETID", "IPC_LOCK", "IPC_OWNER",
	"KILL", "LEASE", "LINUX_IMMUTABLE", "MAC_ADMIN", "MAC_OVERRIDE", "MKNOD", "NET_ADMIN",
	"NET_BIND_SERVICE", "NET_BROADCAST", "NET_RAW", "PERFMON", "SETFCAP", "SETGID", "SETPCAP",
	"SETUID", "SYS_ADMIN", "SYS_BOOT", "SYS_CHROOT", "SYS_MODULE", "SYS_NICE", "SYS_PACCT",
	"SYS_PTRACE", "SYS_RAWIO", "SYS_RESOURCE", "SYS_TIME", "SYS_TTY_CONFIG", "SYSLOG", "WAKE_ALARM",
}

// dangerousCapabilities need the same authorization as privileged = true.
var dangerousCapabilities = []string{
	"BPF", "DAC_READ_SEARCH", "MAC_ADMIN", "PERFMON", "SYS_ADMIN", "SYS_MODULE", "SYS_PTRACE", "SYS_RAWIO",
}

// IsDangerousCapability reports whether adding the capability requires privileged authorization.
func IsDangerousCapability(c string) bool { return slices.Contains(dangerousCapabilities, c) }

// DangerousCapability returns the first dangerous capability in caps, tolerating
// engine spellings such as "CAP_SYS_ADMIN" or lower case.
func DangerousCapability(caps []string) (string, bool) {
	for _, c := range caps {
		n := strings.TrimPrefix(strings.ToUpper(c), "CAP_")
		if IsDangerousCapability(n) {
			return n, true
		}
	}
	return "", false
}

// PrivilegeReason says why the service needs privileged authorization, or "" if it does not.
func (s *Service) PrivilegeReason() string {
	if s == nil {
		return ""
	}
	if s.Privileged {
		return "privileged = true"
	}
	if c, ok := DangerousCapability(s.CapAdd); ok {
		return "capAdd " + c
	}
	if s.PidMode == "host" {
		return "pidMode = \"host\""
	}
	return ""
}

// RequiresPrivilege reports whether deploying the service needs the same
// authorization as privileged = true: privileged itself, a dangerous
// capability or the host PID namespace.
func (s *Service) RequiresPrivilege() bool { return s.PrivilegeReason() != "" }

// Device mirrors the Pkl Device class.
type Device struct {
	HostPath      string `json:"hostPath"`
	ContainerPath string `json:"containerPath,omitempty"`
	Permissions   string `json:"permissions"`
}

// Normalized returns the device with defaults applied.
func (d Device) Normalized() Device {
	if d.ContainerPath == "" {
		d.ContainerPath = d.HostPath
	}
	if d.Permissions == "" {
		d.Permissions = "rwm"
	}
	return d
}

// String is the device as Docker's --device takes it.
func (d Device) String() string {
	d = d.Normalized()
	return d.HostPath + ":" + d.ContainerPath + ":" + d.Permissions
}

var devicePermissions = []string{"r", "w", "m", "rw", "rm", "wm", "rwm"}

// validAbsolutePath mirrors the Pkl AbsolutePath type alias.
func validAbsolutePath(p string) bool {
	if !strings.HasPrefix(p, "/") {
		return false
	}
	if p == "/" {
		return true
	}
	if strings.HasSuffix(p, "/") {
		return false
	}
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// ValidateDevice mirrors the Pkl Device constraints.
func ValidateDevice(d Device) error {
	if !validAbsolutePath(d.HostPath) || !strings.HasPrefix(d.HostPath, "/dev/") {
		return fmt.Errorf("device hostPath %q must be an absolute normalized path under /dev/", d.HostPath)
	}
	if d.ContainerPath != "" && !validAbsolutePath(d.ContainerPath) {
		return fmt.Errorf("device containerPath %q must be an absolute normalized path", d.ContainerPath)
	}
	if d.Permissions != "" && !slices.Contains(devicePermissions, d.Permissions) {
		return fmt.Errorf("device permissions %q must be one of r, w, m, rw, rm, wm, rwm", d.Permissions)
	}
	return nil
}

// Cpuset is a canonical engine cpuset string such as "0,2-5". It is decoded
// from a JSON list of CPU numbers and "first-last" range strings.
type Cpuset string

type cpuInterval struct{ first, last uint64 }

func parseCPUNumber(s string) (uint64, error) {
	if s == "" || strings.TrimLeft(s, "0123456789") != "" {
		return 0, fmt.Errorf("invalid CPU number %q", s)
	}
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("invalid CPU number %q", s)
	}
	return n, nil
}

func parseCpuRange(s string) (cpuInterval, error) {
	a, b, ok := strings.Cut(s, "-")
	if !ok {
		n, err := parseCPUNumber(s)
		return cpuInterval{n, n}, err
	}
	first, err := parseCPUNumber(a)
	if err != nil {
		return cpuInterval{}, err
	}
	last, err := parseCPUNumber(b)
	if err != nil {
		return cpuInterval{}, err
	}
	if last < first {
		return cpuInterval{}, fmt.Errorf("cpuset range %q ends before it starts", s)
	}
	return cpuInterval{first, last}, nil
}

func canonicalCpuset(items []cpuInterval) string {
	slices.SortFunc(items, func(a, b cpuInterval) int {
		return cmp.Or(cmp.Compare(a.first, b.first), cmp.Compare(a.last, b.last))
	})
	var merged []cpuInterval
	for _, it := range items {
		if n := len(merged); n > 0 && it.first <= merged[n-1].last+1 {
			merged[n-1].last = max(merged[n-1].last, it.last)
			continue
		}
		merged = append(merged, it)
	}
	parts := make([]string, len(merged))
	for i, m := range merged {
		if m.first == m.last {
			parts[i] = strconv.FormatUint(m.first, 10)
		} else {
			parts[i] = fmt.Sprintf("%d-%d", m.first, m.last)
		}
	}
	return strings.Join(parts, ",")
}

// CanonicalCpuset normalizes an engine-style cpuset string ("0-1,3", "2,0")
// to the sorted, merged form Dill uses. It rejects empty or malformed input.
func CanonicalCpuset(s string) (string, error) {
	if s == "" {
		return "", errors.New("cpuset must not be empty")
	}
	var items []cpuInterval
	for _, part := range strings.Split(s, ",") {
		it, err := parseCpuRange(part)
		if err != nil {
			return "", fmt.Errorf("cpuset %q: %w", s, err)
		}
		items = append(items, it)
	}
	return canonicalCpuset(items), nil
}

// UnmarshalJSON accepts a non-empty list of integers and "first-last" strings.
func (c *Cpuset) UnmarshalJSON(data []byte) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return errors.New("cpuset must be a list of CPU numbers and ranges")
	}
	if len(raw) == 0 {
		return errors.New("cpuset must not be empty")
	}
	items := make([]cpuInterval, 0, len(raw))
	for _, r := range raw {
		var s string
		if err := json.Unmarshal(r, &s); err != nil {
			s = strings.TrimSpace(string(r))
			if strings.Contains(s, "-") || strings.Contains(s, ".") || strings.Contains(s, "e") || strings.Contains(s, "E") || strings.Contains(s, "+") {
				return fmt.Errorf("invalid cpuset item %s", s)
			}
		} else if !strings.Contains(s, "-") {
			return fmt.Errorf("cpuset item %q must be a number or a first-last range", s)
		}
		it, err := parseCpuRange(s)
		if err != nil {
			return err
		}
		items = append(items, it)
	}
	*c = Cpuset(canonicalCpuset(items))
	return nil
}

// MarshalJSON writes the canonical string back as a list.
func (c Cpuset) MarshalJSON() ([]byte, error) {
	if c == "" {
		return []byte("null"), nil
	}
	out := []any{}
	for _, part := range strings.Split(string(c), ",") {
		it, err := parseCpuRange(part)
		if err != nil {
			return nil, err
		}
		if it.first == it.last {
			out = append(out, it.first)
		} else {
			out = append(out, part)
		}
	}
	return json.Marshal(out)
}

const (
	minMemoryBytes = 6 << 20
	minCPUs        = 0.01
	minCPUShares   = 2
	maxCPUShares   = 262144
)

// RetryLimit is the on-failure retry limit; 0 means no limit, which is also
// what an omitted restartRetries means.
func (s *Service) RetryLimit() int {
	if s.RestartRetries == nil {
		return 0
	}
	return *s.RestartRetries
}

// ValidateServiceFields mirrors the Pkl constraints on restartRetries, capAdd,
// devices, gpus, cpuset and the process and runtime fields for configurations that did
// not come through Pkl.
func ValidateServiceFields(svc *Service) error {
	if svc.RestartRetries != nil {
		if svc.Restart != "on-failure" {
			return errors.New(`restartRetries requires restart = "on-failure"`)
		}
		if n := *svc.RestartRetries; n < 0 || n > math.MaxInt32 {
			return fmt.Errorf("restartRetries must be between 0 and %d", math.MaxInt32)
		}
	}
	if err := validateProcessFields(svc); err != nil {
		return err
	}
	if err := validateRuntimeFields(svc); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, c := range svc.CapAdd {
		if !slices.Contains(Capabilities, c) {
			return fmt.Errorf("capAdd %q is not a supported capability name", c)
		}
		if seen[c] {
			return fmt.Errorf("capAdd %q is duplicated", c)
		}
		seen[c] = true
	}
	if err := validateCapDrop(svc.CapAdd, svc.CapDrop); err != nil {
		return err
	}
	if svc.PidMode != "" && svc.PidMode != "host" {
		return errors.New(`pidMode must be "host"`)
	}
	targets := map[string]bool{}
	for _, d := range svc.Devices {
		if err := ValidateDevice(d); err != nil {
			return err
		}
		n := d.Normalized()
		if targets[n.ContainerPath] {
			return fmt.Errorf("devices: container path %q is duplicated", n.ContainerPath)
		}
		targets[n.ContainerPath] = true
	}
	if svc.GPUs != nil {
		if err := svc.GPUs.Validate(); err != nil {
			return err
		}
	}
	if svc.Cpuset != "" {
		canon, err := CanonicalCpuset(string(svc.Cpuset))
		if err != nil {
			return err
		}
		if canon != string(svc.Cpuset) {
			return fmt.Errorf("cpuset %q is not canonical (%q)", string(svc.Cpuset), canon)
		}
	}
	return nil
}
