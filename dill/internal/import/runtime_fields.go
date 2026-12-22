package importer

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"gopkg.in/yaml.v3"
)

// runtimeFields holds the Compose stop_signal, stop_grace_period, ulimits,
// sysctls, tty, stdin_open, shm_size, dns, dns_search and dns_opt fields. All are
// typed in the schema, so none of them supports interpolation.
type runtimeFields struct {
	stopSignal                 string
	stopGracePeriod            *config.GracePeriod
	ulimits                    map[string]config.Ulimit
	sysctls                    map[string]string
	tty, stdinOpen             bool
	shmSize                    *int64
	dns, dnsSearch, dnsOptions []string
}

func parseRuntimeFields(m map[string]*yaml.Node) (runtimeFields, error) {
	var f runtimeFields
	var err error
	if n := m["stop_signal"]; n != nil {
		v, err := literal(n, "stop_signal")
		if err != nil {
			return f, err
		}
		var ok bool
		if f.stopSignal, ok = config.CanonicalSignal(v); !ok {
			return f, problem(n, "stop_signal must be a signal name such as SIGTERM")
		}
	}
	if n := m["stop_grace_period"]; n != nil {
		v, err := literal(n, "stop_grace_period")
		if err != nil {
			return f, err
		}
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 || d%time.Second != 0 || d/time.Second > 1<<31-1 {
			return f, problem(n, "stop_grace_period must be a duration of whole seconds such as 90s or 1m30s")
		}
		g := config.GracePeriod(d / time.Second)
		f.stopGracePeriod = &g
	}
	if n := m["ulimits"]; n != nil {
		if f.ulimits, err = parseUlimits(n); err != nil {
			return f, err
		}
	}
	if n := m["sysctls"]; n != nil {
		if f.sysctls, err = parseSysctls(n); err != nil {
			return f, err
		}
	}
	for key, dst := range map[string]*bool{"tty": &f.tty, "stdin_open": &f.stdinOpen} {
		if n := m[key]; n != nil {
			if *dst, err = parseBool(n, key); err != nil {
				return f, err
			}
		}
	}
	if n := m["shm_size"]; n != nil {
		size, err := parseMemory(n, "shm_size")
		if err != nil {
			return f, err
		}
		f.shmSize = &size
	}
	if n := m["dns"]; n != nil {
		if f.dns, err = parseStringOrList(n, "dns", func(s string) (string, bool) { return config.CanonicalIPAddress(s) }); err != nil {
			return f, err
		}
	}
	valid := func(check func(string) bool) func(string) (string, bool) {
		return func(s string) (string, bool) { return s, check(s) }
	}
	if n := m["dns_search"]; n != nil {
		if f.dnsSearch, err = parseStringOrList(n, "dns_search", valid(config.ValidHostname)); err != nil {
			return f, err
		}
	}
	if n := m["dns_opt"]; n != nil {
		if f.dnsOptions, err = parseStringOrList(n, "dns_opt", valid(config.ValidDNSOption)); err != nil {
			return f, err
		}
	}
	return f, nil
}

// parseStringOrList reads a string or a non-empty list of distinct strings,
// each passed through normalize.
func parseStringOrList(n *yaml.Node, label string, normalize func(string) (string, bool)) ([]string, error) {
	items := []*yaml.Node{n}
	if n.Kind == yaml.SequenceNode {
		items = n.Content
	}
	if len(items) == 0 {
		return nil, problem(n, label+" must not be empty")
	}
	var out []string
	for _, item := range items {
		text, err := literal(item, label+" entry")
		if err != nil {
			return nil, err
		}
		v, ok := normalize(text)
		if !ok {
			return nil, problem(item, "invalid "+label+" entry")
		}
		if slices.Contains(out, v) {
			return nil, problem(item, "duplicate "+label+" entry")
		}
		out = append(out, v)
	}
	return out, nil
}

func parseUlimits(n *yaml.Node) (map[string]config.Ulimit, error) {
	if n.Kind != yaml.MappingNode || len(n.Content) == 0 {
		return nil, problem(n, "ulimits must be a non-empty mapping")
	}
	number := func(v *yaml.Node) (int64, error) {
		if v == nil || v.Kind != yaml.ScalarNode || v.Tag != "!!int" {
			return 0, problem(v, "ulimit values must be integers")
		}
		i, err := strconv.ParseInt(v.Value, 10, 64)
		if err != nil {
			return 0, problem(v, "ulimit values must be decimal integers")
		}
		return i, nil
	}
	out := map[string]config.Ulimit{}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		var u config.Ulimit
		var err error
		if v.Kind == yaml.MappingNode {
			fields, err := mapping(v, "ulimit", "soft", "hard")
			if err != nil {
				return nil, err
			}
			if u.Soft, err = number(fields["soft"]); err != nil {
				return nil, err
			}
			if u.Hard, err = number(fields["hard"]); err != nil {
				return nil, err
			}
		} else {
			if u.Soft, err = number(v); err != nil {
				return nil, err
			}
			u.Hard = u.Soft
		}
		if _, dup := out[k.Value]; dup {
			return nil, problem(k, "duplicate ulimit")
		}
		if config.ValidateUlimit(k.Value, u) != nil {
			return nil, problem(k, "unsupported ulimit name or limits (soft must not exceed hard; -1 is unlimited)")
		}
		out[k.Value] = u
	}
	return out, nil
}

