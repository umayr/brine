package importer

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// What makes the files one stack: the pods, what depends on what, and the
// conversion of the whole.

// members are the containers of a pod.
func (q *quadlet) members(pod *unitFile) (out []*unitFile) {
	for _, u := range q.containers {
		if u.value("Container", "Pod") == pod.name {
			out = append(out, u)
		}
	}
	return out
}

// after are the units a container's [Unit] names with one of the keys.
func (q *quadlet) after(u *unitFile, keys ...string) (out []*unitFile) {
	for _, key := range keys {
		for _, e := range u.all("Unit", key) {
			for _, name := range listWords(e.value) {
				if other := q.byName[name]; other != nil {
					out = append(out, other)
				}
			}
		}
	}
	return out
}

// pods gives a pod's containers one network. Dill has no pods, so one of them
// holds it, with the pod's ports and networks, and the others join it.
func (q *quadlet) pods() {
	for _, u := range q.containers {
		if e, ok := u.last("Container", "Pod"); ok {
			if pod := q.byName[e.value]; pod == nil || pod.kind != "pod" {
				q.problem(u, e.line, e.key, "the .pod file it names is not one of these", "Add the file.")
			}
		}
	}
	for _, pod := range q.units {
		if pod.kind != "pod" {
			continue
		}
		members := q.members(pod)
		if len(members) == 0 {
			q.once(pod.name, pod.name+" is left out: no container is in it.")
			continue
		}
		// The one that holds the network has to keep running, and must not wait
		// for a container that joins it.
		waits := func(u *unitFile) bool {
			return slices.ContainsFunc(q.after(u, "After", "Requires", "Wants", "BindsTo"), func(o *unitFile) bool { return slices.Contains(members, o) })
		}
		at := slices.IndexFunc(members, func(u *unitFile) bool { return u.value("Service", "Type") != "oneshot" && !waits(u) })
		if at < 0 {
			q.problem(pod, 1, "", "every container of the pod waits for another or runs once, and one of them has to hold the pod's network", "Remove After and Requires between them, or move a container out of the pod.")
			continue
		}
		owner := members[at]
		holder := q.services[owner.name]
		for _, member := range members {
			s := q.services[member.name]
			for _, key := range []string{"Network", "PublishPort", "NetworkAlias", "IP", "IP6"} {
				if e, ok := member.last("Container", key); ok {
					q.problem(member, e.line, key, "a container in a pod has the pod's network", "Set it in the .pod file.")
				}
			}
			q.podShared(pod, member, s)
		}
		for _, key := range keys(pod, "Pod") {
			entries := pod.all("Pod", key)
			e, _ := pod.last("Pod", key)
			list := func(to string) {
				q.words(pod, entries, false, whole, func(v string, at int, _ unitEntry) { add(holder, to, str(v, at)) })
			}
			switch key {
			case "PodName", "ServiceName", "Network", "NetworkAlias", "Volume", "IP", "IP6":
			case "PublishPort":
				q.words(pod, entries, true, whole, func(v string, at int, _ unitEntry) { add(holder, "ports", str(v, at)) })
			case "AddHost":
				list("extra_hosts")
			case "DNS":
				list("dns")
			case "DNSOption":
				list("dns_opt")
			case "DNSSearch":
				list("dns_search")
			case "HostName":
				put(holder, "hostname", str(q.text(pod, e, e.value, false), q.mark(pod, e.line, key)))
			case "Label":
				q.leftOut(pod, e, "there is no pod to carry it")
			case "ExitPolicy", "StopTimeout":
				q.leftOut(pod, e, "there is no pod to stop")
			case "ShmSize":
				q.leftOut(pod, e, "set shmSize on the service that needs it")
			case "UserNS", "UIDMap", "GIDMap", "SubUIDMap", "SubGIDMap":
				q.problem(pod, e.line, key, "user namespaces are not converted, and they decide which user owns the app's files", "Remove the line if the app can do without, then check who owns its files.")
			case "PodmanArgs", "GlobalArgs", "ContainersConfModule":
				q.problem(pod, e.line, key, "options given to Podman itself are not converted", "Write them with their Quadlet keys, or remove the line.")
			default:
				q.problem(pod, e.line, key, "this is not a key Quadlet has in [Pod]", "Correct or remove the line.")
			}
		}
		q.attach(pod, "Pod", holder)
		mode := get(holder, "network_mode")
		var others []string
		for _, member := range members {
			if member == owner {
				continue
			}
			others = append(others, member.base)
			s := q.services[member.name]
			// Containers of a host or a joined network need no holder.
			if mode != nil {
				put(s, "network_mode", mode)
				continue
			}
			put(s, "network_mode", str("service:"+owner.base, q.mark(member, 1, "Pod")))
		}
		if mode == nil && len(others) > 0 {
			q.once(pod.name, fmt.Sprintf("%s: Dill has no pods. %s holds the pod's network and its published ports, and %s joins it, so they still reach each other on localhost.", pod.name, owner.base, strings.Join(others, ", ")))
		}
	}
}

