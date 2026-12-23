package importer

import (
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"gopkg.in/yaml.v3"
)

// resourceFields holds the Compose resource and privilege fields. These
// values are typed in the schema, so none of them supports interpolation.
type resourceFields struct {
	memLimit, memReservation *int64
	cpus                     string // canonical decimal text
	cpuShares, pidsLimit     *int
	cpuset                   []cpuItem
	init                     *bool
	privileged               bool
	capAdd                   []string
	devices                  []config.Device
}

type cpuItem struct {
	first, last uint64
	isRange     bool
}

var (
	memoryRe   = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?) ?(?:([kKmMgGtTpP])[iI]?)?[bB]?$`)
	cpusRe     = regexp.MustCompile(`^(?:([0-9]+)(?:\.([0-9]*))?|\.([0-9]+))$`)
	intRe      = regexp.MustCompile(`^-?[0-9]+$`)
	memoryUnit = map[byte]uint{'k': 10, 'm': 20, 'g': 30, 't': 40, 'p': 50}
)

// scalarText returns the text of a string (without $), integer or float scalar.
func scalarText(n *yaml.Node, label string) (string, error) {
	if n != nil && n.Kind == yaml.ScalarNode && (n.Tag == "!!int" || n.Tag == "!!float") {
		return n.Value, nil
	}
	if n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!str" {
		return literal(n, label)
	}
	return "", problem(n, label+" must be a number or a string")
}

func parseInt(n *yaml.Node, label string) (int, error) {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!int" || !intRe.MatchString(n.Value) {
		return 0, problem(n, label+" must be an integer")
	}
	v, err := strconv.ParseInt(n.Value, 10, 32)
	if err != nil {
		return 0, problem(n, label+" is out of range")
	}
	return int(v), nil
}

func parseBool(n *yaml.Node, label string) (bool, error) {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!bool" {
		return false, problem(n, label+" must be a boolean")
	}
	v, err := strconv.ParseBool(n.Value)
	if err != nil {
		return false, problem(n, label+" must be a boolean")
	}
	return v, nil
}

// parseMemory converts a Compose byte size (binary units, as docker/go-units
// RAMInBytes) to an exact byte count.
func parseMemory(n *yaml.Node, label string) (int64, error) {
	if n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!float" {
		return 0, problem(n, label+" must be an integer byte count or a size string such as 512m")
	}
	text, err := scalarText(n, label)
	if err != nil {
		return 0, err
	}
	m := memoryRe.FindStringSubmatch(text)
	if m == nil {
		return 0, problem(n, label+" is not a valid size (use for example 512m, 1.5g or a byte count)")
	}
	v, ok := new(big.Rat).SetString(m[1])
	if !ok {
		return 0, problem(n, label+" is not a valid size")
	}
	if m[2] != "" {
		v.Mul(v, new(big.Rat).SetInt(new(big.Int).Lsh(big.NewInt(1), memoryUnit[strings.ToLower(m[2])[0]])))
	}
	if !v.IsInt() {
		return 0, problem(n, label+" is not a whole number of bytes")
	}
	if v.Sign() <= 0 {
		return 0, problem(n, label+" must be positive")
	}
	if !v.Num().IsInt64() {
		return 0, problem(n, label+" is too large")
	}
	return v.Num().Int64(), nil
}

func renderMemory(b int64) string {
	for _, u := range []struct {
		name  string
		shift uint
	}{{"pib", 50}, {"tib", 40}, {"gib", 30}, {"mib", 20}, {"kib", 10}} {
		if b%(1<<u.shift) == 0 {
			return fmt.Sprintf("%d.%s", b>>u.shift, u.name)
		}
	}
	return fmt.Sprintf("%d.b", b)
}

func parseCpus(n *yaml.Node) (string, error) {
	text, err := scalarText(n, "cpus")
	if err != nil {
		return "", err
	}
	m := cpusRe.FindStringSubmatch(text)
	if m == nil {
		return "", problem(n, "cpus must be a plain decimal number")
	}
	whole, frac := m[1], strings.TrimRight(m[2]+m[3], "0")
	whole = strings.TrimLeft(whole, "0")
	if whole == "" {
		whole = "0"
	}
	out := whole
	if frac != "" {
		out += "." + frac
	}
	f, err := strconv.ParseFloat(out, 64)
	if err != nil || math.IsInf(f, 0) || len(out) > 32 {
		return "", problem(n, "cpus is out of range")
	}
	if f < 0.01 {
		return "", problem(n, "cpus must be at least 0.01")
	}
	return out, nil
}

func parseCpuNumber(s string) (uint64, bool) {
	if s == "" || strings.TrimLeft(s, "0123456789") != "" {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 32)
	return v, err == nil
}

func parseCpuset(n *yaml.Node) ([]cpuItem, error) {
	text, err := literal(n, "cpuset")
	if err != nil {
		return nil, err
	}
	var items []cpuItem
	for _, part := range strings.Split(text, ",") {
		a, b, isRange := strings.Cut(part, "-")
		first, ok := parseCpuNumber(a)
		last := first
		if ok && isRange {
			last, ok = parseCpuNumber(b)
		}
		if !ok {
			return nil, problem(n, "cpuset must be CPU numbers and ranges such as 0-3,5")
		}
		if last < first {
			return nil, problem(n, "cpuset range ends before it starts")
		}
		items = append(items, cpuItem{first, last, isRange})
	}
	return items, nil
}

func parseCapAdd(n *yaml.Node) ([]string, error) {
	if n == nil || n.Kind != yaml.SequenceNode || len(n.Content) == 0 {
		return nil, problem(n, "cap_add must be a non-empty list of capability names")
	}
	var out []string
	for _, item := range n.Content {
		v, err := literal(item, "capability")
		if err != nil {
			return nil, err
		}
		c := strings.TrimPrefix(strings.ToUpper(v), "CAP_")
		if c == "ALL" {
			return nil, problem(item, "cap_add ALL is not supported; list the capabilities explicitly")
		}
		if !slices.Contains(config.Capabilities, c) {
			return nil, problem(item, "unsupported capability name")
		}
		if slices.Contains(out, c) {
			return nil, problem(item, "duplicate capability")
		}
		out = append(out, c)
	}
	return out, nil
}

func parseDevices(n *yaml.Node) ([]config.Device, error) {
	if n == nil || n.Kind != yaml.SequenceNode || len(n.Content) == 0 {
		return nil, problem(n, "devices must be a non-empty list of strings")
	}
	var out []config.Device
	targets := map[string]bool{}
	for _, item := range n.Content {
		v, err := literal(item, "device")
		if err != nil {
			return nil, err
		}
		parts := strings.Split(v, ":")
		if len(parts) > 3 || slices.Contains(parts, "") {
			return nil, problem(item, "device must be host[:container[:permissions]]")
		}
		d := config.Device{HostPath: parts[0]}
		if len(parts) > 1 && parts[1] != parts[0] {
			d.ContainerPath = parts[1]
		}
		if len(parts) == 3 {
			perms, ok := canonicalDevicePermissions(parts[2])
			if !ok {
				return nil, problem(item, "device permissions must be a combination of r, w and m without repeats")
			}
			if perms != "rwm" {
				d.Permissions = perms
			}
		}
		if config.ValidateDevice(d) != nil {
			return nil, problem(item, "device host path must be an absolute normalized path under /dev/ and the container path an absolute normalized path (CDI names are not supported)")
		}
		target := d.Normalized().ContainerPath
		if targets[target] {
			return nil, problem(item, "duplicate device container path")
		}
		targets[target] = true
		out = append(out, d)
	}
	return out, nil
}

func canonicalDevicePermissions(s string) (string, bool) {
	var out strings.Builder
	for _, c := range "rwm" {
		switch strings.Count(s, string(c)) {
		case 0:
		case 1:
			out.WriteRune(c)
		default:
			return "", false
		}
	}
	if out.Len() == 0 || out.Len() != len(s) {
		return "", false
	}
	return out.String(), true
}

// deployLimits reads deploy.resources.limits, which Compose applies without
// Swarm as mem_limit and cpus, into those two fields. Nothing else of deploy is
// converted, and a limit given both ways must be the same.
func deployLimits(m map[string]*yaml.Node) error {
	deploy := m["deploy"]
	if deploy == nil {
		return nil
	}
	resources, err := mapping(deploy, "deploy", "resources")
	if err != nil {
		return err
	}
	if resources["resources"] == nil {
		return problem(deploy, "deploy without resources is not converted")
	}
	inner, err := mapping(resources["resources"], "deploy.resources", "limits")
	if err != nil {
		return err
	}
	if inner["limits"] == nil {
		return problem(deploy, "deploy without resources.limits is not converted")
	}
	limits, err := mapping(inner["limits"], "deploy.resources.limits", "memory", "cpus")
	if err != nil {
		return err
	}
	if n := limits["memory"]; n != nil {
		if n.Tag != "!!str" {
			return problem(n, "deploy.resources.limits.memory must be a string")
		}
		v, err := parseMemory(n, "deploy.resources.limits.memory")
		if err != nil {
			return err
		}
		if other := m["mem_limit"]; other == nil {
			m["mem_limit"] = n
		} else if o, err := parseMemory(other, "mem_limit"); err != nil {
			return err
		} else if o != v {
			return problem(n, "mem_limit and deploy.resources.limits.memory differ")
		}
	}
	if n := limits["cpus"]; n != nil {
		v, err := parseCpus(n)
		if err != nil {
			return err
		}
		if other := m["cpus"]; other == nil {
			m["cpus"] = n
		} else if o, err := parseCpus(other); err != nil {
			return err
		} else if o != v {
			return problem(n, "cpus and deploy.resources.limits.cpus differ")
		}
	}
	return nil
}

func parseResourceFields(m map[string]*yaml.Node) (resourceFields, error) {
	var f resourceFields
	var err error
	for _, k := range []struct {
		key string
		dst **int64
	}{{"mem_limit", &f.memLimit}, {"mem_reservation", &f.memReservation}} {
		if n := m[k.key]; n != nil {
			v, err := parseMemory(n, k.key)
			if err != nil {
				return f, err
			}
			*k.dst = &v
		}
	}
	if f.memLimit != nil && *f.memLimit < 6<<20 {
		return f, problem(m["mem_limit"], "mem_limit must be at least 6m")
	}
	if f.memLimit != nil && f.memReservation != nil && *f.memReservation > *f.memLimit {
		return f, problem(m["mem_reservation"], "mem_reservation must not exceed mem_limit")
	}
	if n := m["cpus"]; n != nil {
		if f.cpus, err = parseCpus(n); err != nil {
			return f, err
		}
	}
	if n := m["cpu_shares"]; n != nil {
		v, err := parseInt(n, "cpu_shares")
		if err != nil {
			return f, err
		}
		if v < 2 || v > 262144 {
			return f, problem(n, "cpu_shares must be between 2 and 262144")
		}
		f.cpuShares = &v
	}
	if n := m["pids_limit"]; n != nil {
		v, err := parseInt(n, "pids_limit")
		if err != nil {
			return f, err
		}
		if v == 0 {
			return f, problem(n, "pids_limit 0 means unset in Compose; omit the field or use -1 for unlimited")
		}
		if v < -1 {
			return f, problem(n, "pids_limit must be -1 or positive")
		}
		f.pidsLimit = &v
	}
	if n := m["cpuset"]; n != nil {
		if f.cpuset, err = parseCpuset(n); err != nil {
			return f, err
		}
	}
	if n := m["init"]; n != nil {
		v, err := parseBool(n, "init")
		if err != nil {
			return f, err
		}
		f.init = &v
	}
	if n := m["privileged"]; n != nil {
		if f.privileged, err = parseBool(n, "privileged"); err != nil {
			return f, err
		}
	}
	if n := m["cap_add"]; n != nil {
		if f.capAdd, err = parseCapAdd(n); err != nil {
			return f, err
		}
	}
	if n := m["devices"]; n != nil {
		if f.devices, err = parseDevices(n); err != nil {
			return f, err
		}
	}
	return f, nil
}

func (f resourceFields) apply(s *config.Service) {
	s.MemLimit, s.MemReservation = f.memLimit, f.memReservation
	if f.cpus != "" {
		v, _ := strconv.ParseFloat(f.cpus, 64)
		s.CPUs = &v
	}
	s.CPUShares, s.PidsLimit = f.cpuShares, f.pidsLimit
	if len(f.cpuset) > 0 {
		s.Cpuset = config.Cpuset(f.cpusetText())
	}
	s.Init, s.Privileged = f.init, f.privileged
	s.CapAdd, s.Devices = f.capAdd, f.devices
}

// cpusetText is the canonical engine string for validation.
func (f resourceFields) cpusetText() string {
	parts := make([]string, len(f.cpuset))
	for i, c := range f.cpuset {
		parts[i] = fmt.Sprintf("%d-%d", c.first, c.last)
	}
	canon, err := config.CanonicalCpuset(strings.Join(parts, ","))
	if err != nil {
		return strings.Join(parts, ",") // fails runtime validation
	}
	return canon
}

func (f resourceFields) render(b *strings.Builder) {
	if f.init != nil {
		fmt.Fprintf(b, "      init = %t\n", *f.init)
	}
	if f.privileged {
		b.WriteString("      privileged = true\n")
	}
	if f.capAdd != nil {
		b.WriteString("      capAdd {")
		for i, c := range f.capAdd {
			if i > 0 {
				b.WriteByte(';')
			}
			b.WriteString(" " + pklString(c))
		}
		b.WriteString(" }\n")
	}
	if f.devices != nil {
		b.WriteString("      devices {\n")
		for _, d := range f.devices {
			b.WriteString("        new Device { hostPath = " + pklString(d.HostPath))
			if d.ContainerPath != "" {
				b.WriteString("; containerPath = " + pklString(d.ContainerPath))
			}
			if d.Permissions != "" {
				b.WriteString("; permissions = " + pklString(d.Permissions))
			}
			b.WriteString(" }\n")
		}
		b.WriteString("      }\n")
	}
	if f.cpuset != nil {
		b.WriteString("      cpuset {")
		for i, c := range f.cpuset {
			if i > 0 {
				b.WriteByte(';')
			}
			if c.isRange {
				fmt.Fprintf(b, " new CpuRange { first = %d; last = %d }", c.first, c.last)
			} else {
				fmt.Fprintf(b, " %d", c.first)
			}
		}
		b.WriteString(" }\n")
	}
	if f.memLimit != nil {
		fmt.Fprintf(b, "      memLimit = %s\n", renderMemory(*f.memLimit))
	}
	if f.memReservation != nil {
		fmt.Fprintf(b, "      memReservation = %s\n", renderMemory(*f.memReservation))
	}
	if f.cpus != "" {
		fmt.Fprintf(b, "      cpus = %s\n", f.cpus)
	}
	if f.cpuShares != nil {
		fmt.Fprintf(b, "      cpuShares = %d\n", *f.cpuShares)
	}
	if f.pidsLimit != nil {
		fmt.Fprintf(b, "      pidsLimit = %d\n", *f.pidsLimit)
	}
}
