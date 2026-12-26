package importer

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/umayr/brine/dill/internal/config"
	"gopkg.in/yaml.v3"
)

// Quadlet files are read into the Compose document that says the same, and the
// Compose conversion writes the recipe from it. What a file says that the
// document cannot is named in the recipe's comments, or is a problem where
// leaving it out could lose data, open a container up or change what it runs.

// ErrQuadletInvalid reports files that convert to a recipe Dill does not take.
var ErrQuadletInvalid = errors.New("quadlet: translated configuration failed Dill runtime validation")

// origin is the line of a file that a node of the document came from. A node
// holds its number as its line, which is how a problem of the Compose
// conversion is put back where it was written.
type origin struct {
	file, key string
	line      int
}

type quadlet struct {
	opts    Options
	units   []*unitFile
	byName  map[string]*unitFile // by file name and by systemd unit name
	others  map[string]string    // files that are not units, by name or path
	notes   []string
	said    map[string]bool
	found   Problems
	origins []origin

	// The services of the document by file name, and the rest of it.
	services          map[string]*yaml.Node
	containers        []*unitFile
	volumes, networks *yaml.Node
	volumeKeys        map[string]string // of a .volume file or a volume's name
	pinned            []string

	envValues map[string]map[string]string
	envFiles  []EnvFile
	secrets   []Secret
	variables map[string]string // of secrets given as environment, to the secret
	mounted   []mountedSecret
	lacks     []string
}

// ConvertQuadlet converts a set of Quadlet files into a recipe. It reads only
// what it is given and runs nothing. PinVolumes says the units run now: the
// recipe then uses their volumes, networks and container names as they are.
// ProjectDir is the folder of the files on the host, for those whose name is not
// a full path. EnvFiles holds the files EnvironmentFile names that are not in
// the set.
func ConvertQuadlet(files []QuadletFile, schema string, opts Options) (Result, error) {
	var none Result
	if opts.Name != "" && !serviceName.MatchString(opts.Name) {
		return none, fmt.Errorf("invalid stack name")
	}
	if opts.Engine != "" && opts.Engine != "docker" && opts.Engine != "podman" {
		return none, fmt.Errorf("engine must be docker or podman")
	}
	if dir := opts.ProjectDir; dir != "" && (!path.IsAbs(dir) || path.Clean(dir) != dir || strings.ContainsAny(dir, "$\\:\r\n\x00")) {
		return none, ErrFolder
	}
	if schema == "" || !utf8.ValidString(schema) || strings.ContainsAny(schema, "\r\n\x00") {
		return none, fmt.Errorf("invalid schema path")
	}
	size := 0
	for _, f := range files {
		size += len(f.Name) + len(f.Text)
		if !utf8.ValidString(f.Name) || !utf8.ValidString(f.Text) {
			return none, fmt.Errorf("quadlet input is not UTF-8")
		}
	}
	for _, text := range opts.EnvFiles {
		size += len(text)
	}
	if size > MaxInputBytes {
		return none, fmt.Errorf("quadlet input exceeds size limit")
	}
	if len(files) > MaxQuadletFiles {
		return none, fmt.Errorf("quadlet input has more than %d files", MaxQuadletFiles)
	}
	q := &quadlet{opts: opts, byName: map[string]*unitFile{}, others: map[string]string{}, said: map[string]bool{},
		services: map[string]*yaml.Node{}, volumeKeys: map[string]string{}, envValues: map[string]map[string]string{}, variables: map[string]string{}}
	q.volumes, q.networks = q.mapNode(0), q.mapNode(0)
	q.read(files)
	q.declare()
	for _, u := range q.containers {
		q.container(u)
	}
	for _, name := range slices.Sorted(maps.Keys(q.others)) {
		if !q.said["env "+path.Base(name)] {
			q.notes = append(q.notes, name+" is left out: no EnvironmentFile= names it.")
		}
	}
	q.pods()
	q.dependencies()
	return q.convert(schema)
}

func (q *quadlet) once(key, note string) {
	if !q.said[key] {
		q.said[key] = true
		q.notes = append(q.notes, note)
	}
}

// leftOut names a key that the recipe goes without.
func (q *quadlet) leftOut(u *unitFile, e unitEntry, why string) {
	q.once(u.name+" "+strconv.Itoa(e.line), fmt.Sprintf("%s: %s on line %d is left out: %s.", u.name, e.key, e.line, why))
}

func (q *quadlet) problem(u *unitFile, line int, key, message, advice string) {
	if len(q.found) >= MaxProblems {
		return
	}
	p := &Problem{Quadlet: true, Line: line, Field: key, Message: message, Advice: advice}
	if u != nil {
		p.File = u.name
		if u.kind == "container" {
			p.Service = u.base
		}
	}
	// A pod's settings are read once for every container in it.
	if !slices.ContainsFunc(q.found, func(o *Problem) bool { return o.File == p.File && o.Line == line && o.Message == message }) {
		q.found = append(q.found, p)
	}
}

// read sorts the files into units and the rest.
func (q *quadlet) read(files []QuadletFile) {
	for _, f := range files {
		u := newUnitFile(f, q.opts.ProjectDir)
		dropIn := strings.HasSuffix(path.Base(path.Dir(f.Name)), ".d") || u.kind == "d" || u.kind == "conf"
		switch {
		case f.Name == "":
			// One file alone need not be named: its section says what it is.
			u.name = ""
		case dropIn:
			q.once("drop-in "+f.Name, f.Name+" is left out: drop-in folders are not read, so what they set is not in the recipe.")
			continue
		case !slices.Contains([]string{"container", "pod", "volume", "network", "kube", "build", "image", "artifact", "timer"}, u.kind):
			q.others[f.Name] = f.Text
			continue
		}
		sections, bad := parseUnit(f.Text)
		if bad != 0 {
			q.problem(u, bad, "", "this line is not a section, a Key=value line or a comment", "Correct the line.")
			continue
		}
		u.sections = sections
		if f.Name == "" {
			if !q.nameUnit(u, f.Text) {
				continue
			}
		}
		switch {
		case !serviceName.MatchString(strings.TrimSuffix(u.base, "@")) && !strings.Contains(u.base, "@"):
			q.problem(u, 0, "", "the file's name has characters a service cannot have", "Name it with letters, digits, _, . and -.")
		case strings.Contains(u.base, "@"):
			q.once("template "+u.name, u.name+" is left out: templates and their instances are not converted.")
		case q.byName[u.name] != nil:
			q.problem(u, 0, "", "two files have this name", "Give each file once.")
		default:
			q.units = append(q.units, u)
			q.byName[u.name] = u
		}
	}
	slices.SortFunc(q.units, func(a, b *unitFile) int { return strings.Compare(a.name, b.name) })
	for _, u := range q.units {
		if u.kind != "timer" {
			q.byName[u.serviceUnit()] = u
		}
	}
	for _, u := range q.units {
		switch u.kind {
		case "container":
			q.containers = append(q.containers, u)
		case "kube":
			q.once(u.name, u.name+" is left out: its Kubernetes YAML is not converted.")
		case "build":
			q.once(u.name, u.name+" is left out: Dill does not build images. Build it and push it to a registry.")
		case "artifact":
			q.once(u.name, u.name+" is left out: Dill has no OCI artifacts.")
		case "timer":
			q.timer(u)
		}
	}
}

