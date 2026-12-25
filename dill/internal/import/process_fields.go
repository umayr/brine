package importer

import (
	"fmt"
	"math/big"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"gopkg.in/yaml.v3"
)

// processFields holds the Compose read_only, group_add, platform, working_dir,
// extra_hosts and logging fields. Like the resource fields they are typed in
// the schema, so none of them supports interpolation. Errors never echo values.
type processFields struct {
	readOnly   *bool
	groupAdd   []config.GroupID
	platform   string
	workingDir string
	extraHosts []config.ExtraHost
	logging    *config.Logging

	capDrop         []string
	noNewPrivileges bool
	pidHost         bool
	hostname        string
}

func parseProcessFields(m map[string]*yaml.Node) (processFields, error) {
	var f processFields
	var err error
	if n := m["read_only"]; n != nil {
		v, err := parseBool(n, "read_only")
		if err != nil {
			return f, err
		}
		f.readOnly = &v
	}
	if n := m["group_add"]; n != nil {
		if f.groupAdd, err = parseGroupAdd(n); err != nil {
			return f, err
		}
	}
	if n := m["platform"]; n != nil {
		v, err := literal(n, "platform")
		if err != nil {
			return f, err
		}
		if !slices.Contains(config.Platforms, v) {
			return f, problem(n, "unsupported platform (supported: "+strings.Join(config.Platforms, ", ")+")")
		}
		f.platform = v
	}
	if n := m["working_dir"]; n != nil {
		v, err := unescaped(n, "working_dir")
		if err != nil {
			return f, err
		}
		if !path.IsAbs(v) || path.Clean(v) != v {
			return f, problem(n, "working_dir must be a canonical absolute path")
		}
		f.workingDir = v
	}
	if n := m["hostname"]; n != nil {
		v, err := literal(n, "hostname")
		if err != nil {
			return f, err
		}
		if !config.ValidHostname(v) || len(v) > 64 {
			return f, problem(n, "hostname must be dot-separated RFC 1123 labels of at most 64 characters")
		}
		f.hostname = v
	}
	if n := m["extra_hosts"]; n != nil {
		if f.extraHosts, err = parseExtraHosts(n); err != nil {
			return f, err
		}
	}
	if n := m["logging"]; n != nil {
		if f.logging, err = parseLogging(n); err != nil {
			return f, err
		}
	}
	if n := m["cap_drop"]; n != nil {
		if f.capDrop, err = parseCapDrop(n); err != nil {
			return f, err
		}
	}
	if n := m["security_opt"]; n != nil {
		if f.noNewPrivileges, err = parseSecurityOpt(n); err != nil {
			return f, err
		}
	}
	if n := m["pid"]; n != nil {
		v, err := literal(n, "pid")
		if err != nil || v != "host" {
			return f, problem(n, `only pid: host is supported`)
		}
		f.pidHost = true
	}
	return f, nil
}

func parseCapDrop(n *yaml.Node) ([]string, error) {
	if n.Kind != yaml.SequenceNode || len(n.Content) == 0 {
		return nil, problem(n, "cap_drop must be a non-empty list of capability names")
	}
	var out []string
	for _, item := range n.Content {
		v, err := literal(item, "capability")
		if err != nil {
			return nil, err
		}
		c := strings.TrimPrefix(strings.ToUpper(v), "CAP_")
		if c != config.CapDropAll && !slices.Contains(config.Capabilities, c) {
			return nil, problem(item, "unsupported capability name")
		}
		if slices.Contains(out, c) {
			return nil, problem(item, "duplicate capability")
		}
		out = append(out, c)
	}
	return out, nil
}

// parseSecurityOpt accepts only no-new-privileges. Every other option, and an
// explicit false, is rejected so nothing is silently dropped.
func parseSecurityOpt(n *yaml.Node) (bool, error) {
	if n.Kind != yaml.SequenceNode || len(n.Content) == 0 {
		return false, problem(n, "security_opt must be a non-empty list")
	}
	seen := false
	for _, item := range n.Content {
		v, err := literal(item, "security_opt entry")
		if err != nil {
			return false, err
		}
		if v != "no-new-privileges" && v != "no-new-privileges:true" {
			return false, problem(item, `only security_opt "no-new-privileges" or "no-new-privileges:true" is supported; remove other options (seccomp, apparmor, label and no-new-privileges:false are not translated)`)
		}
		if seen {
			return false, problem(item, "duplicate security_opt entry")
		}
		seen = true
	}
	return true, nil
}

