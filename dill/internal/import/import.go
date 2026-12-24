// Package importer translates a deliberately narrow Compose subset to Pkl.
// It does not evaluate configuration, inspect an engine or create files.
package importer

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/umayr/brine/dill/internal/config"
	"gopkg.in/yaml.v3"
)

const MaxInputBytes = 1 << 20

var serviceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
var envName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

type service struct {
	containerName string
	networkOwner  string
	modeNode      *yaml.Node // the network_mode value, for diagnostics
	networkMode   string     // "host" or "none"
	networks      []attachment
	deps          []dependencyEdge
	health        *importedHealthcheck
	image         string
	env           map[string]string
	ports         []string
	mounts        []mount
	fields        serviceFields
	// rewritten are the environment and label keys whose number or true/false
	// Compose writes differently than the file does.
	rewrittenEnv, rewrittenLabels map[string]bool
	// renamed are the environment keys from an env file whose variable has
	// another name.
	renamed map[string]string
}
type mount struct {
	source, target string
	readOnly       bool
	propagation    string               // bind mounts only; empty is the engine default
	tmpfs          *config.TmpfsOptions // set for tmpfs mounts, which have no source
	variable       bool                 // the source reads variables
	relative       bool                 // the source is written relative to the recipe
	note           string               // said above the mount in the recipe
}

// Convert reads a single Compose YAML document and generates a Pkl module.
// Unsupported or ambiguous features fail rather than being silently omitted.
// schema is the explicitly selected Pkl amends URI/path. No imports are fetched.
func Convert(r io.Reader, schema string) ([]byte, error) {
	return ConvertWithOptions(r, schema, Options{})
}

// Options tune the translation.
type Options struct {
	// Project is the Compose project name the stack was deployed under. It
	// defaults to the document's top-level name.
	Project string
	// PinVolumes emits every Compose-managed named volume as an external
	// reference to the existing engine volume, so Dill retains it and never
	// replaces it with an empty one.
	PinVolumes bool
	// Name, when set, is the recipe's name instead of the document's. It is
	// also the project name when neither Project nor the document gives one.
	Name string
	// Engine, when set to "docker" or "podman", is written into the recipe.
	Engine string
	// ProjectDir is the folder of the Compose file on the engine's host, for a
	// stack that already runs (PinVolumes): its relative bind mounts are written
	// as paths in it. Without it they are a problem, never a guess.
	ProjectDir string
	// VariablePrefix is put before the name of each variable the recipe reads
	// from the environment, for a caller that provides them under such names.
	VariablePrefix string
	// EnvFiles holds the text of the files env_file names, by [EnvFile.Name],
	// for a caller that stores variables: their values are then not written into
	// the recipe but returned in [Result.Values]. Nil refuses env_file.
	EnvFiles map[string]string
	// Environment holds values an engine reports, by service and name, for a
	// file that leaves them out. They become variables as those of EnvFiles do.
	// A name may be any an engine takes, such as "discovery.type".
	Environment map[string]map[string]string
	// Comments are written above the recipe's services, so Result.Notes has them.
	Comments []string
}

// ComposeProjectName matches the names Compose accepts for a project.
var ComposeProjectName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// ErrProjectRequired reports --pin-volumes without a project name.
var ErrProjectRequired = errors.New("pinning volumes requires the Compose project name: pass --compose-project or set a top-level name")

// ConvertWithOptions is Convert with explicit options. Nothing here touches an
// engine: pinned names are computed with Compose's naming rule, not inspected.
func ConvertWithOptions(r io.Reader, schema string, opts Options) ([]byte, error) {
	result, err := ConvertReport(r, schema, opts)
	return result.Pkl, err
}

var yamlLine = regexp.MustCompile(`^yaml: line ([0-9]+):`)