func parseSysctls(n *yaml.Node) (map[string]string, error) {
	out := map[string]string{}
	add := func(at *yaml.Node, name string, value *yaml.Node) error {
		var text string
		if value.Kind == yaml.ScalarNode && value.Tag == "!!int" {
			text = value.Value
		} else {
			v, err := literal(value, "sysctl value")
			if err != nil {
				return err
			}
			text = v
		}
		if !config.ValidSysctlName(name) {
			return problem(at, "unsupported sysctl (supported: net.*, kernel.shm*, kernel.msg*, kernel.sem, fs.mqueue.*)")
		}
		if text == "" {
			return problem(at, "sysctl value must not be empty")
		}
		if _, dup := out[name]; dup {
			return problem(at, "duplicate sysctl")
		}
		out[name] = text
		return nil
	}
	switch {
	case n.Kind == yaml.MappingNode && len(n.Content) > 0:
		for i := 0; i < len(n.Content); i += 2 {
			if err := add(n.Content[i], n.Content[i].Value, n.Content[i+1]); err != nil {
				return nil, err
			}
		}
	case n.Kind == yaml.SequenceNode && len(n.Content) > 0:
		for _, item := range n.Content {
			name, value, err := splitPair(item, "sysctl")
			if err != nil {
				return nil, err
			}
			if err := add(item, name, value); err != nil {
				return nil, err
			}
		}
	default:
		return nil, problem(n, "sysctls must be a non-empty mapping or list of key=value strings")
	}
	return out, nil
}

func (f runtimeFields) apply(s *config.Service) {
	s.StopSignal, s.StopGracePeriod = f.stopSignal, f.stopGracePeriod
	s.Ulimits, s.Sysctls = f.ulimits, f.sysctls
	s.TTY, s.StdinOpen, s.ShmSize = f.tty, f.stdinOpen, f.shmSize
	s.DNS, s.DNSSearch, s.DNSOptions = f.dns, f.dnsSearch, f.dnsOptions
}

func (f runtimeFields) render(b *strings.Builder) {
	if f.stopSignal != "" {
		fmt.Fprintf(b, "      stopSignal = %s\n", pklString(f.stopSignal))
	}
	if f.stopGracePeriod != nil {
		fmt.Fprintf(b, "      stopGracePeriod = %d.s\n", *f.stopGracePeriod)
	}
	if f.ulimits != nil {
		b.WriteString("      ulimits {\n")
		for _, name := range slices.Sorted(maps.Keys(f.ulimits)) {
			if u := f.ulimits[name]; u.Soft == u.Hard {
				fmt.Fprintf(b, "        [%s] = %d\n", pklString(name), u.Soft)
			} else {
				fmt.Fprintf(b, "        [%s] = new Ulimit { soft = %d; hard = %d }\n", pklString(name), u.Soft, u.Hard)
			}
		}
		b.WriteString("      }\n")
	}
	if f.sysctls != nil {
		b.WriteString("      sysctls {\n")
		for _, name := range slices.Sorted(maps.Keys(f.sysctls)) {
			fmt.Fprintf(b, "        [%s] = %s\n", pklString(name), pklString(f.sysctls[name]))
		}
		b.WriteString("      }\n")
	}
	if f.tty {
		b.WriteString("      tty = true\n")
	}
	if f.stdinOpen {
		b.WriteString("      stdinOpen = true\n")
	}
	if f.shmSize != nil {
		fmt.Fprintf(b, "      shmSize = %s\n", renderMemory(*f.shmSize))
	}
	for _, list := range []struct {
		name  string
		items []string
	}{{"dns", f.dns}, {"dnsSearch", f.dnsSearch}, {"dnsOptions", f.dnsOptions}} {
		if list.items == nil {
			continue
		}
		b.WriteString("      " + list.name + " {")
		for i, v := range list.items {
			if i > 0 {
				b.WriteByte(';')
			}
			b.WriteString(" " + pklString(v))
		}
		b.WriteString(" }\n")
	}
}