func parseGroupAdd(n *yaml.Node) ([]config.GroupID, error) {
	if n.Kind != yaml.SequenceNode || len(n.Content) == 0 {
		return nil, problem(n, "group_add must be a non-empty list of group IDs or names")
	}
	var out []config.GroupID
	for _, item := range n.Content {
		var g config.GroupID
		switch {
		case item.Kind == yaml.ScalarNode && item.Tag == "!!int":
			v, err := strconv.ParseUint(item.Value, 10, 32)
			if err != nil {
				return nil, problem(item, "group ID must be between 0 and 4294967295")
			}
			g = config.GroupID(strconv.FormatUint(v, 10))
		default:
			text, err := literal(item, "group")
			if err != nil {
				return nil, err
			}
			if text != "" && strings.TrimLeft(text, "0123456789") == "" {
				v, err := strconv.ParseUint(text, 10, 32)
				if err != nil {
					return nil, problem(item, "group ID must be between 0 and 4294967295")
				}
				g = config.GroupID(strconv.FormatUint(v, 10))
			} else if config.ValidGroupName(text) {
				g = config.GroupID(text)
			} else {
				return nil, problem(item, "group must be a numeric ID or a valid group name")
			}
		}
		if slices.Contains(out, g) {
			return nil, problem(item, "duplicate group")
		}
		out = append(out, g)
	}
	return out, nil
}

// splitHostEntry splits a list-form extra_hosts entry at the first ":" or "=".
func splitHostEntry(s string) (host, addr string, ok bool) {
	i := strings.IndexAny(s, ":=")
	if i < 0 {
		return "", "", false
	}
	return s[:i], s[i+1:], true
}

func parseExtraHost(n *yaml.Node, host, addr string) (config.ExtraHost, error) {
	if len(addr) > 2 && addr[0] == '[' && addr[len(addr)-1] == ']' {
		addr = addr[1 : len(addr)-1]
	}
	h := config.ExtraHost{Hostname: host, Address: addr}
	if !config.ValidHostname(host) {
		return h, problem(n, "extra_hosts host name is not valid")
	}
	if addr != config.HostGateway {
		if _, ok := config.CanonicalIPAddress(addr); !ok {
			return h, problem(n, "extra_hosts address must be an IPv4 or IPv6 address or host-gateway")
		}
	}
	return h.Normalized(), nil
}

func parseExtraHosts(n *yaml.Node) ([]config.ExtraHost, error) {
	var out []config.ExtraHost
	add := func(at *yaml.Node, h config.ExtraHost) error {
		if slices.Contains(out, h) {
			return problem(at, "duplicate extra_hosts entry")
		}
		out = append(out, h)
		return nil
	}
	switch n.Kind {
	case yaml.SequenceNode:
		if len(n.Content) == 0 {
			return nil, problem(n, "extra_hosts must not be empty")
		}
		for _, item := range n.Content {
			text, err := literal(item, "extra_hosts entry")
			if err != nil {
				return nil, err
			}
			host, addr, ok := splitHostEntry(text)
			if !ok {
				return nil, problem(item, "extra_hosts entry must be host:address or host=address")
			}
			h, err := parseExtraHost(item, host, addr)
			if err != nil {
				return nil, err
			}
			if err := add(item, h); err != nil {
				return nil, err
			}
		}
	case yaml.MappingNode:
		if len(n.Content) == 0 {
			return nil, problem(n, "extra_hosts must not be empty")
		}
		for i := 0; i < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			addr, err := literal(v, "extra_hosts address")
			if err != nil {
				return nil, err
			}
			h, err := parseExtraHost(k, k.Value, addr)
			if err != nil {
				return nil, err
			}
			if err := add(k, h); err != nil {
				return nil, err
			}
		}
	default:
		return nil, problem(n, "extra_hosts must be a list of host:address strings or a mapping")
	}
	return out, nil
}

var decimalUnit = map[byte]int64{'k': 1000, 'm': 1000 * 1000, 'g': 1000 * 1000 * 1000, 't': 1000 * 1000 * 1000 * 1000}

// parseLogSize converts a log driver max-size (the Docker size syntax, decimal
// units: 10m is 10 000 000 bytes) to a byte count.
func parseLogSize(text string) (int64, bool) {
	t := strings.ToLower(strings.TrimSpace(text))
	t = strings.TrimSuffix(t, "b")
	mult := int64(1)
	if t != "" {
		if m, ok := decimalUnit[t[len(t)-1]]; ok {
			mult, t = m, strings.TrimSpace(t[:len(t)-1])
		}
	}
	if t == "" || strings.Trim(t, "0123456789.") != "" {
		return 0, false
	}
	v, ok := new(big.Rat).SetString(t)
	if !ok {
		return 0, false
	}
	v.Mul(v, new(big.Rat).SetInt64(mult))
	if !v.IsInt() || v.Sign() <= 0 || !v.Num().IsInt64() {
		return 0, false
	}
	return v.Num().Int64(), true
}