// ConvertReport is ConvertWithOptions that also says what the reader of the
// recipe should know. A file it cannot convert gives [Problems]: all that could
// be found in one pass, and no recipe.
func ConvertReport(r io.Reader, schema string, opts Options) (Result, error) {
	var none Result
	if opts.Project != "" && !ComposeProjectName.MatchString(opts.Project) {
		return none, fmt.Errorf("invalid Compose project name")
	}
	if opts.Name != "" && !serviceName.MatchString(opts.Name) {
		return none, fmt.Errorf("invalid stack name")
	}
	if opts.Engine != "" && opts.Engine != "docker" && opts.Engine != "podman" {
		return none, fmt.Errorf("engine must be docker or podman")
	}
	if opts.ProjectDir != "" && (!path.IsAbs(opts.ProjectDir) || path.Clean(opts.ProjectDir) != opts.ProjectDir || strings.ContainsAny(opts.ProjectDir, "$\\:\r\n\x00")) {
		return none, fmt.Errorf("the Compose folder must be a plain absolute path")
	}
	place := bindPlace{running: opts.PinVolumes, projectDir: opts.ProjectDir}
	if schema == "" || !utf8.ValidString(schema) || strings.ContainsAny(schema, "\r\n\x00") {
		return none, fmt.Errorf("invalid schema path")
	}
	data, err := io.ReadAll(io.LimitReader(r, MaxInputBytes+1))
	if err != nil {
		return none, fmt.Errorf("read compose: input read failed")
	}
	if len(data) > MaxInputBytes {
		return none, fmt.Errorf("compose input exceeds size limit")
	}
	if !utf8.Valid(data) {
		return none, fmt.Errorf("compose input is not UTF-8")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		// The parser's message can quote the file; only its line is kept.
		bad := &Problem{Message: "invalid compose YAML", Advice: "Check the indentation and quotes around that line."}
		if m := yamlLine.FindStringSubmatch(err.Error()); m != nil {
			bad.Line, _ = strconv.Atoi(m[1])
		}
		return none, Problems{bad}
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err != io.EOF {
		return none, fmt.Errorf("compose must contain exactly one YAML document")
	}
	if len(doc.Content) != 1 {
		return none, fmt.Errorf("compose document must be a mapping")
	}
	c := &collector{}
	var envRefs []envRef
	failed := func() (Result, error) {
		// The problems of the Compose file come before those of env files.
		sort.SliceStable(c.found, func(i, j int) bool {
			a, b := c.found[i], c.found[j]
			return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line)) < 0
		})
		return Result{EnvFiles: listEnvFiles(envRefs)}, c.found
	}
	top := doc.Content[0]
	if !checkNodes(c, top) {
		return failed()
	}
	top, err = (&expander{}).expand(top, 0)
	if err != nil {
		c.add(err, "", "", nil)
		return failed()
	}
	extensions := removeExtensions(top)
	var root map[string]*yaml.Node
	c.each(top, "", nil, func(n *yaml.Node) (err error) {
		root, err = mapping(n, "compose", topKeys...)
		return err
	})
	if root == nil {
		return failed()
	}
	if v := root["version"]; v != nil && (v.Kind != yaml.ScalarNode || v.Tag != "!!str") {
		c.add(problem(v, "version must be a string"), "", "version", v)
	}
	var stack string
	if n := root["name"]; n != nil {
		if stack, err = literal(n, "name"); err != nil {
			c.add(err, "", "name", n)
		} else if !serviceName.MatchString(stack) {
			c.add(problem(n, "invalid project name"), "", "name", n)
		}
	}
	var declarations map[string]config.VolumeDeclaration
	c.each(root["volumes"], "", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}, func(n *yaml.Node) (err error) {
		declarations, err = parseVolumes(n)
		return err
	})
	var networks []config.NetworkDeclaration
	c.each(root["networks"], "", &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}, func(n *yaml.Node) (err error) {
		networks, err = parseNetworks(n)
		return err
	})
	var pinned map[string]pinNote
	var project string
	if opts.PinVolumes {
		project = cmp.Or(opts.Project, stack, opts.Name)
		if project == "" {
			return none, ErrProjectRequired
		}
		if !ComposeProjectName.MatchString(project) {
			return none, fmt.Errorf("invalid Compose project name")
		}
		if pinned, err = pinVolumes(declarations, project); err != nil {
			c.add(err, "", "volumes", nil)
		}
	}
	svcs := root["services"]
	if svcs == nil || svcs.Kind != yaml.MappingNode || len(svcs.Content) == 0 {
		c.add(problem(svcs, "services must be a non-empty mapping"), "", "services", svcs)
		return failed()
	}
	services := make(map[string]service)
	lines := make(map[string]map[string]int)
	var order []string
	for i := 0; i < len(svcs.Content); i += 2 {
		key, node := svcs.Content[i], svcs.Content[i+1]
		if key.Tag != "!!str" || !serviceName.MatchString(key.Value) {
			c.add(problem(key, "invalid service name"), "", "services", nil)
			continue
		}
		if node.Kind == yaml.MappingNode {
			lines[key.Value] = keyLines(node)
			if !hasKey(node, "image") {
				// With build, the problem of build says what to do.
				if !hasKey(node, "build") {
					c.add(problem(key, "service has no image"), key.Value, "image", nil)
				}
				copied := *node
				copied.Content = append(slices.Clone(node.Content), scalar("image"), scalar(placeholderImage))
				node = &copied
			}
		}
		if opts.EnvFiles != nil && node.Kind == yaml.MappingNode {
			rest, refs, err := takeEnvFiles(node)
			if err != nil {
				c.add(err, key.Value, "env_file", nil)
			}
			for _, ref := range refs {
				ref.service = key.Value
				envRefs = append(envRefs, ref)
			}
			node = rest
		}
		order = append(order, key.Value)
		var s service
		c.each(node, key.Value, nil, func(n *yaml.Node) (err error) {
			s, err = parseService(n, declarations, networks, place)
			return err
		})
		services[key.Value] = s
	}
	checkReferences(c, services)
	read := readEnvFiles(c, envRefs, opts.EnvFiles)
	if len(c.found) > 0 {
		return failed()
	}
	values, secrets, err := useValues(order, services, envRefs, read, opts.Environment)
	if err != nil {
		return none, err
	}
	stack = cmp.Or(opts.Name, stack)
	if err := validateConverted(stack, services, declarations, networks); err != nil {
		return none, fmt.Errorf("compose: translated configuration failed Dill runtime validation")
	}
	recipe := render(recipeHead{schema, stack, opts.Engine, extensions, opts.Comments}, place, services, declarations, networks, pinned)
	if opts.VariablePrefix != "" {
		// Only the recipe's own expressions hold an unescaped quote like this.
		for _, read := range []string{`read("env:`, `read?("env:`} {
			recipe = bytes.ReplaceAll(recipe, []byte(read), []byte(read+opts.VariablePrefix))
		}
	}
	out := Result{Pkl: recipe, Variables: findVariables(services), Folders: relativeFolders(services), Project: project,
		EnvFiles: listEnvFiles(envRefs), Values: values}
	out.Notes, out.Volumes = comments(out.Pkl), pinnedNames(pinned, declarations)
	for _, name := range slices.Sorted(maps.Keys(services)) {
		out.Secrets = append(out.Secrets, findSecrets(name, services[name], lines[name])...)
	}
	out.Secrets = append(out.Secrets, secrets...)
	return out, nil
}