// nameUnit names a file given without one, after the stack.
func (q *quadlet) nameUnit(u *unitFile, text string) bool {
	var kinds []string
	sections := 0
	for line := range strings.Lines(text) {
		if m := sectionLine.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			if kind := strings.ToLower(m[1]); slices.Contains([]string{"container", "pod", "volume", "network", "kube", "build"}, kind) {
				kinds = append(kinds, kind)
				sections++
			}
		}
	}
	const how = "Put a line with each file's name above it, such as # app.container."
	switch {
	case sections > 1:
		q.problem(nil, 0, "", "there are several files here without their names", how)
		return false
	case sections == 0:
		q.problem(nil, 0, "", "there is no [Container] section", how)
		return false
	case q.opts.PinVolumes:
		q.problem(nil, 0, "", "the file's name is needed: it names the systemd unit that runs it", how)
		return false
	}
	u.base, u.kind = cmp.Or(q.opts.Name, "app"), kinds[0]
	u.name = u.base + "." + u.kind
	return true
}

// timer leaves out what a timer starts and nothing else does: it is a job.
func (q *quadlet) timer(u *unitFile) {
	target := cmp.Or(u.value("Timer", "Unit"), u.base+".service")
	started := q.byName[target]
	if started == nil || started.kind != "container" {
		q.once(u.name, u.name+" is left out: Dill starts no service on a timer.")
		return
	}
	if started.value("Service", "Type") == "oneshot" && started.sections["Install"] == nil {
		q.containers = slices.DeleteFunc(q.containers, func(c *unitFile) bool { return c == started })
		q.said["job "+started.name] = true
		q.once(u.name, started.name+" is left out: "+u.name+" starts it on a schedule, so it is not a service. Add it to the recipe as a job, or keep its timer.")
		return
	}
	q.once(u.name, u.name+" is left out: Dill starts no service on a timer, so "+started.name+" runs as any other service.")
}

// ---------------------------------------------------------------- the document

func (q *quadlet) mark(u *unitFile, line int, key string) int {
	q.origins = append(q.origins, origin{u.name, key, line})
	return len(q.origins)
}

func (q *quadlet) mapNode(at int) *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Line: at}
}

func tagged(tag, value string, at int) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value, Line: at}
}

func str(value string, at int) *yaml.Node { return tagged("!!str", value, at) }

func yes(at int) *yaml.Node { return tagged("!!bool", "true", at) }

func get(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// put sets a key of a mapping, in place of what it had.
func put(m *yaml.Node, key string, value *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = value
			return
		}
	}
	m.Content = append(m.Content, str(key, value.Line), value)
}

// within is the mapping of a key, made if it is not there.
func (q *quadlet) within(m *yaml.Node, key string, at int) *yaml.Node {
	if found := get(m, key); found != nil {
		return found
	}
	made := q.mapNode(at)
	put(m, key, made)
	return made
}

// add appends to the list of a key.
func add(m *yaml.Node, key string, items ...*yaml.Node) {
	list := get(m, key)
	if list == nil {
		list = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Line: items[0].Line}
		put(m, key, list)
	}
	list.Content = append(list.Content, items...)
}

// ---------------------------------------------------------------- volumes and networks

// used reports whether a container or pod names the file in a key.
func (q *quadlet) used(u *unitFile) bool {
	for _, other := range q.units {
		section := map[string]string{"container": "Container", "pod": "Pod"}[other.kind]
		for _, e := range other.sections[section] {
			if strings.Contains(e.value, u.name) {
				return true
			}
		}
	}
	return false
}

func (q *quadlet) declare() {
	for _, u := range q.units {
		if u.kind != "volume" && u.kind != "network" {
			continue
		}
		// What no unit that runs names was never made.
		if q.opts.PinVolumes && !q.used(u) {
			q.once(u.name, u.name+" is left out: no container or pod uses it.")
			continue
		}
		if u.kind == "volume" {
			q.volume(u)
		} else {
			q.network(u)
		}
	}
}

func (q *quadlet) volumeKey(name string) string {
	key := name
	for n := 2; get(q.volumes, key) != nil; n++ {
		key = fmt.Sprintf("%s-%d", name, n)
	}
	return key
}

func (q *quadlet) volume(u *unitFile) {
	at := q.mark(u, 1, "")
	decl := q.mapNode(at)
	options, labels := q.mapNode(at), q.mapNode(at)
	var dropped []unitEntry
	for _, e := range u.sections["Volume"] {
		mark := q.mark(u, e.line, e.key)
		value := func() string { return q.text(u, e, u.value("Volume", e.key), false) }
		switch e.key {
		case "VolumeName", "ServiceName", "Image":
		case "Driver":
			if value() == "image" {
				q.problem(u, e.line, e.key, "a volume made of an image is not converted", "Use a plain volume, or a folder.")
				continue
			}
			put(decl, "driver", str(value(), mark))
			dropped = append(dropped, e)
		case "Device", "Type":
			put(options, strings.ToLower(e.key), str(value(), mark))
			dropped = append(dropped, e)
		case "Options":
			put(options, "o", str(value(), mark))
			dropped = append(dropped, e)
		case "Label":
			q.keyValues(u, e, false, func(k, v string) { put(labels, k, str(v, mark)) })
			dropped = append(dropped, e)
		case "Copy", "User", "Group", "UID", "GID":
			q.leftOut(u, e, "it sets how Podman fills the volume when it makes it. Check who owns a new volume's files")
		case "PodmanArgs", "GlobalArgs", "ContainersConfModule":
			q.problem(u, e.line, e.key, "options given to Podman itself are not converted", "Write them with their Quadlet keys, or remove the line.")
		default:
			q.problem(u, e.line, e.key, "this is not a key Quadlet has in [Volume]", "Correct or remove the line.")
		}
	}
	name := ""
	if e, ok := u.last("Volume", "VolumeName"); ok {
		name = q.text(u, e, e.value, false)
	}
	if q.opts.PinVolumes {
		name = cmp.Or(name, "systemd-"+u.base)
		for _, e := range dropped {
			q.leftOut(u, e, "the volume exists and is used as it is")
		}
		decl = q.mapNode(at)
		put(decl, "external", yes(at))
		q.pinned = append(q.pinned, name)
	} else {
		if len(options.Content) > 0 {
			put(decl, "driver_opts", options)
		}
		if len(labels.Content) > 0 {
			put(decl, "labels", labels)
		}
	}
	if name != "" {
		put(decl, "name", str(name, at))
	}
	q.volumeKeys[u.name] = u.base
	put(q.volumes, u.base, decl)
}

