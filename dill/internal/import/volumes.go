package importer

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"gopkg.in/yaml.v3"
)

// parseVolumes reads top-level Compose volume declarations. A null, empty or
// settings-only entry is a Dill-managed volume; `external: true` identifies an
// already-existing engine volume (named after the key unless `name` is given)
// and permits no creation settings.
func parseVolumes(n *yaml.Node) (map[string]config.VolumeDeclaration, error) {
	out := make(map[string]config.VolumeDeclaration)
	if n == nil || (n.Kind == yaml.ScalarNode && n.Tag == "!!null") {
		return out, nil
	}
	if n.Kind != yaml.MappingNode || len(n.Content)%2 != 0 {
		return nil, problem(n, "volumes must be a mapping")
	}
	seen := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		key, v := n.Content[i], n.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || !serviceName.MatchString(key.Value) {
			return nil, problem(key, "invalid volume name")
		}
		decl := config.VolumeDeclaration{Ownership: config.VolumeManaged}
		if !(v.Kind == yaml.ScalarNode && v.Tag == "!!null") {
			fields, err := mapping(v, "volume", "external", "name", "driver", "driver_opts", "labels")
			if err != nil {
				return nil, err
			}
			external := false
			if e := fields["external"]; e != nil {
				if e.Kind != yaml.ScalarNode || e.Tag != "!!bool" {
					return nil, problem(e, "volume external must be a boolean")
				}
				external = e.Value == "true"
			}
			if fields["name"] != nil {
				name, err := literal(fields["name"], "volume name")
				if err != nil {
					return nil, err
				}
				if !serviceName.MatchString(name) {
					return nil, problem(fields["name"], "invalid volume name")
				}
				decl.Name = name
			}
			if external {
				for _, k := range []string{"driver", "driver_opts", "labels"} {
					if fields[k] != nil {
						return nil, problem(fields[k], "external volumes cannot set "+k)
					}
				}
				decl.Ownership = config.VolumeExternal
				if decl.Name == "" {
					decl.Name = key.Value
				}
			} else {
				if d := fields["driver"]; d != nil {
					driver, err := literal(d, "volume driver")
					if err != nil {
						return nil, err
					}
					if strings.TrimSpace(driver) == "" {
						return nil, problem(d, "volume driver must not be empty")
					}
					decl.Driver = driver
				}
				if o := fields["driver_opts"]; o != nil {
					if decl.DriverOptions, err = stringMap(o, "driver_opts"); err != nil {
						return nil, err
					}
				}
				if l := fields["labels"]; l != nil {
					if decl.Labels, err = labelMap(l); err != nil {
						return nil, err
					}
				}
			}
		}
		if decl.Name != "" {
			if seen[decl.Name] {
				return nil, problem(key, "duplicate engine volume name")
			}
			seen[decl.Name] = true
		}
		out[key.Value] = decl
	}
	return out, nil
}

// stringMap reads a mapping of literal string keys to literal string values.
func stringMap(n *yaml.Node, label string) (map[string]string, error) {
	if n.Kind != yaml.MappingNode {
		return nil, problem(n, label+" must be a mapping of strings")
	}
	out := make(map[string]string, len(n.Content)/2)
	for i := 0; i < len(n.Content); i += 2 {
		k, err := literal(n.Content[i], label+" key")
		if err != nil {
			return nil, err
		}
		v, err := literal(n.Content[i+1], label+" value")
		if err != nil {
			return nil, err
		}
		if k == "" {
			return nil, problem(n.Content[i], label+" key must not be empty")
		}
		out[k] = v
	}
	return out, nil
}

// labelMap reads Compose labels as a mapping or a list of "key=value" strings.
// Keys under the reserved dill. prefix are rejected.
func labelMap(n *yaml.Node) (map[string]string, error) {
	var out map[string]string
	switch n.Kind {
	case yaml.MappingNode:
		m, err := stringMap(n, "labels")
		if err != nil {
			return nil, err
		}
		out = m
	case yaml.SequenceNode:
		out = make(map[string]string, len(n.Content))
		for _, item := range n.Content {
			s, err := literal(item, "label")
			if err != nil {
				return nil, err
			}
			k, v, ok := strings.Cut(s, "=")
			if !ok || k == "" {
				return nil, problem(item, "labels must be key=value")
			}
			if _, dup := out[k]; dup {
				return nil, problem(item, "duplicate label")
			}
			out[k] = v
		}
	default:
		return nil, problem(n, "labels must be a mapping or a list of key=value strings")
	}
	for k := range out {
		if strings.HasPrefix(k, "dill.") {
			return nil, problem(n, "labels must not use the reserved dill. prefix")
		}
	}
	return out, nil
}