var topKeys = []string{"services", "version", "volumes", "networks", "name"}

func hasKey(n *yaml.Node, key string) bool {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return true
		}
	}
	return false
}

// Validate the translated values using the same normalizers as Dill. This does
// not evaluate the output schema or prove equivalence with Compose behavior.
func validateConverted(stack string, services map[string]service, declarations map[string]config.VolumeDeclaration, networks []config.NetworkDeclaration) error {
	cfg := &config.DillConfig{Name: stack, Services: make(map[string]*config.Service, len(services)), Volumes: declarations, Networks: networks}
	for name, s := range services {
		env := make(map[string]string, len(s.env))
		for k, v := range s.env {
			env[k] = sampleValue(v)
		}
		svc := &config.Service{Image: sampleValue(s.image), Environment: env, HealthCheck: s.health.runtimeConfig(), ContainerName: s.containerName, Conditions: map[string]config.DependencyCondition{}}
		s.fields.apply(svc)
		svc.Command, svc.Entrypoint, svc.User = samples(svc.Command), samples(svc.Entrypoint), sampleValue(svc.User)
		if svc.Labels != nil {
			labels := make(map[string]string, len(svc.Labels))
			for k, v := range svc.Labels {
				labels[k] = sampleValue(v)
			}
			svc.Labels = labels
		}
		svc.NetworkOwner = s.networkOwner
		svc.NetworkMode = s.networkMode
		svc.Networks = s.configNetworks()
		for _, edge := range s.deps {
			svc.DependsOn = append(svc.DependsOn, edge.service)
			svc.Conditions[edge.service] = edge.condition
			if edge.policy != (config.DependencyPolicy{}) {
				if svc.Policies == nil {
					svc.Policies = map[string]config.DependencyPolicy{}
				}
				svc.Policies[edge.service] = edge.policy
			}
		}
		for _, p := range s.ports {
			// Variable ports are checked when the recipe is evaluated.
			if hasVariable(p) {
				continue
			}
			raw, err := json.Marshal(portObject(p))
			if err != nil {
				return err
			}
			svc.Ports = append(svc.Ports, raw)
		}
		for _, m := range s.mounts {
			source := m.source
			if m.relative || m.variable {
				source = "/checked-when-evaluated"
			}
			cm := config.Mount{Type: "bind", Source: &source, Target: m.target, ReadOnly: m.readOnly, Propagation: m.propagation}
			if _, ok := declarations[source]; ok {
				cm = config.Mount{Type: "volume", Volume: &source, Target: m.target, ReadOnly: m.readOnly}
			}
			if m.tmpfs != nil {
				o := m.tmpfs
				cm = config.Mount{Type: "tmpfs", Target: m.target, Mode: o.Mode, Noexec: &o.NoExec, Nosuid: &o.NoSuid, Nodev: &o.NoDev}
				if o.Size > 0 {
					cm.Size = &o.Size
				}
			}
			raw, err := json.Marshal(cm)
			if err != nil {
				return err
			}
			svc.Mounts = append(svc.Mounts, raw)
		}
		cfg.Services[name] = svc
	}
	if err := config.BindVolumes(cfg); err != nil {
		return err
	}
	if err := config.BindNetworks(cfg); err != nil {
		return err
	}
	if err := config.BindNetworkOwners(cfg); err != nil {
		return err
	}
	return config.ValidateRuntime(cfg)
}