func (q *quadlet) network(u *unitFile) {
	at := q.mark(u, 1, "")
	decl := q.mapNode(at)
	external := q.opts.PinVolumes && !u.yes("Network", "NetworkDeleteOnStop")
	var subnets, gateways, ranges []unitEntry
	for _, e := range u.sections["Network"] {
		mark := q.mark(u, e.line, e.key)
		value := func() string { return q.text(u, e, u.value("Network", e.key), false) }
		if external {
			switch e.key {
			case "NetworkName", "ServiceName":
			default:
				q.leftOut(u, e, "the network exists and keeps its settings")
			}
			continue
		}
		switch e.key {
		case "NetworkName", "ServiceName", "NetworkDeleteOnStop":
		case "Driver":
			put(decl, "driver", str(value(), mark))
		case "Internal":
			if u.yes("Network", e.key) {
				put(decl, "internal", yes(mark))
			}
		case "IPv6":
			if u.yes("Network", e.key) {
				put(decl, "enable_ipv6", yes(mark))
			}
		case "Subnet":
			subnets = append(subnets, e)
		case "Gateway":
			gateways = append(gateways, e)
		case "IPRange":
			ranges = append(ranges, e)
		case "IPAMDriver":
			if value() != "host-local" {
				q.problem(u, e.line, e.key, "only the default ipam driver is supported", "Remove the line, or make the network yourself and name it in Network.")
			}
		case "DNS", "DisableDNS":
			q.leftOut(u, e, "the network's DNS is the engine's own")
		case "Label":
			q.leftOut(u, e, "Dill labels its networks itself")
		case "InterfaceName":
			q.leftOut(u, e, "the engine names the interface")
		default:
			q.problem(u, e.line, e.key, "this network setting is not converted", "Make the network yourself, and name it in Network in place of this file.")
		}
	}
	if len(subnets) > 0 {
		at := q.mark(u, subnets[0].line, "Subnet")
		ipam := q.mapNode(at)
		for i, e := range subnets {
			entry := q.mapNode(at)
			put(entry, "subnet", str(e.value, q.mark(u, e.line, e.key)))
			if i < len(gateways) {
				put(entry, "gateway", str(gateways[i].value, q.mark(u, gateways[i].line, "Gateway")))
			}
			if i < len(ranges) {
				put(entry, "ip_range", str(ranges[i].value, q.mark(u, ranges[i].line, "IPRange")))
			}
			add(ipam, "config", entry)
		}
		put(decl, "ipam", ipam)
	}
	name := ""
	if e, ok := u.last("Network", "NetworkName"); ok {
		name = q.text(u, e, e.value, false)
	}
	if external {
		put(decl, "external", yes(at))
		name = cmp.Or(name, "systemd-"+u.base)
	}
	if name != "" {
		put(decl, "name", str(name, at))
	}
	if u.base == config.DefaultNetwork {
		q.problem(u, 0, "", "a network file cannot be called default, which is the stack's own network", "Rename the file.")
		return
	}
	put(q.networks, u.base, decl)
}

// externalNetwork declares a network that none of the files makes.
func (q *quadlet) externalNetwork(name string, at int) {
	if get(q.networks, name) == nil {
		decl := q.mapNode(at)
		put(decl, "external", yes(at))
		put(q.networks, name, decl)
	}
}

// keyValues splits a value of Label or Environment. A name without = has no
// value, which is "" with inherit.
func (q *quadlet) keyValues(u *unitFile, e unitEntry, template bool, each func(name, value string)) {
	words, err := execWords(e.value)
	if err != nil {
		q.problem(u, e.line, e.key, "a quote or escape in this value cannot be read", "Correct the quoting.")
		return
	}
	for _, word := range words {
		name, value, ok := strings.Cut(word, "=")
		if !ok {
			q.problem(u, e.line, e.key, "this needs NAME=value", "Write the value.")
			continue
		}
		each(q.text(u, e, name, false), q.text(u, e, value, template))
	}
}

// ---------------------------------------------------------------- containers

// words are the items of a list key over all its lines, each with its line.
func (q *quadlet) words(u *unitFile, entries []unitEntry, template bool, split func(string) []string, each func(value string, at int, e unitEntry)) {
	for _, e := range entries {
		for _, word := range split(e.value) {
			each(q.text(u, e, word, template), q.mark(u, e.line, e.key), e)
		}
	}
}

func whole(value string) []string { return []string{strings.TrimSpace(value)} }

// keys are those of a section, each once, as first written.
func keys(u *unitFile, section string) []string {
	var out []string
	for _, e := range u.sections[section] {
		if !slices.Contains(out, e.key) {
			out = append(out, e.key)
		}
	}
	return out
}

// numericUser is the user and group of the container when they are numbers.
func numericUser(u *unitFile) (uid, gid string) {
	user, group, _ := strings.Cut(u.value("Container", "User"), ":")
	group = cmp.Or(u.value("Container", "Group"), group)
	number := func(s string) string {
		if _, err := strconv.ParseUint(s, 10, 31); err != nil {
			return ""
		}
		return s
	}
	return number(user), number(group)
}

// containerName is the name Podman gives the container, when the recipe has to
// keep it: it is written, it runs under it now, or another file uses it.
func (q *quadlet) containerName(u *unitFile) (string, unitEntry) {
	if e, ok := u.last("Container", "ContainerName"); ok {
		return q.text(u, e, e.value, false), e
	}
	name := "systemd-" + u.base
	if q.opts.PinVolumes || q.mentioned(name, u) {
		return name, unitEntry{line: 1, key: "ContainerName"}
	}
	return "", unitEntry{}
}

// mentioned reports whether a setting of another file holds name.
func (q *quadlet) mentioned(name string, self *unitFile) bool {
	for _, u := range q.containers {
		if u == self {
			continue
		}
		for _, key := range []string{"Environment", "Exec", "HealthCmd", "Label", "AddHost"} {
			if slices.ContainsFunc(u.sections["Container"], func(e unitEntry) bool { return e.key == key && strings.Contains(e.value, name) }) {
				return true
			}
		}
	}
	for file, text := range q.others {
		if strings.HasSuffix(file, ".env") && strings.Contains(text, name) {
			return true
		}
	}
	return false
}