func renderLogSize(b int64) string {
	for _, u := range []struct {
		name string
		mult int64
	}{{"tb", 1e12}, {"gb", 1e9}, {"mb", 1e6}, {"kb", 1e3}} {
		if b%u.mult == 0 {
			return fmt.Sprintf("%d.%s", b/u.mult, u.name)
		}
	}
	return fmt.Sprintf("%d.b", b)
}

// optionText returns the text of a string, integer or boolean option value.
func optionText(n *yaml.Node) (string, error) {
	if n != nil && n.Kind == yaml.ScalarNode && (n.Tag == "!!int" || n.Tag == "!!bool") {
		return n.Value, nil
	}
	return literal(n, "logging option")
}

func parseLogging(n *yaml.Node) (*config.Logging, error) {
	m, err := mapping(n, "logging", "driver", "options")
	if err != nil {
		return nil, err
	}
	if m["driver"] == nil {
		return nil, problem(n, "logging requires a driver")
	}
	driver, err := literal(m["driver"], "logging driver")
	if err != nil {
		return nil, err
	}
	if !slices.Contains(config.LoggingDrivers, driver) {
		return nil, problem(m["driver"], "unsupported logging driver (supported: "+strings.Join(config.LoggingDrivers, ", ")+")")
	}
	l := &config.Logging{Driver: driver}
	on := m["options"]
	if on == nil {
		return l, nil
	}
	if on.Kind != yaml.MappingNode || len(on.Content) == 0 {
		return nil, problem(on, "logging options must be a non-empty mapping")
	}
	if !l.RotatesLogs() {
		return nil, problem(on, "logging options are supported only for the json-file and local drivers")
	}
	for i := 0; i < len(on.Content); i += 2 {
		k, v := on.Content[i], on.Content[i+1]
		text, err := optionText(v)
		if err != nil {
			return nil, err
		}
		switch k.Value {
		case "max-size":
			size, ok := parseLogSize(text)
			if !ok {
				return nil, problem(v, "max-size must be a positive size such as 10m, 500k or 1g")
			}
			l.MaxSize = &size
		case "max-file":
			if text == "" || strings.TrimLeft(text, "0123456789") != "" {
				return nil, problem(v, "max-file must be an integer from 1 to 1000")
			}
			num, err := strconv.Atoi(text)
			if err != nil || num < 1 || num > 1000 {
				return nil, problem(v, "max-file must be an integer from 1 to 1000")
			}
			l.MaxFile = &num
		case "compress":
			if text != "true" && text != "false" {
				return nil, problem(v, "compress must be true or false")
			}
			c := text == "true"
			l.Compress = &c
		default:
			return nil, problem(k, "unsupported logging option (supported: max-size, max-file, compress)")
		}
	}
	if l.MaxSize == nil {
		return nil, problem(on, "logging max-file and compress require max-size")
	}
	return l, nil
}

// tmpfsEntry is a service-level tmpfs target with its options.
type tmpfsEntry struct {
	target string
	opts   config.TmpfsOptions
}