// checkNodes rejects duplicate keys, keys that are not strings, tags and deep
// or large node trees, as written. It records every one it finds, and reports
// whether the tree can be parsed. It does not follow aliases.
func checkNodes(c *collector, root *yaml.Node) bool {
	before, count := len(c.found), 0
	var walk func(n *yaml.Node, depth int) bool
	walk = func(n *yaml.Node, depth int) bool {
		count++
		if count > maxNodes || depth > maxDepth {
			c.add(problem(n, "YAML structure exceeds limits"), "", "", nil)
			return false
		}
		if strings.HasPrefix(n.Tag, "!") && !strings.HasPrefix(n.Tag, "!!") {
			c.add(problem(n, "YAML tags such as !reset are unsupported"), "", "", nil)
		}
		if n.Kind == yaml.MappingNode {
			seen := make(map[string]bool)
			for i := 0; i < len(n.Content); i += 2 {
				k := n.Content[i]
				switch {
				case k.Kind == yaml.ScalarNode && strings.Contains(k.Value, "$"):
					c.add(problem(k, "interpolation is not supported in mapping keys"), "", "", nil)
				case k.Kind != yaml.ScalarNode || k.Tag != "!!str" && !isMerge(k):
					c.add(problem(k, "mapping keys must be strings"), "", "", nil)
				case seen[k.Value]:
					c.add(problem(k, "duplicate mapping key"), "", "", nil)
				}
				seen[k.Value] = true
			}
		}
		for _, child := range n.Content {
			if !walk(child, depth+1) {
				return false
			}
		}
		return true
	}
	return walk(root, 0) && len(c.found) == before
}

func mapping(n *yaml.Node, label string, allowed ...string) (map[string]*yaml.Node, error) {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, problem(n, label+" must be a mapping")
	}
	accept := map[string]bool{}
	for _, k := range allowed {
		accept[k] = true
	}
	out := map[string]*yaml.Node{}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if !accept[k.Value] {
			return nil, problem(k, "unsupported "+label+" field")
		}
		out[k.Value] = v
	}
	return out, nil
}
func literal(n *yaml.Node, label string) (string, error) {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return "", problem(n, label+" must be an explicit string")
	}
	if strings.Contains(n.Value, "$") {
		return "", problem(n, label+" does not support $ or interpolation")
	}
	return n.Value, nil
}