func (q *quadlet) container(u *unitFile) {
	at := q.mark(u, 1, "")
	s := q.mapNode(at)
	q.services[u.name] = s
	image, _ := u.last("Container", "Image")
	switch {
	case u.value("Container", "Rootfs") != "":
		e, _ := u.last("Container", "Rootfs")
		q.problem(u, e.line, e.key, "a container from a folder instead of an image is not converted", "Name an image.")
		put(s, "image", str(placeholderImage, at))
	case image.value == "":
		q.problem(u, 0, "Image", "the container has no Image", "Name an image that is in a registry.")
		put(s, "image", str(placeholderImage, at))
	case strings.HasSuffix(image.value, ".build"):
		q.problem(u, image.line, "Image", "the image is built from a .build file, and Dill does not build images", "Build it, push it to a registry, and name it here.")
		put(s, "image", str(placeholderImage, at))
	case strings.HasSuffix(image.value, ".image"):
		put(s, "image", str(q.pulled(u, image), q.mark(u, image.line, "Image")))
	default:
		put(s, "image", str(q.text(u, image, image.value, true), q.mark(u, image.line, "Image")))
	}
	if name, e := q.containerName(u); name != "" {
		put(s, "container_name", str(name, q.mark(u, e.line, e.key)))
	}
	health := q.mapNode(0)
	logging := q.mapNode(0)
	for _, key := range keys(u, "Container") {
		entries := u.all("Container", key)
		if len(entries) == 0 && key != "Entrypoint" {
			continue
		}
		e, _ := u.last("Container", key)
		mark := q.mark(u, e.line, key)
		literal := func() string { return q.text(u, e, e.value, false) }
		template := func() string { return q.text(u, e, e.value, true) }
		list := func(to string, split func(string) []string, template bool) {
			q.words(u, entries, template, split, func(v string, at int, _ unitEntry) { add(s, to, str(v, at)) })
		}
		flag := func(to string) {
			if u.yes("Container", key) {
				put(s, to, yes(mark))
			}
		}
		refuse := func(message, advice string) { q.problem(u, e.line, key, message, advice) }
		switch key {
		case "Image", "Rootfs", "ContainerName", "ServiceName", "Pod", "StartWithPod", "Secret", "Network", "NetworkAlias", "IP", "IP6", "EnvironmentFile":
			// Read on their own.
		case "Exec":
			words, err := execWords(e.value)
			if err != nil {
				refuse("a quote or escape in this value cannot be read", "Correct the quoting.")
				continue
			}
			for _, word := range words {
				add(s, "command", str(q.text(u, e, word, true), mark))
			}
		case "Entrypoint":
			var words []string
			value := template()
			if json.Unmarshal([]byte(value), &words) != nil && value != "" {
				words = []string{value}
			}
			if len(words) == 0 {
				refuse("an empty Entrypoint, which clears the image's, is not converted", "Write the program to run.")
				continue
			}
			for _, word := range words {
				add(s, "entrypoint", str(word, mark))
			}
		case "Environment":
			env := q.within(s, "environment", mark)
			for _, e := range entries {
				words, err := execWords(e.value)
				if err != nil {
					q.problem(u, e.line, key, "a quote or escape in this value cannot be read", "Correct the quoting.")
					continue
				}
				mark := q.mark(u, e.line, key)
				for _, word := range words {
					name, value, ok := strings.Cut(word, "=")
					switch {
					case ok:
						put(env, q.text(u, e, name, false), str(q.text(u, e, value, true), mark))
					case strings.HasSuffix(name, "*"):
						q.problem(u, e.line, key, "names taken from the unit's environment by pattern are not converted", "Write each name.")
					default:
						// Podman takes it from the unit's environment.
						put(env, name, str(q.text(u, e, "${"+name+"}", true), mark))
					}
				}
			}
		case "Label":
			for _, e := range entries {
				mark := q.mark(u, e.line, key)
				q.keyValues(u, e, true, func(name, value string) {
					switch name {
					case "io.containers.autoupdate":
						q.autoUpdate(u, e)
					case "PODMAN_SYSTEMD_UNIT":
						q.leftOut(u, e, "no systemd unit runs the container")
					default:
						put(q.within(s, "labels", mark), name, str(value, mark))
					}
				})
			}
		case "PublishPort":
			list("ports", whole, true)
		case "Volume":
			q.words(u, entries, true, whole, func(v string, at int, e unitEntry) { q.mount(u, e, v, at, s) })
		case "Mount":
			for _, e := range entries {
				q.longMount(u, e, s)
			}
		case "Tmpfs":
			list("tmpfs", whole, true)
		case "VolatileTmp":
			if u.yes("Container", key) && !u.yes("Container", "ReadOnly") {
				add(s, "tmpfs", str("/tmp:mode=1777,size=512m", mark))
			}
		case "AddCapability":
			list("cap_add", listWords, false)
		case "DropCapability":
			q.words(u, entries, false, listWords, func(v string, at int, _ unitEntry) { add(s, "cap_drop", str(strings.ToUpper(v), at)) })
		case "AddDevice":
			q.words(u, entries, false, listWords, func(v string, at int, e unitEntry) {
				device, optional := strings.CutPrefix(v, "-")
				if optional {
					q.once(u.name+" device "+device, fmt.Sprintf("%s: the device %s was added only where the host has it: the recipe always asks for it.", u.name, device))
				}
				add(s, "devices", str(device, at))
			})
		case "GroupAdd":
			list("group_add", listWords, false)
		case "AddHost":
			list("extra_hosts", whole, false)
		case "DNS":
			list("dns", whole, false)
		case "DNSOption":
			list("dns_opt", whole, false)
		case "DNSSearch":
			list("dns_search", whole, false)
		case "Sysctl":
			list("sysctls", listWords, false)
		case "Ulimit":
			q.words(u, entries, false, whole, func(v string, at int, e unitEntry) {
				name, limits, ok := strings.Cut(v, "=")
				soft, hard, both := strings.Cut(limits, ":")
				if !both {
					hard = soft
				}
				number := func(s string) *yaml.Node {
					if _, err := strconv.ParseInt(s, 10, 64); err != nil {
						return str(s, at)
					}
					return tagged("!!int", s, at)
				}
				if !ok {
					q.problem(u, e.line, key, "a ulimit is name=soft or name=soft:hard", "Correct the line.")
					return
				}
				limit := q.mapNode(at)
				put(limit, "soft", number(soft))
				put(limit, "hard", number(hard))
				put(q.within(s, "ulimits", at), name, limit)
			})
		case "Memory":
			put(s, "mem_limit", str(literal(), mark))
		case "PidsLimit":
			if v := literal(); v != "0" && v != "-1" {
				put(s, "pids_limit", tagged("!!int", v, mark))
			}
		case "ShmSize":
			put(s, "shm_size", str(literal(), mark))
		case "HostName":
			put(s, "hostname", str(literal(), mark))
		case "WorkingDir":
			put(s, "working_dir", str(template(), mark))
		case "StopSignal":
			put(s, "stop_signal", str(literal(), mark))
		case "StopTimeout":
			put(s, "stop_grace_period", str(literal()+"s", mark))
		case "User":
			user := template()
			if group, ok := u.last("Container", "Group"); ok {
				user += ":" + q.text(u, group, group.value, true)
			}
			put(s, "user", str(user, mark))
		case "Group":
			if u.value("Container", "User") == "" {
				refuse("Group needs User", "Add User, or remove Group.")
			}
		case "RunInit":
			flag("init")
		case "ReadOnly":
			flag("read_only")
			if u.yes("Container", key) {
				q.once(u.name+" read only", u.name+": Podman gives a read-only container a writable /run, /tmp and /var/tmp. If the app cannot write there, add tmpfs mounts.")
			}
		case "NoNewPrivileges":
			if u.yes("Container", key) {
				add(s, "security_opt", str("no-new-privileges", mark))
			}
		case "LogDriver":
			if driver := literal(); slices.Contains(config.LoggingDrivers, driver) {
				put(logging, "driver", str(driver, mark))
			} else {
				q.leftOut(u, e, "Dill does not have this log driver, so the engine's own is used")
			}
		case "LogOpt":
			options := q.mapNode(mark)
			q.words(u, entries, false, listWords, func(v string, at int, e unitEntry) {
				name, value, _ := strings.Cut(v, "=")
				if name == "max-size" || name == "max-file" || name == "compress" {
					put(options, name, str(value, at))
				} else {
					q.leftOut(u, e, "Dill does not have this log option")
				}
			})
			if len(options.Content) > 0 {
				put(logging, "options", options)
			}
		case "HealthCmd":
			value := template()
			var argv []string
			switch {
			case json.Unmarshal([]byte(value), &argv) == nil && len(argv) > 0:
				if argv[0] != "CMD" && argv[0] != "CMD-SHELL" && argv[0] != "NONE" {
					argv = append([]string{"CMD"}, argv...)
				}
			case value == "none":
				argv = []string{"NONE"}
			default:
				argv = []string{"CMD-SHELL", value}
			}
			for _, arg := range argv {
				add(health, "test", str(arg, mark))
			}
		case "HealthInterval", "HealthTimeout", "HealthStartPeriod":
			to := map[string]string{"HealthInterval": "interval", "HealthTimeout": "timeout", "HealthStartPeriod": "start_period"}[key]
			switch v := literal(); v {
			case "0", "0s":
			case "disable":
				q.leftOut(u, e, "Dill always runs a health check on its interval")
			default:
				put(health, to, str(v, mark))
			}
		case "HealthRetries":
			put(health, "retries", tagged("!!int", literal(), mark))
		case "HealthOnFailure":
			if literal() != "none" {
				q.leftOut(u, e, "Dill does nothing to a container that turns unhealthy")
			}
		case "HealthStartupCmd", "HealthStartupInterval", "HealthStartupRetries", "HealthStartupSuccess", "HealthStartupTimeout":
			q.leftOut(u, e, "Dill has no startup health check")
		case "HealthLogDestination", "HealthMaxLogCount", "HealthMaxLogSize":
			q.leftOut(u, e, "the engine keeps the health log its own way")
		case "AutoUpdate":
			q.autoUpdate(u, e)
		case "Annotation":
			q.leftOut(u, e, "Dill has no annotations")
		case "ExposeHostPort":
			q.leftOut(u, e, "services on one network reach every port of each other")
		case "Notify":
			if !strings.EqualFold(e.value, "healthy") {
				q.leftOut(u, e, "it tells systemd when the unit is ready")
			}
		case "Pull":
			q.leftOut(u, e, "Dill pulls an image when it is missing, and when asked to")
		case "Retry", "RetryDelay":
			q.leftOut(u, e, "it is for pulling the image")
		case "ReloadCmd", "ReloadSignal":
			q.leftOut(u, e, "it is for systemctl reload")
		case "CgroupsMode":
			q.leftOut(u, e, "it is for running under systemd")
		case "Timezone":
			q.leftOut(u, e, "set TZ, or mount /etc/localtime, if the app needs the time zone")
		case "ImageVolume":
			q.leftOut(u, e, "the engine handles the image's volumes its own way")
		case "HttpProxy", "EnvironmentHost":
			switch {
			case !u.yes("Container", key):
			case key == "HttpProxy":
				q.leftOut(u, e, "the host's proxy variables are not passed on")
			default:
				refuse("the host's whole environment is not copied into the container", "Write the variables the app needs in Environment.")
			}
		case "UserNS", "UIDMap", "GIDMap", "SubUIDMap", "SubGIDMap", "RemapUsers", "RemapUid", "RemapGid", "RemapUidSize":
			if key != "UserNS" || e.value != "host" {
				refuse("user namespaces are not converted, and they decide which user owns the app's files", "Remove the line if the app can do without, then check who owns its files.")
			}
		case "SecurityLabelDisable", "SecurityLabelNested", "SecurityLabelType", "SecurityLabelFileType", "SecurityLabelLevel", "SeccompProfile", "AppArmor", "Mask", "Unmask":
			if !(key == "SecurityLabelDisable" || key == "SecurityLabelNested") || u.yes("Container", key) {
				refuse("this security setting is not converted", "Remove the line. The app then has the engine's own confinement.")
			}
		case "PodmanArgs", "GlobalArgs", "ContainersConfModule":
			refuse("options given to Podman itself are not converted", "Write them with their Quadlet keys, or remove the line.")
		default:
			refuse("this is not a key Quadlet has in [Container]", "Correct or remove the line.")
		}
	}
	if len(health.Content) > 0 {
		if get(health, "test") != nil {
			health.Line = get(health, "test").Line
			put(s, "healthcheck", health)
		} else {
			q.once(u.name+" health", u.name+": the health settings are left out: there is no HealthCmd, and the image's own check cannot be changed alone.")
		}
	}
	if driver := get(logging, "driver"); driver != nil {
		if d := driver.Value; d != "json-file" && d != "local" && get(logging, "options") != nil {
			logging.Content = logging.Content[:2]
			q.once(u.name+" log options", u.name+": LogOpt is left out: this log driver takes none in Dill.")
		}
		logging.Line = driver.Line
		put(s, "logging", logging)
	} else if len(logging.Content) > 0 {
		q.once(u.name+" log options", u.name+": LogOpt is left out: there is no LogDriver that takes it.")
	}
	if pod := q.byName[u.value("Container", "Pod")]; pod == nil {
		q.attach(u, "Container", s)
	}
	q.environmentFiles(u, s)
	q.secretsOf(u, s)
	q.service(u, s)
}

