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
	ports         []portSpec
	mounts        []mount
	notes         []string // said above the service's settings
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
	relabel        string               // bind mounts only: shared, private or none
	tmpfs          *config.TmpfsOptions // set for tmpfs mounts, which have no source
	variable       bool                 // the source reads variables
	relative       bool                 // the source is written relative to the recipe
	note           string               // said above the mount in the recipe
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

	// grants are the secrets mounted into each service, by name. Compose's own
	// are not converted: they are for the Quadlet reader.
	grants map[string][]grant
}

// ComposeProjectName matches the names Compose accepts for a project.
var ComposeProjectName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

var (
	// ErrProjectRequired reports --pin-volumes without a project name.
	ErrProjectRequired = errors.New("pinning volumes requires the Compose project name: pass --compose-project or set a top-level name")
	ErrProject         = errors.New("invalid Compose project name")
	ErrFolder          = errors.New("the Compose folder must be a plain absolute path")
	ErrDocuments       = errors.New("compose must contain exactly one YAML document")
)

// ConvertWithOptions reads a single Compose YAML document and generates a Pkl
// module. Unsupported or ambiguous features fail rather than being silently
// omitted. schema is the explicitly selected Pkl amends URI/path. No imports are
// fetched, and no engine is asked: pinned names are computed with Compose's
// naming rule, not inspected.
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
		return none, ErrProject
	}
	if opts.Name != "" && !serviceName.MatchString(opts.Name) {
		return none, fmt.Errorf("invalid stack name")
	}
	if opts.Engine != "" && opts.Engine != "docker" && opts.Engine != "podman" {
		return none, fmt.Errorf("engine must be docker or podman")
	}
	if opts.ProjectDir != "" && (!path.IsAbs(opts.ProjectDir) || path.Clean(opts.ProjectDir) != opts.ProjectDir || strings.ContainsAny(opts.ProjectDir, "$\\:\r\n\x00")) {
		return none, ErrFolder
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
		return none, ErrDocuments
	}
	if len(doc.Content) != 1 {
		return none, fmt.Errorf("compose document must be a mapping")
	}
	return convertDocument(doc.Content[0], schema, opts, place)
}