// interpolated is literal for fields emitted as Pkl string expressions: Compose
// $$ escapes and ${VAR} forms are accepted (see interpolate.go) and the raw
// Compose text is kept for rendering.
func interpolated(n *yaml.Node, label string) (string, error) {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return "", problem(n, label+" must be an explicit string")
	}
	if err := checkTemplate(n.Value); err != nil {
		return "", problem(n, label+": "+strings.TrimPrefix(err.Error(), "invalid interpolation: "))
	}
	return n.Value, nil
}
func parseService(n *yaml.Node, declarations map[string]config.VolumeDeclaration, networks []config.NetworkDeclaration, place bindPlace) (service, error) {
	var s service
	m, err := mapping(n, "service", "image", "environment", "ports", "volumes", "depends_on", "healthcheck", "restart", "command", "entrypoint", "labels", "user", "network_mode", "networks", "container_name",
		"mem_limit", "mem_reservation", "cpus", "cpu_shares", "cpuset", "pids_limit", "init", "privileged", "cap_add", "devices",
		"read_only", "group_add", "platform", "working_dir", "extra_hosts", "logging", "tmpfs", "cap_drop", "security_opt", "pid", "hostname",
		"stop_signal", "stop_grace_period", "ulimits", "sysctls", "tty", "stdin_open", "shm_size", "dns", "dns_search", "dns_opt", "deploy", "gpus", "runtime")
	if err != nil {
		return s, err
	}
	if err := deployLimits(m); err != nil {
		return s, err
	}
	s.image, err = interpolated(m["image"], "image")
	if err != nil {
		return s, err
	}
	if strings.TrimSpace(s.image) == "" {
		return s, problem(m["image"], "image must not be empty")
	}
	if v := m["container_name"]; v != nil {
		if s.containerName, err = literal(v, "container_name"); err != nil {
			return s, err
		}
		if !serviceName.MatchString(s.containerName) {
			return s, problem(v, "invalid container_name")
		}
	}
	if v := m["network_mode"]; v != nil {
		mode, e := literal(v, "network mode")
		owner, ok := strings.CutPrefix(mode, "service:")
		switch {
		case e == nil && (mode == "host" || mode == "none"):
			s.networkMode = mode
		case e != nil || !ok || !serviceName.MatchString(owner):
			return s, problem(v, "network_mode: only host, none and service:<name> of a service in this file are supported")
		default:
			s.networkOwner = owner
		}
		s.modeNode = v
	}
	if s.networks, err = parseServiceNetworks(m["networks"], networks); err != nil {
		return s, err
	}
	// The engine refuses these on a container that joins another's namespace.
	for _, key := range []string{"hostname", "extra_hosts"} {
		if m[key] != nil && s.networkOwner != "" {
			return s, problem(m[key], key+" cannot be combined with a service network_mode")
		}
	}
	s.fields, err = parseServiceFields(m)
	s.rewrittenLabels = s.fields.rewritten
	if err != nil {
		return s, err
	}
	s.deps, err = parseDependencies(m["depends_on"])
	if err != nil {
		return s, err
	}
	// A consumer of a network is always recreated with its owner.
	for i, edge := range s.deps {
		if edge.restart && edge.service == s.networkOwner {
			s.deps[i].policy.OnReplace = "recreate"
		}
	}
	s.health, err = parseHealthcheck(m["healthcheck"])
	if err != nil {
		return s, err
	}
	if e := m["environment"]; e != nil {
		s.env, s.rewrittenEnv = map[string]string{}, map[string]bool{}
		switch e.Kind {
		case yaml.MappingNode:
			for i := 0; i < len(e.Content); i += 2 {
				k, v := e.Content[i], e.Content[i+1]
				if !envName.MatchString(k.Value) {
					return s, problem(k, "invalid environment variable name")
				}
				value, rewritten, err := composeText(v, "environment value")
				if err != nil {
					return s, err
				}
				s.env[k.Value], s.rewrittenEnv[k.Value] = value, rewritten
			}
		case yaml.SequenceNode:
			for _, item := range e.Content {
				k, v, err := splitPair(item, "environment entry")
				if err != nil {
					return s, err
				}
				if !envName.MatchString(k) {
					return s, problem(item, "invalid environment variable name")
				}
				if _, dup := s.env[k]; dup {
					return s, problem(item, "duplicate environment variable")
				}
				value, err := interpolated(v, "environment value")
				if err != nil {
					return s, err
				}
				s.env[k] = value
			}
		default:
			return s, problem(e, "environment must be a mapping of strings or a list of KEY=value strings")
		}
	}
	if c := s.fields.resources.gpuCapabilities; c != "" {
		if set, ok := s.env[gpuCapabilitiesEnv]; ok && set != c {
			return s, problem(m["gpus"], "capabilities and "+gpuCapabilitiesEnv+" differ")
		}
		if s.env == nil {
			s.env = map[string]string{}
		}
		s.env[gpuCapabilitiesEnv] = c
	}
	if ports := m["ports"]; ports != nil {
		if ports.Kind != yaml.SequenceNode {
			return s, problem(ports, "ports must be a list of quoted mappings")
		}
		for _, p := range ports.Content {
			v, err := interpolated(p, "port")
			if err != nil {
				return s, err
			}
			if err = checkPort(v); err != nil {
				return s, problem(p, "unsupported port mapping")
			}
			s.ports = append(s.ports, v)
		}
	}
	if s.networkOwner != "" {
		for _, key := range []string{"ports", "networks"} {
			if m[key] != nil {
				return s, problem(m[key], key+" cannot be combined with a service network_mode: the namespace belongs to the owner")
			}
		}
	}
	if s.networkMode != "" {
		if m["ports"] != nil {
			return s, problem(m["ports"], "ports cannot be published with network_mode "+s.networkMode)
		}
		if m["networks"] != nil {
			return s, problem(m["networks"], "networks cannot be combined with network_mode "+s.networkMode)
		}
		if m["hostname"] != nil && s.networkMode == "host" {
			return s, problem(m["hostname"], "hostname cannot be combined with network_mode host")
		}
	}
	if s.networkMode == "host" || s.networkOwner != "" {
		for _, key := range []string{"dns", "dns_search", "dns_opt"} {
			if m[key] != nil {
				return s, problem(m[key], key+" cannot be combined with a host or service network_mode")
			}
		}
		for name := range s.fields.runtime.sysctls {
			if strings.HasPrefix(name, "net.") {
				return s, problem(m["sysctls"], "net.* sysctls cannot be combined with a host or service network_mode")
			}
		}
	}
	if volumes := m["volumes"]; volumes != nil {
		if volumes.Kind != yaml.SequenceNode {
			return s, problem(volumes, "volumes must be a list of explicit bind mounts")
		}
		for _, v := range volumes.Content {
			if external, ok, err := parseVolumeMount(v, declarations); err != nil {
				return s, err
			} else if ok {
				s.mounts = append(s.mounts, external)
				continue
			}
			if v.Kind == yaml.ScalarNode {
				m, err := parseShortBind(v, place)
				if err != nil {
					return s, err
				}
				s.mounts = append(s.mounts, m)
				continue
			}
			fields, err := mapping(v, "mount", "type", "source", "target", "read_only", "bind")
			if err != nil {
				return s, err
			}
			kind, err := literal(fields["type"], "mount type")
			if err != nil || kind != "bind" {
				return s, problem(v, "only explicit bind mounts are supported")
			}
			// Compose defaults create_host_path to true, whereas Dill's engine
			// bind mounts do not create missing source directories. The long
			// form requires the explicit Compose setting that matches Dill's
			// behavior. The short form is accepted without it: a missing host
			// path makes Dill fail instead of creating an empty directory,
			// which is the safe direction.
			bind, err := mapping(fields["bind"], "bind options", "create_host_path", "propagation")
			if err != nil {
				return s, problem(v, "bind mounts require bind.create_host_path: false")
			}
			create := bind["create_host_path"]
			if create == nil || create.Kind != yaml.ScalarNode || create.Tag != "!!bool" || create.Value != "false" {
				return s, problem(cmp.Or(create, v), "bind.create_host_path must be false")
			}
			at := cmp.Or(fields["source"], v)
			if at.Kind != yaml.ScalarNode || at.Tag != "!!str" {
				return s, problem(at, "mount source must be an explicit string")
			}
			bind_, err := place.bindSource(at, at.Value)
			if err != nil {
				return s, err
			}
			dst, err := literal(cmp.Or(fields["target"], v), "mount target")
			if err != nil {
				return s, err
			}
			dst = trimTrailingSlashes(dst)
			if !path.IsAbs(dst) || path.Clean(dst) != dst {
				return s, problem(v, "bind paths must be canonical absolute paths")
			}
			ro := false
			if node := fields["read_only"]; node != nil {
				if node.Kind != yaml.ScalarNode || node.Tag != "!!bool" {
					return s, problem(node, "read_only must be a boolean")
				}
				ro, err = strconv.ParseBool(node.Value)
				if err != nil {
					return s, problem(node, "invalid boolean")
				}
			}
			propagation := ""
			if node := bind["propagation"]; node != nil {
				if propagation, err = parsePropagation(node); err != nil {
					return s, err
				}
			}
			bind_.target, bind_.readOnly, bind_.propagation = dst, ro, propagation
			s.mounts = append(s.mounts, bind_)
		}
	}
	if t := m["tmpfs"]; t != nil {
		entries, err := parseTmpfs(t)
		if err != nil {
			return s, err
		}
		for _, e := range entries {
			if slices.ContainsFunc(s.mounts, func(x mount) bool { return x.target == e.target }) {
				return s, problem(t, "tmpfs target collides with another mount")
			}
			opts := e.opts
			s.mounts = append(s.mounts, mount{target: e.target, tmpfs: &opts})
		}
	}
	return s, nil
}
func validatePort(p string) error {
	base := p
	if slash := strings.LastIndexByte(p, '/'); slash >= 0 {
		if p[slash+1:] != "tcp" && p[slash+1:] != "udp" {
			return fmt.Errorf("protocol")
		}
		base = p[:slash]
	}
	parts := strings.Split(base, ":")
	if len(parts) != 2 && len(parts) != 3 {
		return fmt.Errorf("parts")
	}
	if len(parts) == 3 {
		ip := net.ParseIP(parts[0])
		if ip == nil || ip.To4() == nil {
			return fmt.Errorf("host")
		}
		parts = parts[1:]
	}
	for _, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != part {
			return fmt.Errorf("port")
		}
	}
	raw, _ := json.Marshal(portObject(p))
	_, err := config.NormalizePorts([]json.RawMessage{raw})
	return err
}