// podShared gives a member what the pod gives every container.
func (q *quadlet) podShared(pod, member *unitFile, s *yaml.Node) {
	q.words(pod, pod.all("Pod", "Volume"), true, whole, func(v string, at int, e unitEntry) { q.mount(pod, e, v, at, s) })
}

type link struct {
	required bool
	line     int
}

// dependencies writes depends_on from what the files say of each other.
func (q *quadlet) dependencies() {
	links := map[*unitFile]map[*unitFile]link{}
	join := func(from, to *unitFile, required bool, line int) {
		if from == to || !slices.Contains(q.containers, from) || !slices.Contains(q.containers, to) {
			return
		}
		if links[from] == nil {
			links[from] = map[*unitFile]link{}
		}
		was := links[from][to]
		links[from][to] = link{was.required || required, line}
	}
	strong := []string{"Requires", "BindsTo", "Requisite"}
	for _, u := range q.units {
		if u.kind != "container" && u.kind != "pod" {
			continue
		}
		var outside, unread []string
		for _, key := range keys(u, "Unit") {
			switch key {
			case "Description", "Documentation", "SourcePath":
				continue
			case "After", "Requires", "Wants", "BindsTo", "Requisite", "Upholds", "Before", "PartOf":
			default:
				unread = append(unread, key)
				continue
			}
			for _, e := range u.all("Unit", key) {
				for _, name := range listWords(e.value) {
					other := q.byName[name]
					if other == nil {
						if !slices.Contains(outside, name) {
							outside = append(outside, name)
						}
						continue
					}
					var targets []*unitFile
					switch other.kind {
					case "container":
						if !slices.Contains(q.containers, other) {
							outside = append(outside, name)
						}
						targets = []*unitFile{other}
					case "pod":
						targets = q.members(other)
					case "volume", "network", "image":
						continue // made before the containers
					default:
						outside = append(outside, name)
					}
					froms := []*unitFile{u}
					if u.kind == "pod" {
						froms = q.members(u)
					}
					for _, from := range froms {
						for _, to := range targets {
							switch {
							case from.value("Container", "Pod") != "" && from.value("Container", "Pod") == name:
							case key == "Before":
								join(to, from, false, e.line)
							case key != "PartOf":
								join(from, to, slices.Contains(strong, key), e.line)
							}
						}
					}
				}
			}
		}
		if len(outside) > 0 {
			q.once(u.name+" outside", fmt.Sprintf("%s: it depends on %s, which these files do not make, so that is left out: Dill waits for no systemd unit.", u.name, strings.Join(outside, ", ")))
		}
		if len(unread) > 0 {
			q.once(u.name+" unit", fmt.Sprintf("%s: left out of [Unit], as Dill has nothing for: %s.", u.name, strings.Join(unread, ", ")))
		}
	}
	for _, u := range q.containers {
		for section := range u.sections {
			if !slices.Contains([]string{"Container", "Unit", "Service", "Install", "Quadlet"}, section) && !strings.HasPrefix(section, "X-") {
				q.once(u.name+" "+section, u.name+": ["+section+"] is left out: a .container file does not have it.")
			}
		}
	}
	if cycle := q.cycle(links); cycle != "" {
		q.problem(nil, 0, "", "these containers wait for each other in a circle: "+cycle, "Remove one of their After, Requires or Network lines.")
		return
	}
	for _, from := range q.containers {
		for _, to := range q.containers {
			l, ok := links[from][to]
			if !ok {
				continue
			}
			condition := "service_started"
			switch {
			case to.value("Service", "Type") == "oneshot":
				condition = "service_completed_successfully"
			case strings.EqualFold(to.value("Container", "Notify"), "healthy"):
				condition = "service_healthy"
			}
			at := q.mark(from, l.line, "After")
			edge := q.mapNode(at)
			put(edge, "condition", str(condition, at))
			// Dill takes no optional wait for the one whose network is joined.
			mode := get(q.services[from.name], "network_mode")
			if !l.required && (mode == nil || mode.Value != "service:"+to.base) {
				put(edge, "required", tagged("!!bool", "false", at))
			}
			put(q.within(q.services[from.name], "depends_on", at), to.base, edge)
		}
	}
}