// autoUpdate says what takes its place.
func (q *quadlet) autoUpdate(u *unitFile, e unitEntry) {
	q.once(u.name+" autoupdate", fmt.Sprintf("%s: AutoUpdate on line %d is left out: Dill does not replace a container by itself. In Brine, set up updates for the stack.", u.name, e.line))
}

// pulled is the image a .image file fetches.
func (q *quadlet) pulled(u *unitFile, e unitEntry) string {
	image := q.byName[e.value]
	if image == nil || image.value("Image", "Image") == "" {
		q.problem(u, e.line, "Image", "the .image file it names is not one of these, or names no image", "Add the file, or name the image here.")
		return placeholderImage
	}
	for _, o := range image.sections["Image"] {
		if o.key != "Image" && o.key != "ServiceName" {
			q.leftOut(image, o, "sign in to the registry and set how to pull on the target")
		}
	}
	from, _ := image.last("Image", "Image")
	return q.text(image, from, from.value, true)
}

// mount reads Volume: [source:]target[:options].
func (q *quadlet) mount(u *unitFile, e unitEntry, value string, at int, s *yaml.Node) {
	parts := strings.SplitN(value, ":", 3)
	if len(parts) < 2 || parts[0] == "" {
		q.problem(u, e.line, e.key, "a volume without a name is a new one each time the container is made, so its data would be lost", "Give it a name, as name:/path.")
		return
	}
	source := parts[0]
	switch {
	case strings.HasSuffix(source, ".volume"):
		key, ok := q.volumeKeys[source]
		if !ok {
			q.problem(u, e.line, e.key, "the .volume file it names is not one of these", "Add the file.")
			return
		}
		source = key
	case strings.HasPrefix(source, "/") || strings.HasPrefix(source, "$"):
	case strings.HasPrefix(source, "."):
		if !q.opts.PinVolumes {
			break
		}
		resolved := path.Join(u.dir, source)
		q.once(u.name+" "+source, fmt.Sprintf("%s: %s is beside the file, and is written as %s.", u.name, source, resolved))
		source = resolved
	default:
		source = q.named(u, source, at)
	}
	parts[0] = source
	add(s, "volumes", str(strings.Join(parts, ":"), at))
}