// checkPort checks a short port. A part that reads variables stands for a
// number or an address that the recipe checks when it is evaluated.
func checkPort(value string) error {
	if !strings.Contains(value, "$") {
		return validatePort(value)
	}
	p, ok := parsePort(value)
	if !ok {
		return fmt.Errorf("form")
	}
	sample := func(s, stand string) string {
		if hasVariable(s) {
			return stand
		}
		return s
	}
	spec := sample(p.published, "1") + ":" + sample(p.target, "1") + "/" + p.protocol
	if p.host != "" {
		spec = sample(p.host, "127.0.0.1") + ":" + spec
	}
	return validatePort(spec)
}

// portObject converts a validated Compose short port, [host_ip:]published:target[/protocol].
func portObject(spec string) config.Port {
	port := config.Port{Protocol: "tcp"}
	base := spec
	if slash := strings.LastIndexByte(spec, '/'); slash >= 0 {
		port.Protocol = spec[slash+1:]
		base = spec[:slash]
	}
	parts := strings.Split(base, ":")
	if len(parts) == 3 {
		port.HostIP = &parts[0]
		parts = parts[1:]
	}
	published, _ := strconv.Atoi(parts[0])
	target, _ := strconv.Atoi(parts[1])
	port.Published, port.Target = &published, target
	return port
}