// parseVolumeMount recognizes mounts referencing a declared volume.
// false indicates a non-volume mount that should be handled by the bind parser.
func parseVolumeMount(n *yaml.Node, declarations map[string]config.VolumeDeclaration) (mount, bool, error) {
	bad := func() (mount, bool, error) { return mount{}, false, problem(n, "invalid volume mount") }
	var source, target, mode, note string
	readOnly := false
	if n == nil {
		return bad()
	}
	if n.Kind == yaml.ScalarNode && n.Tag == "!!str" {
		parts := splitOutsideBraces(n.Value, ':')
		if len(parts) < 2 || len(parts) > 3 {
			return bad()
		}
		source = parts[0]
		if len(parts) == 3 {
			mode = parts[2]
			if mode == "" {
				return bad()
			}
		}
		if isBindSource(source) {
			return mount{}, false, nil
		}
		var ok bool
		if target, ok = containerPath(parts[1]); !ok {
			return mount{}, false, problem(n, "variables are only read in the source of a bind mount")
		}
	} else if n.Kind == yaml.MappingNode {
		if len(n.Content)%2 != 0 {
			return bad()
		}
		// Determine type before applying the volume-specific allowlist.
		typeNode := (*yaml.Node)(nil)
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
				return bad()
			}
			if k.Value == "type" {
				typeNode = n.Content[i+1]
			}
		}
		if typeNode == nil {
			return mount{}, false, nil
		}
		t, err := literal(typeNode, "mount type")
		if err != nil {
			return bad()
		}
		if t != "volume" {
			return mount{}, false, nil
		}
		fields, err := mapping(n, "mount", "type", "source", "target", "read_only")
		if err != nil {
			return bad()
		}
		source, err = literal(fields["source"], "mount source")
		if err != nil {
			return bad()
		}
		target, err = unescaped(fields["target"], "mount target")
		if err != nil {
			return bad()
		}
		if fields["read_only"] != nil {
			r := fields["read_only"]
			if r.Kind != yaml.ScalarNode || r.Tag != "!!bool" || (r.Value != "true" && r.Value != "false") {
				return bad()
			}
			readOnly = r.Value == "true"
		}
	} else {
		return bad()
	}
	if source == "" || !serviceName.MatchString(source) {
		return bad()
	}
	if _, ok := declarations[source]; !ok {
		return mount{}, false, problem(n, "volume mount source is not declared in top-level volumes")
	}
	if mode != "" {
		access, label, labelled := strings.Cut(mode, ",")
		if config.RelabelOf(mode) != "" && !labelled {
			access, label = "rw", mode
		}
		if access != "ro" && access != "rw" || label != "" && config.RelabelOf(label) == "" {
			return bad()
		}
		readOnly = access == "ro"
		if label != "" {
			note = "the SELinux option of " + source + " is left out: the engine labels its own volumes."
		}
	}
	target = trimTrailingSlashes(target)
	if !path.IsAbs(target) || path.Clean(target) != target || strings.Contains(target, "\\") {
		return bad()
	}
	return mount{source: source, target: target, readOnly: readOnly, note: note}, true, nil
}

// trimTrailingSlashes drops trailing slashes, which Compose ignores, except
// from the root path itself.
func trimTrailingSlashes(p string) string {
	if t := strings.TrimRight(p, "/"); t != "" {
		return t
	}
	return p
}