// named is the key of a volume no file makes. Podman makes one when it is
// missing; the recipe takes it only where it exists, so that a name never stands
// for new, empty data.
func (q *quadlet) named(u *unitFile, name string, at int) string {
	if key, ok := q.volumeKeys["name "+name]; ok {
		return key
	}
	key := q.volumeKey(name)
	q.volumeKeys["name "+name] = key
	decl := q.mapNode(at)
	put(decl, "external", yes(at))
	put(decl, "name", str(name, at))
	put(q.volumes, key, decl)
	if q.opts.PinVolumes {
		q.pinned = append(q.pinned, name)
	} else {
		q.lacks = append(q.lacks, "the volume "+name)
		q.once("volume "+name, fmt.Sprintf("The volume %s is made by none of these files, so it must exist on the target: podman volume create %s.", name, name))
	}
	return key
}

// longMount reads Mount=type=...,source=...,destination=...
func (q *quadlet) longMount(u *unitFile, e unitEntry, s *yaml.Node) {
	at := q.mark(u, e.line, e.key)
	kind, source, target := "volume", "", ""
	var options, tmpfs []string
	for _, part := range strings.Split(q.text(u, e, strings.TrimSpace(e.value), true), ",") {
		key, value, has := strings.Cut(part, "=")
		on := !has || value == "true"
		switch key {
		case "type":
			kind = value
		case "source", "src":
			source = value
		case "destination", "dst", "target":
			target = value
		case "ro", "readonly":
			if on {
				options = append(options, "ro")
			}
		case "rw":
		case "bind-propagation":
			options = append(options, value)
		case "relabel":
			options = append(options, map[string]string{"shared": "z", "private": "Z"}[value])
		case "z", "Z":
			options = append(options, key)
		case "tmpfs-size":
			tmpfs = append(tmpfs, "size="+value)
		case "tmpfs-mode":
			tmpfs = append(tmpfs, "mode="+value)
		default:
			q.problem(u, e.line, e.key, "this mount option is not converted", "Remove it, or add the mount to the recipe afterwards.")
			return
		}
	}
	switch kind {
	case "tmpfs":
		if len(options) > 0 {
			q.problem(u, e.line, e.key, "a read-only tmpfs mount is not converted", "Remove ro.")
			return
		}
		if len(tmpfs) > 0 {
			target += ":" + strings.Join(tmpfs, ",")
		}
		add(s, "tmpfs", str(target, at))
	case "bind", "volume":
		if source == "" {
			q.problem(u, e.line, e.key, "the mount has no source", "Name a volume or a folder.")
			return
		}
		if kind == "bind" && !strings.ContainsAny(source[:1], "/.$") {
			source = "./" + source
		}
		spec := source + ":" + target
		if len(options) > 0 {
			spec += ":" + strings.Join(options, ",")
		}
		q.mount(u, e, spec, at, s)
	default:
		q.problem(u, e.line, e.key, "only bind, volume and tmpfs mounts are converted", "Use one of those.")
	}
}