// writeComment writes one comment line of the recipe. It is the only place text
// of the Compose file goes into a comment: without control characters, none of
// it can end the line and be read as Pkl.
func writeComment(b *strings.Builder, indent, format string, args ...any) {
	text := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, fmt.Sprintf(format, args...))
	b.WriteString(indent + "// " + text + "\n")
}

func pklString(s string) string { return `"` + pklEscape(s) + `"` }

type recipeHead struct {
	schema, stack, engine string
	extensions            bool
	comments              []string
}

func render(head recipeHead, place bindPlace, services map[string]service, declarations map[string]config.VolumeDeclaration, networks []config.NetworkDeclaration, pinned map[string]pinNote) []byte {
	var b strings.Builder
	schema, stack, engine := head.schema, head.stack, head.engine
	fmt.Fprintf(&b, "amends %s\n\nconfig {\n", pklString(schema))
	if head.extensions {
		b.WriteString("  // The x- blocks of the Compose file are left out. What services took from them is written out.\n")
	}
	if stack != "" {
		fmt.Fprintf(&b, "  name = %s\n", pklString(stack))
	}
	if engine != "" {
		fmt.Fprintf(&b, "  engine = %s\n", pklString(engine))
	}
	for _, comment := range head.comments {
		// Each is one note: it ends with a full stop, as comments() expects.
		writeComment(&b, "  ", "%s.", strings.TrimSuffix(comment, "."))
	}
	b.WriteString("  services {\n")
	names := make([]string, 0, len(services))
	for n := range services {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		s := services[name]
		fmt.Fprintf(&b, "    [%s] {\n      image = %s\n", pklString(name), pklValue(s.image))
		if s.containerName != "" {
			fmt.Fprintf(&b, "      containerName = %s\n", pklString(s.containerName))
		}
		if len(s.deps) > 0 {
			b.WriteString("      dependsOn {\n")
			for _, edge := range s.deps {
				if edge.restart {
					b.WriteString("        // Compose restart: true also restarts this service on `docker compose restart` of\n" +
						"        // the dependency; Dill only acts when up replaces the dependency.\n")
				}
				fmt.Fprintf(&b, "        new Dependency { service = %s; condition = %s", pklString(edge.service), pklString(string(edge.condition)))
				if edge.policy.Optional {
					b.WriteString("; required = false")
				}
				if edge.policy.OnReplace != "" {
					fmt.Fprintf(&b, "; onReplace = %s", pklString(edge.policy.OnReplace))
				}
				b.WriteString(" }\n")
			}
			b.WriteString("      }\n")
		}
		s.health.render(&b, name)
		for _, key := range slices.Sorted(maps.Keys(s.rewrittenLabels)) {
			if s.rewrittenLabels[key] {
				rewrittenNote(&b, name, "label "+key)
			}
		}
		s.fields.render(&b)
		renderNetworkAttachments(&b, s.networks)
		if s.networkMode != "" {
			fmt.Fprintf(&b, "      networkMode = %s\n", pklString(s.networkMode))
		}
		if s.networkOwner != "" {
			fmt.Fprintf(&b, "      networkOwner = %s\n", pklString(s.networkOwner))
		}
		if len(s.env) > 0 {
			b.WriteString("      environment {\n")
			keys := make([]string, 0, len(s.env))
			for k := range s.env {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if s.rewrittenEnv[k] {
					rewrittenNote(&b, name, "environment "+k)
				}
				if variable := s.renamed[k]; variable != "" {
					writeComment(&b, "        ", "%s: %s reads the variable %s.", name, k, variable)
				}
				fmt.Fprintf(&b, "        [%s] = %s\n", pklString(k), pklValue(s.env[k]))
			}
			b.WriteString("      }\n")
		}
		if len(s.ports) > 0 {
			b.WriteString("      ports {\n")
			for _, p := range s.ports {
				if spec, ok := parsePort(p); ok && spec.variable() {
					spec.render(&b)
					continue
				}
				port := portObject(p)
				fmt.Fprintf(&b, "        new Port { target = %d; published = %d", port.Target, *port.Published)
				if port.HostIP != nil {
					fmt.Fprintf(&b, "; hostIp = %s", pklString(*port.HostIP))
				}
				if port.Protocol != "tcp" {
					fmt.Fprintf(&b, "; protocol = %s", pklString(port.Protocol))
				}
				b.WriteString(" }\n")
			}
			b.WriteString("      }\n")
		}
		if len(s.mounts) > 0 {
			b.WriteString("      mounts {\n")
			for _, m := range s.mounts {
				if m.tmpfs != nil {
					renderTmpfsMount(&b, m.target, *m.tmpfs)
				} else if _, ok := declarations[m.source]; ok {
					fmt.Fprintf(&b, "        new VolumeMount { volume = %s; target = %s; readOnly = %t }\n", pklString(m.source), pklString(m.target), m.readOnly)
				} else {
					if m.note != "" {
						writeComment(&b, "        ", "%s: %s", name, m.note)
					}
					fmt.Fprintf(&b, "        new BindMount { source = %s; target = %s; readOnly = %t%s }\n", place.sourcePkl(m), pklString(m.target), m.readOnly, propagationPkl(m.propagation))
				}
			}
			b.WriteString("      }\n")
		}
		b.WriteString("    }\n")
	}
	b.WriteString("  }\n")
	renderNetworkDeclarations(&b, networks)
	if len(declarations) > 0 {
		b.WriteString("  volumes {\n")
		volumeNames := make([]string, 0, len(declarations))
		for n := range declarations {
			volumeNames = append(volumeNames, n)
		}
		sort.Strings(volumeNames)
		for _, n := range volumeNames {
			d := declarations[n]
			if note, ok := pinned[n]; ok {
				note.render(&b)
			}
			renderVolume(&b, n, d)
		}
		b.WriteString("  }\n")
	}
	b.WriteString("}\n")
	return []byte(b.String())
}