// cycle names containers that wait for each other, or is "".
func (q *quadlet) cycle(links map[*unitFile]map[*unitFile]link) string {
	state := map[*unitFile]int{}
	var path []string
	var walk func(*unitFile) string
	walk = func(u *unitFile) string {
		if state[u] == 1 {
			return strings.Join(append(path[slices.Index(path, u.base):], u.base), " → ")
		}
		if state[u] == 2 {
			return ""
		}
		state[u], path = 1, append(path, u.base)
		defer func() { state[u], path = 2, path[:len(path)-1] }()
		next := slices.Collect(maps.Keys(links[u]))
		// A container that joins another's network waits for it too.
		if mode := get(q.services[u.name], "network_mode"); mode != nil {
			if owner := q.byName[strings.TrimPrefix(mode.Value, "service:")+".container"]; owner != nil && strings.HasPrefix(mode.Value, "service:") {
				next = append(next, owner)
			}
		}
		slices.SortFunc(next, func(a, b *unitFile) int { return strings.Compare(a.name, b.name) })
		for _, o := range next {
			if found := walk(o); found != "" {
				return found
			}
		}
		return ""
	}
	for _, u := range q.containers {
		if found := walk(u); found != "" {
			return found
		}
	}
	return ""
}

// composeWords puts a problem's words in Quadlet's terms.
var composeWords = strings.NewReplacer("compose: ", "", "mem_limit", "Memory", "cap_add", "AddCapability", "cap_drop", "DropCapability",
	"pids_limit", "PidsLimit", "shm_size", "ShmSize", "working_dir", "WorkingDir", "container_name", "ContainerName",
	"extra_hosts", "AddHost", "network_mode", "Network", "stop_grace_period", "StopTimeout", "stop_signal", "StopSignal",
	"compose", "the files")

// convert hands the document to the Compose conversion, and puts what it says
// back in the files' terms.
func (q *quadlet) convert(schema string) (Result, error) {
	none := Result{EnvFiles: q.envFiles}
	if len(q.services) == 0 {
		if len(q.found) == 0 {
			q.problem(nil, 0, "", "there is no .container file, so nothing to run", "Add the .container files. A .kube or .build file alone is not converted.")
		}
		return none, q.found
	}
	doc := q.mapNode(0)
	services := q.mapNode(0)
	for _, u := range q.containers {
		put(services, u.base, q.services[u.name])
	}
	put(doc, "services", services)
	for key, section := range map[string]*yaml.Node{"volumes": q.volumes, "networks": q.networks} {
		if len(section.Content) > 0 {
			put(doc, key, section)
		}
	}
	stack := q.opts.Name
	if stack == "" {
		// A pod that holds every container names the stack.
		for _, u := range q.units {
			if u.kind == "pod" && !slices.ContainsFunc(q.containers, func(c *unitFile) bool { return c.value("Container", "Pod") != u.name }) {
				stack = u.base
			}
		}
	}
	options := Options{Name: stack, Engine: q.opts.Engine, VariablePrefix: q.opts.VariablePrefix, Environment: q.envValues,
		Comments: append(slices.Clone(q.opts.Comments), q.notes...)}
	out, err := convertDocument(doc, schema, options, bindPlace{})
	var problems Problems
	if errors.As(err, &problems) {
		for _, p := range problems {
			p.Quadlet, p.Advice = true, "Change or remove that line, and add the setting to the recipe afterwards if it has one for it."
			p.Message = composeWords.Replace(p.Message)
			if o, ok := q.origin(p.Line); ok {
				p.File, p.Line, p.Field = o.file, o.line, o.key
			} else {
				p.Line, p.Field = 0, ""
			}
			// A container without an image was reported already.
			if len(q.found) < MaxProblems && !slices.ContainsFunc(q.found, func(o *Problem) bool { return o.File == p.File && o.Line == p.Line }) {
				q.found = append(q.found, p)
			}
		}
	} else if err != nil {
		if len(q.found) == 0 {
			return none, ErrQuadletInvalid
		}
	}
	if len(q.found) > 0 {
		slices.SortStableFunc(q.found, func(a, b *Problem) int { return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line)) })
		return none, q.found
	}
	for i := range out.Secrets {
		if o, ok := q.origin(out.Secrets[i].Line); ok {
			out.Secrets[i].Line = o.line
		}
	}
	out.Secrets = append(out.Secrets, q.secrets...)
	out.EnvFiles = q.envFiles
	out.Quadlet = &Quadlet{Unfinished: q.unfinished}
	if q.opts.PinVolumes {
		slices.Sort(q.pinned)
		out.Volumes = slices.Compact(q.pinned)
		q.owners(out.Quadlet)
	}
	return out, nil
}

func (q *quadlet) origin(line int) (origin, bool) {
	if line < 1 || line > len(q.origins) {
		return origin{}, false
	}
	return q.origins[line-1], true
}

// owners are the units that hold the containers now.
func (q *quadlet) owners(out *Quadlet) {
	for _, u := range q.units {
		if u.kind != "pod" && !(u.kind == "container" && slices.Contains(q.containers, u)) {
			continue
		}
		out.Units = append(out.Units, u.serviceUnit())
		out.Files = append(out.Files, path.Join(u.dir, u.name))
	}
}