// attach puts the networks of a container or a pod on a service.
func (q *quadlet) attach(u *unitFile, section string, s *yaml.Node) {
	var on []string // the keys of the networks joined
	for _, e := range u.all(section, "Network") {
		at := q.mark(u, e.line, e.key)
		value := q.text(u, e, strings.TrimSpace(e.value), false)
		name, options, _ := strings.Cut(value, ":")
		switch {
		case name == "host" || name == "none":
			put(s, "network_mode", str(name, at))
			continue
		case strings.HasSuffix(name, ".container"):
			owner := q.byName[name]
			if owner == nil || !slices.Contains(q.containers, owner) {
				q.problem(u, e.line, e.key, "the .container file whose network it joins is not one of these", "Add the file.")
				continue
			}
			put(s, "network_mode", str("service:"+owner.base, at))
			continue
		case name == "container" || name == "ns" || name == "":
			q.problem(u, e.line, e.key, "the network of something outside these files cannot be joined", "Add its .container file and name that, or remove the line.")
			continue
		case name == "pasta" || name == "slirp4netns" || name == "private" || name == "bridge" || name == "podman":
			if options != "" {
				q.leftOut(u, e, "the stack has its own network, without these options")
			}
			continue
		case strings.HasSuffix(name, ".network"):
			file := q.byName[name]
			if file == nil || get(q.networks, file.base) == nil {
				q.problem(u, e.line, e.key, "the .network file it names is not one of these", "Add the file.")
				continue
			}
			name = file.base
		default:
			q.externalNetwork(name, at)
		}
		on = append(on, name)
		attachment := q.within(q.within(s, "networks", at), name, at)
		for _, option := range strings.Split(options, ",") {
			key, value, _ := strings.Cut(option, "=")
			switch key {
			case "":
			case "ip":
				put(attachment, "ipv4_address", str(value, at))
			case "ip6":
				put(attachment, "ipv6_address", str(value, at))
			case "mac":
				put(attachment, "mac_address", str(value, at))
			case "alias":
				add(attachment, "aliases", str(value, at))
			default:
				q.leftOut(u, e, "Dill does not have this network option")
			}
		}
	}
	aliases, addresses := u.all(section, "NetworkAlias"), append(u.all(section, "IP"), u.all(section, "IP6")...)
	if section == "Pod" {
		// Others reach a pod by its name.
		if name := u.resource(); u.value("Pod", "PodName") != "" || q.mentioned(name, u) {
			aliases = append(aliases, unitEntry{1, "PodName", name})
		}
	}
	if get(s, "network_mode") != nil {
		for _, e := range append(aliases, addresses...) {
			q.leftOut(u, e, "the container has no network of its own")
		}
		return
	}
	if len(aliases) > 0 && len(on) == 0 {
		on = []string{config.DefaultNetwork}
	}
	for _, e := range aliases {
		at := q.mark(u, e.line, e.key)
		name := q.text(u, e, e.value, false)
		for _, network := range on {
			attachment := q.within(q.within(s, "networks", at), network, at)
			if list := get(attachment, "aliases"); list == nil || !slices.ContainsFunc(list.Content, func(n *yaml.Node) bool { return n.Value == name }) {
				add(attachment, "aliases", str(name, at))
			}
		}
	}
	for _, e := range addresses {
		if len(on) != 1 || on[0] == config.DefaultNetwork {
			q.problem(u, e.line, e.key, "a fixed address needs one network that has a subnet", "Name the network in Network.")
			continue
		}
		at := q.mark(u, e.line, e.key)
		field := map[string]string{"IP": "ipv4_address", "IP6": "ipv6_address"}[e.key]
		put(q.within(q.within(s, "networks", at), on[0], at), field, str(q.text(u, e, e.value, false), at))
	}
}

// environmentFiles gives a service the variables of its env files.
func (q *quadlet) environmentFiles(u *unitFile, s *yaml.Node) {
	read := map[string]string{}
	for _, e := range u.all("Container", "EnvironmentFile") {
		words, err := execWords(e.value)
		if err != nil {
			q.problem(u, e.line, e.key, "a quote or escape in this value cannot be read", "Correct the quoting.")
			continue
		}
		for _, name := range words {
			text, ok := q.envText(u, name)
			if !ok {
				if !slices.ContainsFunc(q.envFiles, func(f EnvFile) bool { return f.Name == name }) {
					q.envFiles = append(q.envFiles, EnvFile{Name: name, Required: true})
				}
				if len(q.found) < MaxProblems {
					q.found = append(q.found, &Problem{Quadlet: true, File: u.name, Service: u.base, Line: e.line, Field: e.key, Needs: name,
						Message: "the contents of " + name + " are needed", Advice: "Paste, drop or choose the file."})
				}
				continue
			}
			values, inherited, bad := podmanEnvFile(text)
			for _, line := range bad {
				q.problem(u, e.line, e.key, fmt.Sprintf("line %d of %s is not a NAME=value line", line, name), "Change that line in the env file.")
			}
			for _, key := range inherited {
				q.once(name+" "+key, fmt.Sprintf("%s: %s is named without a value in %s, so it is left out.", u.name, key, name))
			}
			for key, value := range values {
				if len(value) > 1 && strings.ContainsAny(value[:1], `"'`) && value[len(value)-1] == value[0] {
					q.once("quoted "+name, fmt.Sprintf("%s: %s has values in quotes, which Podman passes as part of the value.", u.name, name))
				}
				read[key] = value
			}
		}
	}
	// Environment wins over a file.
	if env := get(s, "environment"); env != nil {
		maps.DeleteFunc(read, func(key, _ string) bool { return get(env, key) != nil })
	}
	if len(read) > 0 {
		q.envValues[u.base] = read
	}
}

// envText finds an env file by its name as written: among those given for it,
// then among the files of the set.
func (q *quadlet) envText(u *unitFile, name string) (string, bool) {
	q.said["env "+path.Base(name)] = true
	if text := q.opts.EnvFiles[name]; text != "" {
		return text, true
	}
	full := name
	if !path.IsAbs(name) {
		full = path.Join(u.dir, name)
	}
	for _, file := range []string{name, full, path.Base(name)} {
		if text, ok := q.others[file]; ok {
			return text, true
		}
	}
	return "", false
}

var secretChars = strings.NewReplacer("_", "-", ".", "-")

// mountedSecret is a Podman secret that a container reads as a file. The
// Compose document has no place for one: [quadlet.grants] puts it in the recipe.
type mountedSecret struct {
	u      *unitFile
	line   int
	podman string
	grant  grant // without the name the recipe gives it
}

// secretName makes of a Podman secret's name one that Dill takes.
func dillSecret(podman string) string {
	name := strings.ToLower(secretChars.Replace(podman))
	if name == "" || name[0] < 'a' || name[0] > 'z' {
		name = "s-" + name
	}
	return name[:min(len(name), 63)]
}