func rewrittenNote(b *strings.Builder, service, what string) {
	// The key is from the file, so it may not end the comment's line.
	what = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, what)
	writeComment(b, "        ", "%s %s: Compose passes this number or true/false written differently than the file, as here.", service, what)
}

func renderVolume(b *strings.Builder, key string, d config.VolumeDeclaration) {
	if d.Ownership == config.VolumeManaged && d.Name == "" && d.Driver == "" && len(d.DriverOptions)+len(d.Labels) == 0 {
		fmt.Fprintf(b, "    [%s] {}\n", pklString(key))
		return
	}
	fmt.Fprintf(b, "    [%s] {\n", pklString(key))
	if d.Ownership == config.VolumeExternal {
		b.WriteString("      ownership = \"external\"\n")
	}
	if d.Name != "" {
		fmt.Fprintf(b, "      name = %s\n", pklString(d.Name))
	}
	if d.Driver != "" {
		fmt.Fprintf(b, "      driver = %s\n", pklString(d.Driver))
	}
	for _, m := range []struct {
		name string
		vals map[string]string
	}{{"driverOptions", d.DriverOptions}, {"labels", d.Labels}} {
		if len(m.vals) == 0 {
			continue
		}
		fmt.Fprintf(b, "      %s {\n", m.name)
		keys := make([]string, 0, len(m.vals))
		for k := range m.vals {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(b, "        [%s] = %s\n", pklString(k), pklString(m.vals[k]))
		}
		b.WriteString("      }\n")
	}
	b.WriteString("    }\n")
}
