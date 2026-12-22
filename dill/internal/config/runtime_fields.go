package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// GracePeriod is a period in whole seconds, decoded from a Pkl Duration: a stop
// grace period or a job timeout.
type GracePeriod int64

// UnmarshalJSON accepts a Pkl Duration of a whole number of seconds.
func (g *GracePeriod) UnmarshalJSON(data []byte) error {
	raw := json.RawMessage(data)
	d, err := ParsePklDuration(&raw)
	if err != nil {
		return fmt.Errorf("whole-second duration: %w", err)
	}
	if d%time.Second != 0 || d/time.Second > math.MaxInt32 {
		return fmt.Errorf("stopGracePeriod and job timeout must be whole seconds up to %d", math.MaxInt32)
	}
	*g = GracePeriod(d / time.Second)
	return nil
}

// MarshalJSON writes the Pkl Duration form UnmarshalJSON reads.
func (g GracePeriod) MarshalJSON() ([]byte, error) {
	return json.Marshal(pklDuration{Value: float64(g), Unit: "s"})
}

// Ulimit is a soft and hard resource limit; -1 is unlimited.
type Ulimit struct {
	Soft int64 `json:"soft"`
	Hard int64 `json:"hard"`
}

// UnmarshalJSON accepts a single number for both limits, or a Ulimit object.
func (u *Ulimit) UnmarshalJSON(data []byte) error {
	var both int64
	if err := json.Unmarshal(data, &both); err == nil && string(data) != "null" {
		*u = Ulimit{both, both}
		return nil
	}
	var object struct {
		Soft *int64 `json:"soft"`
		Hard *int64 `json:"hard"`
	}
	if err := decodeStrict(data, &object); err != nil || object.Soft == nil || object.Hard == nil {
		return errors.New("ulimit must be an integer or an object with soft and hard")
	}
	*u = Ulimit{*object.Soft, *object.Hard}
	return nil
}

func (u Ulimit) String() string { return fmt.Sprintf("%d:%d", u.Soft, u.Hard) }

// UlimitNames mirrors the Pkl UlimitName type alias.
var UlimitNames = []string{"core", "cpu", "data", "fsize", "locks", "memlock", "msgqueue", "nice", "nofile", "nproc", "rss", "rtprio", "rttime", "sigpending", "stack"}

// ValidateUlimit mirrors the Pkl UlimitName and Ulimit constraints.
func ValidateUlimit(name string, u Ulimit) error {
	if !slices.Contains(UlimitNames, name) {
		return fmt.Errorf("ulimit %q is not a supported name", name)
	}
	if u.Soft < -1 || u.Hard < -1 || (u.Hard != -1 && (u.Soft == -1 || u.Soft > u.Hard)) {
		return fmt.Errorf("ulimit %s: limits are -1 (unlimited) or positive, with soft not above hard", name)
	}
	return nil
}

var sysctlRE = regexp.MustCompile(`^(net(\.[A-Za-z0-9_-]+)+|kernel\.(shm|msg)[a-z_]*|kernel\.sem|fs\.mqueue\.[a-z_]+)$`)

// ValidSysctlName mirrors the Pkl SysctlName type alias: the namespaced
// parameters engines accept for a container.
func ValidSysctlName(s string) bool { return sysctlRE.MatchString(s) }

// ValidDNSOption mirrors the Pkl DnsOption type alias.
func ValidDNSOption(s string) bool { return s != "" && !strings.ContainsAny(s, " \t\n\v\f\r\x00") }

// Linux signal numbers 1 to 31, in order. Stop signals are Linux signals
// whatever platform Dill runs on.
var standardSignals = []string{
	"HUP", "INT", "QUIT", "ILL", "TRAP", "ABRT", "BUS", "FPE", "KILL", "USR1", "SEGV", "USR2", "PIPE", "ALRM", "TERM", "STKFLT",
	"CHLD", "CONT", "STOP", "TSTP", "TTIN", "TTOU", "URG", "XCPU", "XFSZ", "VTALRM", "PROF", "WINCH", "IO", "PWR", "SYS",
}

var signalAliases = map[string]int{"IOT": 6, "CLD": 17, "POLL": 29}

const sigRTMin, sigRTMax = 34, 64