// convertDocument converts the document of a Compose file, or the one that says
// what a set of Quadlet files says.
func convertDocument(top *yaml.Node, schema string, opts Options, place bindPlace) (Result, error) {
	var none Result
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
	if !checkNodes(c, top) {
		return failed()
	}
	top, err := (&expander{}).expand(top, 0)
	if err != nil {
		c.add(err, "", "", nil)
		return failed()
	}
	extensions := removeExtensions(top)
	top, notes := leftOfFile.takeOut(top, "")
	var root map[string]*yaml.Node
	c.each(top, "", nil, func(n *yaml.Node) (err error) {
		root, err = mapping(n, "compose", topKeys...)
		return err
	})
	if root == nil {
		return failed()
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
			return none, ErrProject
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
		node, left := leftOfService.takeOut(node, "")
		var s service
		c.each(node, key.Value, nil, func(n *yaml.Node) (err error) {
			s, err = parseService(n, declarations, networks, place)
			return err
		})
		s.notes = append(left, s.notes...)
		services[key.Value] = s
	}
	checkReferences(c, services)
	read := readEnvFiles(c, envRefs, opts.EnvFiles)
	if len(c.found) > 0 {
		return failed()
	}
	names := spellVariables(findVariables(services))
	values, secrets, err := useValues(order, services, names, envRefs, read, opts.Environment)
	if err != nil {
		return none, err
	}
	stack = cmp.Or(opts.Name, stack)
	if err := validateConverted(stack, services, declarations, networks); err != nil {
		return none, fmt.Errorf("compose: translated configuration failed Dill runtime validation")
	}
	notes = append(notes, opts.Comments...)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if names[name] != name {
			notes = append(notes, fmt.Sprintf("The variable %s of the Compose file is %s here", name, names[name]))
		}
	}
	text := render(recipeHead{schema, stack, opts.Engine, extensions, notes}, &recipe{place: place, names: names},
		services, declarations, networks, pinned, opts.grants)
	variables := findVariables(services)
	for i, v := range variables {
		variables[i].Name = cmp.Or(names[v.Name], v.Name)
	}
	slices.SortFunc(variables, func(a, b Variable) int { return strings.Compare(a.Name, b.Name) })
	out := Result{Pkl: text, Variables: variables, Folders: relativeFolders(services), Project: project,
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
			if p.variable() {
				continue
			}
			raw, err := json.Marshal(p.object())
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
			cm := config.Mount{Type: "bind", Source: &source, Target: m.target, ReadOnly: m.readOnly, Propagation: m.propagation, Relabel: m.relabel}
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

// containerPath reads a path of the container, in which $$ stands for a $. It is
// false for one that reads a variable.
func containerPath(s string) (string, bool) {
	return strings.ReplaceAll(s, "$$", "$"), !strings.Contains(strings.ReplaceAll(s, "$$", ""), "$")
}

// unescaped is literal for such a path.
func unescaped(n *yaml.Node, label string) (string, error) {
	if n != nil && strings.Contains(n.Value, "$$") {
		if s, ok := containerPath(n.Value); ok {
			return s, nil
		}
	}
	return literal(n, label)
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
	m, err := mapping(n, "service", "image", "environment", "ports", "volumes", "depends_on", "links", "healthcheck", "restart", "command", "entrypoint", "labels", "user", "network_mode", "networks", "container_name",
		"mem_limit", "mem_reservation", "cpus", "cpu_shares", "cpuset", "pids_limit", "init", "privileged", "cap_add", "devices",
		"read_only", "group_add", "platform", "working_dir", "extra_hosts", "logging", "tmpfs", "cap_drop", "security_opt", "pid", "hostname",
		"stop_signal", "stop_grace_period", "ulimits", "sysctls", "tty", "stdin_open", "shm_size", "dns", "dns_search", "dns_opt", "deploy", "gpus", "runtime")
	if err != nil {
		return s, err
	}
	if err := deployLimits(m); err != nil {
		return s, err
	}
	s.leaveOutLogging(m)
	if err := s.readImage(m); err != nil {
		return s, err
	}
	if err := s.readNetwork(m, networks); err != nil {
		return s, err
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
	if err := s.addLinks(m["links"]); err != nil {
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
	if err := s.readEnvironment(m); err != nil {
		return s, err
	}
	if ports := m["ports"]; ports != nil {
		if ports.Kind != yaml.SequenceNode {
			return s, problem(ports, "ports must be a list")
		}
		for _, p := range ports.Content {
			specs, err := parsePorts(p)
			if err != nil {
				return s, err
			}
			s.ports = append(s.ports, specs...)
		}
	}
	if err := s.checkNetworkMode(m); err != nil {
		return s, err
	}
	return s, s.readMounts(m, declarations, place)
}

// leaveOutLogging drops a logging driver Dill does not have, and says so.
func (s *service) leaveOutLogging(m map[string]*yaml.Node) {
	if n := m["logging"]; n != nil {
		logging, _ := mapping(n, "logging", "driver", "options")
		if driver := logging["driver"]; driver != nil && driver.Tag == "!!str" && !slices.Contains(config.LoggingDrivers, driver.Value) {
			s.notes = append(s.notes, fmt.Sprintf("logging on line %d is left out: Dill does not have its driver, so the engine's own is used.", n.Line))
			delete(m, "logging")
		}
	}
}

func (s *service) readImage(m map[string]*yaml.Node) (err error) {
	if s.image, err = interpolated(m["image"], "image"); err != nil {
		return err
	}
	if strings.TrimSpace(s.image) == "" {
		return problem(m["image"], "image must not be empty")
	}
	if v := m["container_name"]; v != nil {
		if s.containerName, err = literal(v, "container_name"); err != nil {
			return err
		}
		if !serviceName.MatchString(s.containerName) {
			return problem(v, "invalid container_name")
		}
	}
	return nil
}

func (s *service) readNetwork(m map[string]*yaml.Node, networks []config.NetworkDeclaration) (err error) {
	if v := m["network_mode"]; v != nil {
		mode, e := literal(v, "network mode")
		owner, ok := strings.CutPrefix(mode, "service:")
		switch {
		case e == nil && (mode == "host" || mode == "none"):
			s.networkMode = mode
		case e != nil || !ok || !serviceName.MatchString(owner):
			return problem(v, "network_mode: only host, none and service:<name> of a service in this file are supported")
		default:
			s.networkOwner = owner
		}
		s.modeNode = v
	}
	if s.networks, err = parseServiceNetworks(m["networks"], networks); err != nil {
		return err
	}
	// The engine refuses these on a container that joins another's namespace.
	for _, key := range []string{"hostname", "extra_hosts"} {
		if m[key] != nil && s.networkOwner != "" {
			return problem(m[key], key+" cannot be combined with a service network_mode")
		}
	}
	return nil
}

// checkNetworkMode refuses what the engines do not take with a network mode.
func (s *service) checkNetworkMode(m map[string]*yaml.Node) error {
	if s.networkOwner != "" {
		for _, key := range []string{"ports", "networks"} {
			if m[key] != nil {
				return problem(m[key], key+" cannot be combined with a service network_mode: the namespace belongs to the owner")
			}
		}
	}
	if s.networkMode != "" {
		if m["ports"] != nil {
			return problem(m["ports"], "ports cannot be published with network_mode "+s.networkMode)
		}
		if m["networks"] != nil {
			return problem(m["networks"], "networks cannot be combined with network_mode "+s.networkMode)
		}
		if m["hostname"] != nil && s.networkMode == "host" {
			return problem(m["hostname"], "hostname cannot be combined with network_mode host")
		}
	}
	if s.networkMode == "host" || s.networkOwner != "" {
		for _, key := range []string{"dns", "dns_search", "dns_opt"} {
			if m[key] != nil {
				return problem(m[key], key+" cannot be combined with a host or service network_mode")
			}
		}
		for name := range s.fields.runtime.sysctls {
			if strings.HasPrefix(name, "net.") {
				return problem(m["sysctls"], "net.* sysctls cannot be combined with a host or service network_mode")
			}
		}
	}
	return nil
}

func (s *service) readEnvironment(m map[string]*yaml.Node) (err error) {
	if e := m["environment"]; e != nil {
		s.env, s.rewrittenEnv = map[string]string{}, map[string]bool{}
		switch e.Kind {
		case yaml.MappingNode:
			for i := 0; i < len(e.Content); i += 2 {
				k, v := e.Content[i], e.Content[i+1]
				if !envName.MatchString(k.Value) {
					return problem(k, "invalid environment variable name")
				}
				value, rewritten := "${"+k.Value+"}", false // no value: Compose takes it from its own environment
				if v.Tag != "!!null" {
					if value, rewritten, err = composeText(v, "environment value"); err != nil {
						return err
					}
				}
				s.env[k.Value], s.rewrittenEnv[k.Value] = value, rewritten
			}
		case yaml.SequenceNode:
			for _, item := range e.Content {
				if item.Tag == "!!str" && !strings.ContainsAny(item.Value, "=$") {
					// Compose takes it from its own environment.
					named := *item
					named.Value += "=${" + item.Value + "}"
					item = &named
				}
				k, v, err := splitPair(item, "environment entry")
				if err != nil {
					return err
				}
				if !envName.MatchString(k) {
					return problem(item, "invalid environment variable name")
				}
				if _, dup := s.env[k]; dup {
					return problem(item, "duplicate environment variable")
				}
				value, err := interpolated(v, "environment value")
				if err != nil {
					return err
				}
				s.env[k] = value
			}
		default:
			return problem(e, "environment must be a mapping of strings or a list of KEY=value strings")
		}
	}
	if c := s.fields.resources.gpuCapabilities; c != "" {
		if set, ok := s.env[gpuCapabilitiesEnv]; ok && set != c {
			return problem(m["gpus"], "capabilities and "+gpuCapabilitiesEnv+" differ")
		}
		if s.env == nil {
			s.env = map[string]string{}
		}
		s.env[gpuCapabilitiesEnv] = c
	}
	return nil
}

func (s *service) readMounts(m map[string]*yaml.Node, declarations map[string]config.VolumeDeclaration, place bindPlace) error {
	if volumes := m["volumes"]; volumes != nil {
		if volumes.Kind != yaml.SequenceNode {
			return problem(volumes, "volumes must be a list of explicit bind mounts")
		}
		for _, v := range volumes.Content {
			if external, ok, err := parseVolumeMount(v, declarations); err != nil {
				return err
			} else if ok {
				s.mounts = append(s.mounts, external)
				continue
			}
			if v.Kind == yaml.ScalarNode {
				m, err := parseShortBind(v, place)
				if err != nil {
					return err
				}
				s.mounts = append(s.mounts, m)
				continue
			}
			bind, err := parseLongBind(v, place)
			if err != nil {
				return err
			}
			s.mounts = append(s.mounts, bind)
		}
	}
	if t := m["tmpfs"]; t != nil {
		entries, err := parseTmpfs(t)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if slices.ContainsFunc(s.mounts, func(x mount) bool { return x.target == e.target }) {
				return problem(t, "tmpfs target collides with another mount")
			}
			opts := e.opts
			s.mounts = append(s.mounts, mount{target: e.target, tmpfs: &opts})
		}
	}
	return nil
}

func parseLongBind(v *yaml.Node, place bindPlace) (mount, error) {
	fields, err := mapping(v, "mount", "type", "source", "target", "read_only", "bind")
	if err != nil {
		return mount{}, err
	}
	kind, err := literal(fields["type"], "mount type")
	if err != nil || kind != "bind" {
		return mount{}, problem(v, "only explicit bind mounts are supported")
	}
	// Compose creates a missing source unless create_host_path is false.
	// Dill fails instead, which is the safe direction, so either value
	// is accepted, as the short form is.
	var bind map[string]*yaml.Node
	if fields["bind"] != nil {
		if bind, err = mapping(fields["bind"], "bind options", "create_host_path", "propagation", "selinux"); err != nil {
			return mount{}, err
		}
		if create := bind["create_host_path"]; create != nil && create.Tag != "!!bool" {
			return mount{}, problem(create, "bind.create_host_path must be true or false")
		}
	}
	at := cmp.Or(fields["source"], v)
	if at.Kind != yaml.ScalarNode || at.Tag != "!!str" {
		return mount{}, problem(at, "mount source must be an explicit string")
	}
	out, err := place.bindSource(at, at.Value)
	if err != nil {
		return mount{}, err
	}
	dst, err := unescaped(cmp.Or(fields["target"], v), "mount target")
	if err != nil {
		return mount{}, err
	}
	dst = trimTrailingSlashes(dst)
	if !path.IsAbs(dst) || path.Clean(dst) != dst {
		return mount{}, problem(v, "bind paths must be canonical absolute paths")
	}
	ro := false
	if node := fields["read_only"]; node != nil {
		if node.Kind != yaml.ScalarNode || node.Tag != "!!bool" {
			return mount{}, problem(node, "read_only must be a boolean")
		}
		ro, err = strconv.ParseBool(node.Value)
		if err != nil {
			return mount{}, problem(node, "invalid boolean")
		}
	}
	propagation := ""
	if node := bind["propagation"]; node != nil {
		if propagation, err = parsePropagation(node); err != nil {
			return mount{}, err
		}
	}
	out.target, out.readOnly, out.propagation = dst, ro, propagation
	if node := bind["selinux"]; node != nil {
		label := config.RelabelOf(node.Value)
		if label == "" {
			return mount{}, problem(node, "bind.selinux must be z or Z")
		}
		out.setRelabel(label)
	}
	return out, nil
}

func pklString(s string) string { return `"` + pklEscape(s) + `"` }

type recipeHead struct {
	schema, stack, engine string
	extensions            bool
	comments              []string
}

// render writes the recipe: what has a name is an entry under it, and what Dill
// does by itself is left out.
func render(head recipeHead, r *recipe, services map[string]service, declarations map[string]config.VolumeDeclaration, networks []config.NetworkDeclaration, pinned map[string]pinNote, grants map[string][]grant) []byte {
	var body []line
	if head.stack != "" {
		body = append(body, setString("name", head.stack))
	}
	if head.engine != "" {
		body = append(body, setString("engine", head.engine))
	}
	var secrets []string
	for _, granted := range grants {
		for _, g := range granted {
			secrets = append(secrets, g.name)
		}
	}
	if slices.Sort(secrets); len(secrets) > 0 {
		body = append(body, list("secrets", slices.Compact(secrets)))
	}
	section := open("services")
	if head.extensions {
		section.note("The x- blocks of the Compose file are left out. What services took from them is written out.")
	}
	for _, comment := range head.comments {
		// Each is one note: it ends with a full stop, as comments() expects.
		section.note("%s.", strings.TrimSuffix(comment, "."))
	}
	for _, name := range slices.Sorted(maps.Keys(services)) {
		section.body = append(section.body, r.service(name, services[name], declarations, grants[name]))
	}
	body = append(body, section)
	if len(networks) > 0 {
		body = append(body, networkLines(networks))
	}
	if len(declarations) > 0 {
		volumes := open("volumes")
		for _, name := range slices.Sorted(maps.Keys(declarations)) {
			volume := volumeLine(name, declarations[name])
			if note, ok := pinned[name]; ok {
				note.add(&volume)
			}
			volumes.body = append(volumes.body, volume)
		}
		body = append(body, volumes)
	}

	var p printer
	p.put(0, "amends "+pklString(head.schema))
	p.WriteByte('\n')
	declared := r.declarations()
	if r.helped {
		p.put(0, "import \"dill:helpers\" as dill")
		p.WriteByte('\n')
	}
	for _, d := range declared {
		p.put(0, d)
		p.WriteByte('\n')
	}
	for _, l := range body {
		p.line(0, l)
	}
	return []byte(p.String())
}

func (r *recipe) service(name string, s service, declarations map[string]config.VolumeDeclaration, grants []grant) line {
	out := open(key(name))
	add := func(l ...line) { out.body = append(out.body, l...) }
	image := set("image", r.value(s.image))
	for _, note := range s.notes {
		image.note("%s: %s", name, note)
	}
	add(image)
	if s.containerName != "" {
		add(setString("containerName", s.containerName))
	}
	add(restartLines(s.fields.restart, s.fields.restartRetries)...)
	if len(s.deps) > 0 {
		add(dependencyLines(s.deps))
	}
	add(s.fields.lines(r)...)
	if len(s.networks) > 0 {
		add(attachmentLines(s.networks))
	}
	if s.networkMode != "" {
		add(setString("network", s.networkMode))
	}
	if s.networkOwner != "" {
		add(short("network", setString("service", s.networkOwner)))
	}
	if len(s.env) > 0 {
		environment := open("environment")
		for _, k := range slices.Sorted(maps.Keys(s.env)) {
			entry := set(key(k), r.value(s.env[k]))
			if s.rewrittenEnv[k] {
				rewrittenNote(&entry, name, "environment "+k)
			}
			if variable := s.renamed[k]; variable != "" {
				entry.note("%s: %s reads the variable %s.", name, k, variable)
			}
			environment.body = append(environment.body, entry)
		}
		add(environment)
	}
	if len(s.ports) > 0 {
		ports, names := open("ports"), portNames(s.ports)
		for i, p := range s.ports {
			ports.body = append(ports.body, p.line(r, names[i]))
		}
		add(ports)
	}
	if len(s.mounts) > 0 {
		mounts := open("mounts")
		for _, m := range s.mounts {
			entry := r.mount(m, declarations)
			if m.note != "" {
				entry.note("%s: %s", name, m.note)
			}
			mounts.body = append(mounts.body, entry)
		}
		add(mounts)
	}
	if len(grants) > 0 {
		secrets := open("secrets")
		for _, g := range grants {
			secrets.body = append(secrets.body, g.line())
		}
		add(secrets)
	}
	add(s.health.lines(r, name)...)
	if len(s.fields.labels) > 0 {
		labels := open("labels")
		for _, k := range slices.Sorted(maps.Keys(s.fields.labels)) {
			entry := set(key(k), r.value(s.fields.labels[k]))
			if s.fields.rewritten[k] {
				rewrittenNote(&entry, name, "label "+k)
			}
			labels.body = append(labels.body, entry)
		}
		add(labels)
	}
	return out
}

// restartLines writes the restart policy. Compose does not restart what says
// nothing, where Dill does.
func restartLines(policy string, retries *int) []line {
	var out []line
	if policy != "unless-stopped" {
		out = append(out, setString("restart", cmp.Or(policy, "no")))
	}
	if retries != nil {
		out = append(out, set("restartRetries", atom(strconv.Itoa(*retries))))
	}
	return out
}

// grant is a secret mounted into a service as a file. Its target is empty where
// it is /run/secrets/<name>, and its mode 0 where it is read by its owner only.
type grant struct {
	name, target   string
	uid, gid, mode int
}

func (g grant) line() line {
	out := short(key(g.name))
	if g.target != "" && g.target != "/run/secrets/"+g.name {
		out.body = append(out.body, setString("target", g.target))
	}
	if g.uid != 0 {
		out.body = append(out.body, set("uid", atom(strconv.Itoa(g.uid))))
	}
	if g.gid != 0 {
		out.body = append(out.body, set("gid", atom(strconv.Itoa(g.gid))))
	}
	if g.mode != 0 && g.mode != 0o400 {
		out.body = append(out.body, set("mode", atom(fmt.Sprintf("0o%o", g.mode))))
	}
	return out
}

func rewrittenNote(l *line, service, what string) {
	// The key is from the file, so it may not end the comment's line.
	what = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, what)
	l.note("%s %s: Compose passes this number or true/false written differently than the file, as here.", service, what)
}

func volumeLine(name string, d config.VolumeDeclaration) line {
	out := short(key(name))
	if d.Ownership == config.VolumeExternal {
		out.body = append(out.body, setString("ownership", "external"))
	}
	if d.Name != "" {
		out.body = append(out.body, setString("engineName", d.Name))
	}
	if d.Driver != "" {
		out.body = append(out.body, setString("driver", d.Driver))
	}
	for _, m := range []struct {
		name string
		vals map[string]string
	}{{"driverOptions", d.DriverOptions}, {"labels", d.Labels}} {
		if len(m.vals) == 0 {
			continue
		}
		entries := open(m.name)
		for _, k := range slices.Sorted(maps.Keys(m.vals)) {
			entries.body = append(entries.body, setString(key(k), m.vals[k]))
		}
		out.body = append(out.body, entries)
	}
	return out
}