// grants are the mounted secrets, by service. A recipe with secrets must name
// its stack, so stack is given such a name where it has none.
func (q *quadlet) grants(stack *string) map[string][]grant {
	if len(q.mounted) == 0 {
		return nil
	}
	if config.ValidateSecretStackName(*stack) != nil {
		if q.opts.Name != "" {
			q.problem(nil, 0, "", "a stack with secrets has a name of lower-case letters, digits and hyphens, starting with a letter", "Give the stack such a name.")
		}
		*stack = dillSecret(cmp.Or(*stack, q.mounted[0].u.base))
		q.once("stack name", fmt.Sprintf("The stack is named %s, as a recipe with secrets must name its stack.", *stack))
	}
	out := map[string][]grant{}
	taken := map[string]string{} // a name in the recipe, to the Podman secret
	for _, m := range q.mounted {
		g, name := m.grant, dillSecret(m.podman)
		for i := 2; taken[name] != "" && taken[name] != m.podman; i++ {
			suffix := "-" + strconv.Itoa(i)
			name = dillSecret(m.podman)
			name = name[:min(len(name), 63-len(suffix))] + suffix
		}
		g.name = name
		if slices.ContainsFunc(out[m.u.base], func(o grant) bool {
			return o.name == name || strings.HasPrefix(o.target+"/", g.target+"/") || strings.HasPrefix(g.target+"/", o.target+"/")
		}) {
			q.once(m.u.name+" secret again "+g.target, fmt.Sprintf("%s: Secret %s on line %d is left out: Dill mounts a secret once in a service, and one at a path.", m.u.name, m.podman, m.line))
			continue
		}
		taken[name] = m.podman
		out[m.u.base] = append(out[m.u.base], g)
		if lack := "the value of the secret " + name; !slices.Contains(q.lacks, lack) {
			q.lacks = append(q.lacks, lack)
			q.once("secret "+name, fmt.Sprintf("The secret %s is Podman's %s. Give it its value before you deploy (podman secret inspect --showsecret %s shows it). The file is readable by its owner only, and needs a rootful engine.", name, m.podman, m.podman))
		}
	}
	return out
}

// secretsOf reads Secret. One given as environment becomes a variable, one
// mounted as a file a secret of the stack.
func (q *quadlet) secretsOf(u *unitFile, s *yaml.Node) {
	for _, e := range u.all("Container", "Secret") {
		words, err := execWords(e.value)
		if err != nil || len(words) == 0 {
			q.problem(u, e.line, e.key, "a quote or escape in this value cannot be read", "Correct the quoting.")
			continue
		}
		for _, spec := range words {
			fields := strings.Split(spec, ",")
			name, options := fields[0], map[string]string{}
			for _, f := range fields[1:] {
				k, v, _ := strings.Cut(f, "=")
				options[k] = v
			}
			if !serviceName.MatchString(name) {
				q.problem(u, e.line, e.key, "the secret's name is not one Podman takes", "Correct the name.")
				continue
			}
			if options["type"] == "env" {
				target := cmp.Or(options["target"], name)
				if !envName.MatchString(target) {
					q.problem(u, e.line, e.key, "the secret's target is not a variable name", "Give it target=NAME.")
					continue
				}
				variable := variableFor(target)
				if held, ok := q.variables[variable]; ok && held != name {
					variable = variableFor(u.base + "_" + target)
				}
				q.variables[variable] = name
				at := q.mark(u, e.line, e.key)
				env := q.within(s, "environment", at)
				put(env, target, str("${"+variable+"}", at))
				q.secrets = append(q.secrets, Secret{Service: u.base, Key: target, Line: e.line, Variable: variable})
				q.once(u.name+" secret "+target, fmt.Sprintf("%s: %s came from the Podman secret %s. The recipe reads it from the variable %s, which is not kept secret: where the app can read a file, use secrets and %s_FILE.", u.name, target, name, variable, target))
				continue
			}
			target := cmp.Or(options["target"], name)
			if !path.IsAbs(target) {
				target = "/run/secrets/" + target
			}
			if !strings.HasPrefix(target, "/run/secrets/") || path.Clean(target) != target {
				q.lacks = append(q.lacks, "the secret "+name+" of "+u.base)
				q.once(u.name+" secret "+name, fmt.Sprintf("%s: Secret %s on line %d is left out: Dill mounts secret files only under /run/secrets/. Add it to the recipe and change where the app reads it.", u.name, name, e.line))
				continue
			}
			uid, gid := numericUser(u)
			number := func(given, otherwise string) int {
				n, _ := strconv.ParseUint(cmp.Or(given, otherwise), 10, 31)
				return int(n)
			}
			g := grant{target: target, uid: number(options["uid"], uid), gid: number(options["gid"], gid)}
			if mode, err := strconv.ParseUint(options["mode"], 8, 16); err == nil && mode == 0o440 {
				g.mode = 0o440
			}
			q.mounted = append(q.mounted, mountedSecret{u, e.line, name, g})
		}
	}
}

// service reads [Service]: what of it is the container's, and what only
// systemd's.
func (q *quadlet) service(u *unitFile, s *yaml.Node) {
	var systemd []string
	restart, has := u.last("Service", "Restart")
	oneshot := u.value("Service", "Type") == "oneshot"
	for _, key := range keys(u, "Service") {
		e, _ := u.last("Service", key)
		switch key {
		case "Restart", "Type", "RemainAfterExit", "Environment":
		case "EnvironmentFile":
			q.once(u.name+" service env", u.name+": EnvironmentFile in [Service] is read by systemd on the host. What it fills in is read from variables of the stack.")
		case "ExecStartPre", "ExecStartPost", "ExecStop", "ExecStopPost", "ExecReload", "ExecCondition":
			q.leftOut(u, e, "Dill runs no command on the host. Do it yourself, or add a job to the recipe")
		default:
			systemd = append(systemd, key)
		}
	}
	if len(systemd) > 0 {
		q.once(u.name+" service", fmt.Sprintf("%s: left out of [Service], as they are for systemd: %s.", u.name, strings.Join(systemd, ", ")))
	}
	at := q.mark(u, max(restart.line, 1), "Restart")
	switch restart.value {
	case "always", "on-failure":
		if !oneshot {
			put(s, "restart", str(restart.value, at))
		} else if restart.value != "no" {
			q.leftOut(u, restart, "a container that runs once is not restarted")
		}
	case "on-abnormal", "on-abort", "on-watchdog":
		put(s, "restart", str("on-failure", at))
		q.once(u.name+" restart", u.name+": Restart="+restart.value+" is written as on-failure, which also restarts after an ordinary error.")
	case "on-success":
		q.leftOut(u, restart, "Dill cannot restart only after success")
	case "no", "":
	default:
		q.problem(u, restart.line, "Restart", "this is not a restart setting systemd has", "Use no, always or on-failure.")
	}
	starts := u.value("Install", "WantedBy") != "" || u.value("Install", "RequiredBy") != ""
	if starts && !has && !oneshot {
		put(s, "restart", str("unless-stopped", at))
		q.once(u.name+" boot", u.name+": systemd started it at boot and set no Restart, so the recipe has restart unless-stopped, which also restarts it when it stops by itself.")
	}
}