// parseShortBind reads a short-form bind mount, `/host:/container[:ro|rw]`.
// Compose's long form defaults create_host_path to true; Dill's engine bind
// mounts never create the source, so a missing host path fails `dill up`.
// The target must be canonical and absolute; see bindPlace for the source. The mode is ro, rw, a propagation
// mode, z or Z for SELinux, or a comma list of one of each; nocopy is rejected.
func parseShortBind(n *yaml.Node, place bindPlace) (mount, error) {
	if n.Tag != "!!str" {
		return mount{}, problem(n, "invalid volume mount")
	}
	parts := splitOutsideBraces(n.Value, ':')
	if len(parts) < 2 || len(parts) > 3 {
		return mount{}, problem(n, "bind mount must be /host:/container[:ro|rw[,propagation]]")
	}
	dst, ok := containerPath(trimTrailingSlashes(parts[1]))
	if !ok {
		return mount{}, problem(n, "variables are only read in the source of a mount")
	}
	if !path.IsAbs(dst) || path.Clean(dst) != dst {
		return mount{}, problem(n, "bind paths must be canonical absolute paths")
	}
	m, err := place.bindSource(n, parts[0])
	if err != nil {
		return mount{}, err
	}
	ro := false
	propagation := ""
	if len(parts) == 3 {
		seenMode := false
		for _, opt := range strings.Split(parts[2], ",") {
			switch {
			case opt == "ro" || opt == "rw":
				if seenMode {
					return mount{}, problem(n, "bind mount sets ro or rw more than once")
				}
				seenMode = true
				ro = opt == "ro"
			case slices.Contains(config.BindPropagations, opt):
				if propagation != "" {
					return mount{}, problem(n, "bind mount sets propagation more than once")
				}
				propagation = opt
			case opt == "z" || opt == "Z":
				m.setRelabel(config.RelabelOf(opt))
			default:
				return mount{}, problem(n, "unsupported mount option; only ro, rw, z, Z and a propagation mode ("+strings.Join(config.BindPropagations, ", ")+") are accepted")
			}
		}
	}
	m.target, m.readOnly, m.propagation = dst, ro, propagation
	return m, nil
}

// parsePropagation reads a long-form bind.propagation value.
func parsePropagation(n *yaml.Node) (string, error) {
	v, err := literal(n, "bind.propagation")
	if err != nil {
		return "", err
	}
	if !slices.Contains(config.BindPropagations, v) {
		return "", problem(n, "bind.propagation must be one of "+strings.Join(config.BindPropagations, ", "))
	}
	return v, nil
}

// setRelabel keeps the SELinux label Compose gives the source, but not where Dill
// refuses to: the rest of the recipe is still right.
func (m *mount) setRelabel(label string) {
	if !config.SystemFolder(m.source) {
		m.relabel = label
		return
	}
	m.note = strings.TrimSpace(m.note + " " + m.source + " belongs to the system, so it gets no new SELinux label: that can stop the host from working. On a host with SELinux, the app may not be able to read it.")
}

// optionPkl renders an optional text property of a BindMount.
func optionPkl(name, p string) string {
	if p == "" {
		return ""
	}
	return "; " + name + " = " + pklString(p)
}

// pinNote records how a managed Compose volume was turned into an external
// reference, for the comment rendered above its declaration.
type pinNote struct {
	engine  string
	dropped []string
}

func (n pinNote) render(b *strings.Builder) {
	writeComment(b, "    ", "Pins the existing Compose volume %s: retained by Dill, never created, modified or removed.", n.engine)
	if len(n.dropped) > 0 {
		writeComment(b, "    ", "Compose settings dropped because external volumes cannot set them: %s.", strings.Join(n.dropped, ", "))
	}
}

// pinVolumes rewrites every Compose-managed declaration as an external
// reference to the volume Compose created: its explicit name, or
// <project>_<key> by Compose's naming rule. It never inspects an engine.
func pinVolumes(declarations map[string]config.VolumeDeclaration, project string) (map[string]pinNote, error) {
	pinned := make(map[string]pinNote)
	names := map[string]bool{}
	for _, d := range declarations {
		if d.Ownership == config.VolumeExternal {
			names[d.Name] = true
		}
	}
	keys := make([]string, 0, len(declarations))
	for key := range declarations {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		d := declarations[key]
		if d.Ownership != config.VolumeManaged {
			continue
		}
		note := pinNote{engine: d.Name}
		if note.engine == "" {
			note.engine = project + "_" + key
		}
		if names[note.engine] {
			return nil, fmt.Errorf("compose: pinned volume names collide")
		}
		names[note.engine] = true
		if d.Driver != "" {
			note.dropped = append(note.dropped, "driver")
		}
		if len(d.DriverOptions) > 0 {
			note.dropped = append(note.dropped, "driver_opts")
		}
		if len(d.Labels) > 0 {
			note.dropped = append(note.dropped, "labels")
		}
		declarations[key] = config.VolumeDeclaration{Ownership: config.VolumeExternal, Name: note.engine}
		pinned[key] = note
	}
	return pinned, nil
}