func parseTmpfs(n *yaml.Node) ([]tmpfsEntry, error) {
	var items []*yaml.Node
	switch {
	case n.Kind == yaml.ScalarNode:
		items = []*yaml.Node{n}
	case n.Kind == yaml.SequenceNode && len(n.Content) > 0:
		items = n.Content
	default:
		return nil, problem(n, "tmpfs must be a string or a non-empty list of strings")
	}
	var out []tmpfsEntry
	for _, item := range items {
		text, err := unescaped(item, "tmpfs entry")
		if err != nil {
			return nil, err
		}
		target, optText, _ := strings.Cut(text, ":")
		if !path.IsAbs(target) || path.Clean(target) != target || target == "/" {
			return nil, problem(item, "tmpfs target must be a canonical absolute path other than /")
		}
		if slices.ContainsFunc(out, func(e tmpfsEntry) bool { return e.target == target }) {
			return nil, problem(item, "duplicate tmpfs target")
		}
		e := tmpfsEntry{target: target, opts: config.TmpfsOptions{NoExec: true, NoSuid: true, NoDev: true}}
		if err := parseTmpfsOptions(item, optText, &e.opts); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

func parseTmpfsOptions(item *yaml.Node, text string, o *config.TmpfsOptions) error {
	if text == "" {
		return nil
	}
	seen := map[string]bool{}
	for _, opt := range strings.Split(text, ",") {
		key, val, hasVal := strings.Cut(opt, "=")
		group := key
		switch key {
		case "noexec", "exec":
			group = "exec"
		case "nosuid", "suid":
			group = "suid"
		case "nodev", "dev":
			group = "dev"
		case "rw":
		case "ro":
			return problem(item, "read-only tmpfs mounts are not supported")
		case "size", "mode":
			if !hasVal {
				return problem(item, "tmpfs size and mode need a value")
			}
		default:
			return problem(item, "unsupported tmpfs option (supported: rw, noexec, nosuid, nodev, exec, suid, dev, size, mode)")
		}
		if hasVal && key != "size" && key != "mode" {
			return problem(item, "unsupported tmpfs option (supported: rw, noexec, nosuid, nodev, exec, suid, dev, size, mode)")
		}
		if seen[group] {
			return problem(item, "duplicate or conflicting tmpfs option")
		}
		seen[group] = true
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
			size, ok := config.ParseTmpfsSize(val)
			if !ok {
				return problem(item, "tmpfs size must be a positive number of bytes with an optional k, m or g suffix")
			}
			o.Size = size
		case "mode":
			if val == "" || strings.Trim(val, "01234567") != "" {
				return problem(item, "tmpfs mode must be an octal number")
			}
			mode, err := strconv.ParseUint(val, 8, 32)
			if err != nil || mode > 0o7777 {
				return problem(item, "tmpfs mode must be between 0 and 7777 (octal)")
			}
			m := int(mode)
			o.Mode = &m
		}
	}
	return nil
}

func (f processFields) apply(s *config.Service) {
	if f.readOnly != nil {
		s.ReadOnlyRootFilesystem = *f.readOnly
	}
	s.GroupAdd, s.Platform, s.WorkingDir = f.groupAdd, f.platform, f.workingDir
	s.ExtraHosts, s.Logging = f.extraHosts, f.logging
	s.CapDrop, s.NoNewPrivileges = f.capDrop, f.noNewPrivileges
	s.Hostname = f.hostname
	if f.pidHost {
		s.PidMode = "host"
	}
}

func (f processFields) render(b *strings.Builder) {
	if f.hostname != "" {
		fmt.Fprintf(b, "      hostname = %s\n", pklString(f.hostname))
	}
	if f.capDrop != nil {
		b.WriteString("      capDrop {")
		for i, c := range f.capDrop {
			if i > 0 {
				b.WriteByte(';')
			}
			b.WriteString(" " + pklString(c))
		}
		b.WriteString(" }\n")
	}
	if f.noNewPrivileges {
		b.WriteString("      noNewPrivileges = true\n")
	}
	if f.pidHost {
		b.WriteString("      pidMode = \"host\"\n")
	}
	if f.readOnly != nil {
		fmt.Fprintf(b, "      readOnlyRootFilesystem = %t\n", *f.readOnly)
	}
	if f.groupAdd != nil {
		b.WriteString("      groupAdd {")
		for i, g := range f.groupAdd {
			if i > 0 {
				b.WriteByte(';')
			}
			if v, err := strconv.ParseUint(string(g), 10, 32); err == nil {
				fmt.Fprintf(b, " %d", v)
			} else {
				b.WriteString(" " + pklString(string(g)))
			}
		}
		b.WriteString(" }\n")
	}
	if f.platform != "" {
		b.WriteString("      platform = " + pklString(f.platform) + "\n")
	}
	if f.workingDir != "" {
		b.WriteString("      workingDir = " + pklString(f.workingDir) + "\n")
	}
	if f.extraHosts != nil {
		b.WriteString("      extraHosts {\n")
		for _, h := range f.extraHosts {
			b.WriteString("        new ExtraHost { hostname = " + pklString(h.Hostname) + "; address = " + pklString(h.Address) + " }\n")
		}
		b.WriteString("      }\n")
	}
	if l := f.logging; l != nil {
		class := map[string]string{"json-file": "JsonFileLogging", "local": "LocalLogging", "journald": "JournaldLogging", "none": "NoLogging"}[l.Driver]
		b.WriteString("      logging = new " + class + " {")
		var parts []string
		if l.MaxSize != nil {
			parts = append(parts, "maxSize = "+renderLogSize(*l.MaxSize))
		}
		if l.MaxFile != nil {
			parts = append(parts, fmt.Sprintf("maxFile = %d", *l.MaxFile))
		}
		if l.Compress != nil {
			parts = append(parts, fmt.Sprintf("compress = %t", *l.Compress))
		}
		if len(parts) > 0 {
			b.WriteString(" " + strings.Join(parts, "; ") + " ")
		}
		b.WriteString("}\n")
	}
}

func renderTmpfsMount(b *strings.Builder, target string, o config.TmpfsOptions) {
	b.WriteString("        new TmpfsMount { target = " + pklString(target))
	if o.Size > 0 {
		b.WriteString("; size = " + renderMemory(o.Size))
	}
	if o.Mode != nil {
		fmt.Fprintf(b, "; mode = 0o%o", *o.Mode)
	}
	for _, f := range []struct {
		name string
		on   bool
	}{{"noexec", o.NoExec}, {"nosuid", o.NoSuid}, {"nodev", o.NoDev}} {
		if !f.on {
			b.WriteString("; " + f.name + " = false")
		}
	}
	b.WriteString(" }\n")
}