// SignalName returns the canonical Pkl spelling of a Linux signal number.
func SignalName(n int) (string, bool) {
	switch {
	case n >= 1 && n <= len(standardSignals):
		return "SIG" + standardSignals[n-1], true
	case n == sigRTMin:
		return "SIGRTMIN", true
	case n > sigRTMin && n <= sigRTMin+15:
		return fmt.Sprintf("SIGRTMIN+%d", n-sigRTMin), true
	case n >= sigRTMax-14 && n < sigRTMax:
		return fmt.Sprintf("SIGRTMAX-%d", sigRTMax-n), true
	case n == sigRTMax:
		return "SIGRTMAX", true
	}
	return "", false
}

// CanonicalSignal reads any spelling an engine or Compose file uses ("SIGTERM",
// "term", "15", "SIGIOT") and returns the canonical name.
func CanonicalSignal(s string) (string, bool) {
	if n, err := strconv.Atoi(s); err == nil {
		return SignalName(n)
	}
	s = strings.TrimPrefix(strings.ToUpper(s), "SIG")
	if n, ok := signalAliases[s]; ok {
		return SignalName(n)
	}
	for n := 1; n <= sigRTMax; n++ {
		if name, ok := SignalName(n); ok && name == "SIG"+s {
			return name, true
		}
	}
	return "", false
}

// SignalNumber returns the Linux number of a canonical signal name.
func SignalNumber(name string) (int, bool) {
	for n := 1; n <= sigRTMax; n++ {
		if canonical, ok := SignalName(n); ok && canonical == name {
			return n, true
		}
	}
	return 0, false
}

// NormalizedDNS returns the DNS servers in declaration order with canonical addresses.
func (s *Service) NormalizedDNS() []string {
	var out []string
	for _, a := range s.DNS {
		if ip, ok := CanonicalIPAddress(a); ok {
			a = ip
		}
		out = append(out, a)
	}
	return out
}

func (s *Service) hasRuntimeFields() bool {
	return s.StopSignal != "" || s.StopGracePeriod != nil || len(s.Ulimits) > 0 || len(s.Sysctls) > 0 || s.TTY || s.StdinOpen ||
		s.ShmSize != nil || len(s.DNS) > 0 || len(s.DNSSearch) > 0 || len(s.DNSOptions) > 0
}

// validateRuntimeFields mirrors the Pkl constraints on the stop, ulimit, sysctl,
// shared memory and DNS fields.
func validateRuntimeFields(svc *Service) error {
	if svc.StopSignal != "" {
		if _, ok := SignalNumber(svc.StopSignal); !ok {
			return errors.New("stopSignal must be a signal name such as SIGTERM")
		}
	}
	if g := svc.StopGracePeriod; g != nil && (*g < 0 || *g > math.MaxInt32) {
		return fmt.Errorf("stopGracePeriod must be between 0 and %d seconds", math.MaxInt32)
	}
	for name, u := range svc.Ulimits {
		if err := ValidateUlimit(name, u); err != nil {
			return err
		}
	}
	// The host network and another service's namespace are not this container's to change.
	sharedNetwork := svc.NetworkMode == "host" || svc.NetworkOwner != ""
	for name, value := range svc.Sysctls {
		if !ValidSysctlName(name) {
			return fmt.Errorf("sysctl %q is not supported (supported: net.*, kernel.shm*, kernel.msg*, kernel.sem, fs.mqueue.*)", name)
		}
		if value == "" || strings.ContainsRune(value, 0) {
			return fmt.Errorf("sysctl %q needs a value", name)
		}
		if sharedNetwork && strings.HasPrefix(name, "net.") {
			return fmt.Errorf(`sysctl %q cannot be combined with networkMode "host" or networkOwner`, name)
		}
	}
	if svc.ShmSize != nil && *svc.ShmSize <= 0 {
		return errors.New("shmSize must be positive")
	}
	if sharedNetwork && len(svc.DNS)+len(svc.DNSSearch)+len(svc.DNSOptions) > 0 {
		return errors.New(`dns, dnsSearch and dnsOptions cannot be combined with networkMode "host" or networkOwner`)
	}
	servers := map[string]bool{}
	for _, a := range svc.DNS {
		ip, ok := CanonicalIPAddress(a)
		if !ok || servers[ip] {
			return errors.New("dns must list distinct IPv4 or IPv6 addresses")
		}
		servers[ip] = true
	}
	for i, d := range svc.DNSSearch {
		if !ValidHostname(d) || slices.Contains(svc.DNSSearch[:i], d) {
			return errors.New("dnsSearch must list distinct domain names")
		}
	}
	for i, o := range svc.DNSOptions {
		if !ValidDNSOption(o) || slices.Contains(svc.DNSOptions[:i], o) {
			return errors.New("dnsOptions must list distinct options without spaces")
		}
	}
	return nil
}
