//go:build linux || darwin

package host_test

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/pkg/stdcopy"

	"github.com/umayr/brine/dill/host"
)

// upEngine is a Docker engine with enough of the API for a whole Up, so that
// the real adapter and the journal's recorders are what is tested. Any one call
// can be made to fail, hang or lose its answer.
type upEngine struct {
	Socket string

	mu         sync.Mutex
	base       *fakeEngine // volumes and networks
	containers map[string]*upContainer
	seq        int
	clock      int

	// calls counts the requests since arm, and at is the one that goes wrong.
	calls, at int
	fault     fault
	faulted   string // what the faulted request was
	overran   string // a hung request the caller never gave up on
	log       []string
	// refuse fails each matching request, as an engine that answers no.
	refuse func(method, path string) bool
	// breaks, if set, says how each matching request goes wrong.
	breaks func(method, path string) fault
	// arrives is told of each request before it is served.
	arrives func(method, path string)
	// restores is how long a restore command runs.
	restores time.Duration
	// missing are the images that are not there until pulled. A pull takes
	// pullTakes, or with pullHangs never returns.
	missing   map[string]bool
	pullTakes time.Duration
	pullHangs bool
	// pulls, if set, gets each pull's image and login header, and returns the
	// error the engine reports of it, if any.
	pulls func(image, auth string) string
	// tags are the images that a tag has moved to, by reference.
	tags map[string]string
	// ends, if set, is what a starting container of the stack ends with at
	// once, or nil for one that stays up, and logs is what a container wrote.
	ends func(*upContainer) *upEnd
	logs string
	// health, if set, is what the health check of a container says.
	health func(*upContainer) string
	// hangs, if set, says which job containers keep running until stopped.
	hangs func(*upContainer) bool
	// started, if set, is told of each container as it has started. realTime
	// stamps them with the clock of this machine.
	started  func(*upContainer)
	realTime bool
	// fullPools refuses a network that names no subnet, as an engine does
	// whose own address pools are used up.
	fullPools bool
	// execs says how a command run in a container ends, ran lists those asked
	// for as "container command", and execEnded is how each is to end.
	execs     func(c *upContainer, command []string) execEnds
	ran       []string
	execEnded map[string]execEnds
}

// execEnds is how a command run in a container ends.
type execEnds struct {
	code int
	out  string
	hang bool
}

type upEnd struct {
	code int
	oom  bool
}

type fault string

const (
	faultFail fault = "fail" // the engine answers with an error, and did nothing
	faultHang fault = "hang" // no answer until the caller gives up
	faultLost fault = "lost" // done, and the answer never arrives
)

// hangLimit is past every deadline the test requests set.
const hangLimit = 4 * time.Second

// pullHangLimit is past the time limit of a pull.
const pullHangLimit = 20 * time.Second

type upContainer struct {
	id, name  string
	config    map[string]json.RawMessage
	image     string
	imageID   string
	labels    map[string]string
	status    string // created, running, exited
	startedAt string
	// finishedAt is when a stop ended it.
	finishedAt string
	starts     int
	end        *upEnd
	// read is what the container saw of the files at its last start.
	read string
}

func imageID(ref string) string {
	if strings.HasPrefix(ref, "sha256:") {
		return ref
	}
	sum := sha256.Sum256([]byte(ref))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (e *upEngine) idOf(ref string) string {
	return cmp.Or(e.tags[ref], imageID(ref))
}

func newUpEngine(t *testing.T) *upEngine {
	t.Helper()
	dir, err := os.MkdirTemp("", "u")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	e := &upEngine{Socket: "unix://" + path, containers: map[string]*upContainer{},
		base: &fakeEngine{daemonID: "DAEMON:ONE", hostname: "one", uid: 1000, volumes: map[string]map[string]string{}, networks: map[string]map[string]string{}}}
	server := &http.Server{Handler: e}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return e
}

// arm makes the at-th request from now on go wrong. 0 is none.
func (e *upEngine) arm(at int, how fault) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls, e.at, e.fault, e.faulted, e.overran, e.log = 0, at, how, "", "", nil
}

func (e *upEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	if e.arrives != nil {
		e.arrives(r.Method, r.URL.Path)
	}
	e.mu.Lock()
	e.calls++
	what := r.Method + " " + r.URL.Path
	e.log = append(e.log, what)
	if strings.HasSuffix(r.URL.Path, "/images/create") && (e.pullTakes > 0 || e.pullHangs) {
		takes, hangs := e.pullTakes, e.pullHangs
		e.mu.Unlock()
		if hangs {
			takes = pullHangLimit
		}
		select {
		case <-r.Context().Done():
			panic(http.ErrAbortHandler)
		case <-time.After(takes):
		}
		if hangs {
			e.mu.Lock()
			e.overran = what
			e.mu.Unlock()
			panic(http.ErrAbortHandler)
		}
		e.mu.Lock()
	}
	if strings.HasSuffix(r.URL.Path, "/images/create") {
		name := strings.TrimPrefix(r.URL.Query().Get("fromImage"), "docker.io/library/")
		tag := r.URL.Query().Get("tag")
		delete(e.missing, name+":"+tag)
		if tag == "latest" {
			delete(e.missing, name)
		}
	}
	broken := fault("")
	if e.calls == e.at {
		broken, e.faulted = e.fault, what
	}
	if broken == "" && e.refuse != nil && e.refuse(r.Method, r.URL.Path) {
		broken = faultFail
	}
	if broken == "" && e.breaks != nil {
		broken = e.breaks(r.Method, r.URL.Path)
	}
	switch broken {
	case faultFail:
		e.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]any{"message": "planted failure"})
		return
	case faultHang:
		e.mu.Unlock()
		select {
		case <-r.Context().Done():
		case <-time.After(hangLimit):
			e.mu.Lock()
			e.overran = what
			e.mu.Unlock()
		}
		panic(http.ErrAbortHandler)
	case faultLost:
		e.serve(discard{}, r, body)
		e.mu.Unlock()
		panic(http.ErrAbortHandler)
	}
	defer e.mu.Unlock()
	e.serve(w, r, body)
}

// discard is where the answer of a request that loses it goes.
type discard struct{}

func (discard) Header() http.Header         { return http.Header{} }
func (discard) Write(b []byte) (int, error) { return len(b), nil }
func (discard) WriteHeader(int)             {}

func (e *upEngine) find(ref string) *upContainer {
	if c := e.containers[ref]; c != nil {
		return c
	}
	for _, c := range e.containers {
		if c.name == ref || len(ref) >= 12 && strings.HasPrefix(c.id, ref) {
			return c
		}
	}
	return nil
}

func (e *upEngine) sorted() []*upContainer {
	out := slices.Collect(maps.Values(e.containers))
	slices.SortFunc(out, func(a, b *upContainer) int { return strings.Compare(a.name, b.name) })
	return out
}

func notFound(w http.ResponseWriter, what string) {
	w.WriteHeader(http.StatusNotFound)
	json.NewEncoder(w).Encode(map[string]any{"message": "no such " + what})
}

func (e *upEngine) now() string {
	if e.realTime {
		return time.Now().UTC().Format(time.RFC3339Nano)
	}
	e.clock++
	return time.Date(2030, 1, 1, 0, 0, e.clock, 0, time.UTC).Format(time.RFC3339Nano)
}

func (e *upEngine) serve(w http.ResponseWriter, r *http.Request, body []byte) {
	w.Header().Set("Api-Version", "1.45")
	w.Header().Set("Content-Type", "application/json")
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	path := r.URL.Path
	if rest, ok := strings.CutPrefix(path, "/v"); ok {
		if _, after, found := strings.Cut(rest, "/"); found {
			path = "/" + after
		}
	}
	part := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case part[0] == "containers" && path == "/containers/json":
		e.list(r, reply)
	case part[0] == "containers" && path == "/containers/create":
		e.create(w, r, body, reply)
	case part[0] == "exec" && len(part) == 3:
		e.exec(w, part[1], part[2], reply)
	case part[0] == "containers":
		c := e.find(part[1])
		if c == nil {
			notFound(w, "container")
			return
		}
		verb := ""
		if len(part) > 2 {
			verb = part[2]
		}
		switch {
		case r.Method == http.MethodDelete:
			delete(e.containers, c.id)
			w.WriteHeader(http.StatusNoContent)
		case verb == "json":
			reply(e.inspect(c))
		case verb == "start":
			e.start(c)
			w.WriteHeader(http.StatusNoContent)
		case verb == "stop":
			if c.status == "running" {
				c.status, c.finishedAt = "exited", e.now()
			}
			w.WriteHeader(http.StatusNoContent)
		case verb == "update":
			reply(map[string]any{})
		case verb == "exec":
			var request struct{ Cmd []string }
			json.Unmarshal(body, &request)
			e.ran = append(e.ran, c.name+" "+strings.Join(request.Cmd, " "))
			var ends execEnds
			if e.execs != nil {
				ends = e.execs(c, request.Cmd)
			}
			e.seq++
			id := fmt.Sprintf("exec%d", e.seq)
			if e.execEnded == nil {
				e.execEnded = map[string]execEnds{}
			}
			e.execEnded[id] = ends
			w.WriteHeader(http.StatusCreated)
			reply(map[string]any{"Id": id})
		case verb == "wait":
			// Unlocked while it waits, so that the container can be stopped.
			for c.status == "running" && e.hangs != nil && e.hangs(c) {
				e.mu.Unlock()
				select {
				case <-r.Context().Done():
					e.mu.Lock()
					return
				case <-time.After(10 * time.Millisecond):
				}
				e.mu.Lock()
			}
			var command []string
			json.Unmarshal(c.config["Cmd"], &command)
			if e.restores > 0 && slices.Contains(command, "load") {
				// Held under the lock: nothing else calls while one runs.
				select {
				case <-r.Context().Done():
					return
				case <-time.After(e.restores):
				}
			}
			reply(map[string]any{"StatusCode": c.exit()})
		case verb == "logs":
			w.Header().Set("Content-Type", "application/vnd.docker.multiplexed-stream")
			stdcopy.NewStdWriter(w, stdcopy.Stdout).Write([]byte(e.logs))
		case verb == "rename":
			c.name = r.URL.Query().Get("name")
			w.WriteHeader(http.StatusNoContent)
		default:
			notFound(w, "endpoint")
		}
	case part[0] == "images" && path == "/images/create" && e.pulls != nil:
		reply(map[string]any{"status": "Pull complete", "error": e.pulls(r.URL.Query().Get("fromImage"), r.Header.Get("X-Registry-Auth"))})
	case part[0] == "images" && path == "/images/create":
		reply(map[string]any{"status": "Pull complete"})
	case part[0] == "images" && path == "/images/json":
		reply([]any{})
	case part[0] == "images" && part[len(part)-1] == "tag":
		w.WriteHeader(http.StatusCreated)
	case part[0] == "images" && r.Method == http.MethodDelete:
		reply([]any{})
	case part[0] == "images":
		ref := strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/json")
		if e.missing[ref] {
			notFound(w, "image")
			return
		}
		reply(map[string]any{"Id": e.idOf(ref), "Os": "linux", "Architecture": runtime.GOARCH, "Config": map[string]any{}})
	case part[0] == "networks" && path == "/networks/create":
		var request struct {
			Name   string
			Labels map[string]string
			IPAM   json.RawMessage
		}
		json.Unmarshal(body, &request)
		if e.fullPools && !strings.Contains(string(request.IPAM), `"Subnet"`) {
			w.WriteHeader(http.StatusInternalServerError)
			reply(map[string]any{"message": "all predefined address pools have been fully subnetted"})
			return
		}
		e.base.networks[request.Name] = request.Labels
		if e.base.ipam == nil {
			e.base.ipam = map[string]json.RawMessage{}
		}
		e.base.ipam[request.Name] = request.IPAM
		w.WriteHeader(http.StatusCreated)
		reply(map[string]any{"Id": "id-" + request.Name})
	default:
		e.base.serve(w, r)
		w.Header().Set("Api-Version", "1.45")
	}
}

// exec serves the start and the inspect of a command run in a container. The
// output of one that hangs stays open until the caller hangs up.
func (e *upEngine) exec(w http.ResponseWriter, id, verb string, reply func(any)) {
	ends := e.execEnded[id]
	if verb == "json" {
		reply(map[string]any{"ID": id, "Running": false, "ExitCode": ends.code})
		return
	}
	conn, buf, err := w.(http.Hijacker).Hijack()
	if err != nil {
		panic(err)
	}
	buf.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.multiplexed-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
	if ends.out != "" {
		stdcopy.NewStdWriter(buf, stdcopy.Stdout).Write([]byte(ends.out))
	}
	buf.Flush()
	if ends.hang {
		go func() {
			io.Copy(io.Discard, conn)
			conn.Close()
		}()
		return
	}
	conn.Close()
}

func (e *upEngine) create(w http.ResponseWriter, r *http.Request, body []byte, reply func(any)) {
	name := r.URL.Query().Get("name")
	if name != "" && e.find(name) != nil {
		w.WriteHeader(http.StatusConflict)
		reply(map[string]any{"message": "the name is in use"})
		return
	}
	var config map[string]json.RawMessage
	var typed struct {
		Image  string
		Labels map[string]string
	}
	json.Unmarshal(body, &config)
	json.Unmarshal(body, &typed)
	e.seq++
	sum := sha256.Sum256(fmt.Appendf(nil, "container %d", e.seq))
	id := hex.EncodeToString(sum[:])
	if name == "" {
		name = "unnamed-" + id[:12]
	}
	e.containers[id] = &upContainer{id: id, name: name, config: config, image: typed.Image, imageID: e.idOf(typed.Image), labels: typed.Labels, status: "created"}
	w.WriteHeader(http.StatusCreated)
	reply(map[string]any{"Id": id})
}

func (e *upEngine) mounts(c *upContainer) []map[string]any {
	var hostConfig struct {
		Mounts []struct {
			Type, Source, Target string
			ReadOnly             bool
		}
	}
	json.Unmarshal(c.config["HostConfig"], &hostConfig)
	out := []map[string]any{}
	for _, m := range hostConfig.Mounts {
		item := map[string]any{"Type": m.Type, "Source": m.Source, "Destination": m.Target, "RW": !m.ReadOnly}
		if m.Type == "volume" {
			item["Name"] = m.Source
		}
		out = append(out, item)
	}
	return out
}

// start reads the bound files, as a process does when it starts.
func (e *upEngine) start(c *upContainer) {
	if c.status == "running" {
		return
	}
	c.status, c.startedAt, c.finishedAt, c.end = "running", e.now(), "", nil
	c.starts++
	if e.started != nil {
		defer e.started(c)
	}
	c.read = ""
	for _, m := range e.mounts(c) {
		if m["Type"] == "bind" {
			data, _ := os.ReadFile(m["Source"].(string))
			c.read += string(data)
		}
	}
	// A job or snapshot container ends by itself.
	if e.hangs != nil && e.hangs(c) {
		return
	}
	if strings.HasPrefix(c.name, "dill-") || c.labels["dill.job"] != "" || c.labels["dill.managed"] != "true" && c.labels["com.docker.compose.project"] == "" {
		c.status = "exited"
	} else if e.ends != nil {
		if c.end = e.ends(c); c.end != nil {
			c.status = "exited"
		}
	}
}

// exit is what the container's command ends with: only false fails.
func (c *upContainer) exit() int {
	if c.end != nil {
		return c.end.code
	}
	if string(c.config["Cmd"]) == `["false"]` {
		return 1
	}
	return 0
}

func (e *upEngine) inspect(c *upContainer) map[string]any {
	config := map[string]any{}
	for k, v := range c.config {
		if k != "HostConfig" && k != "NetworkingConfig" {
			config[k] = v
		}
	}
	hostConfig := map[string]any{}
	json.Unmarshal(c.config["HostConfig"], &hostConfig)
	var networking struct {
		EndpointsConfig map[string]json.RawMessage
	}
	json.Unmarshal(c.config["NetworkingConfig"], &networking)
	networks := networking.EndpointsConfig
	if networks == nil {
		networks = map[string]json.RawMessage{}
	}
	state := map[string]any{"Status": c.status, "Running": c.status == "running", "StartedAt": c.startedAt, "FinishedAt": c.finishedAt, "ExitCode": c.exit(), "OOMKilled": c.end != nil && c.end.oom}
	if e.health != nil {
		state["Health"] = map[string]any{"Status": e.health(c)}
	}
	return map[string]any{"Id": c.id, "Name": "/" + c.name, "Created": "2030-01-01T00:00:00Z", "Image": c.imageID,
		"State":  state,
		"Config": config, "HostConfig": hostConfig, "Mounts": e.mounts(c),
		"NetworkSettings": map[string]any{"Networks": networks}}
}

func (e *upEngine) list(r *http.Request, reply func(any)) {
	var filters map[string]map[string]bool
	json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters)
	all := r.URL.Query().Get("all") == "1"
	list := []map[string]any{}
next:
	for _, c := range e.sorted() {
		if !all && c.status != "running" {
			continue
		}
		for label := range filters["label"] {
			key, value, valued := strings.Cut(label, "=")
			if got, ok := c.labels[key]; !ok || valued && got != value {
				continue next
			}
		}
		for id := range filters["id"] {
			if !strings.HasPrefix(c.id, id) {
				continue next
			}
		}
		for name := range filters["name"] {
			if !strings.Contains(c.name, strings.Trim(name, "^$/")) {
				continue next
			}
		}
		list = append(list, map[string]any{"Id": c.id, "Names": []string{"/" + c.name}, "Image": c.image, "ImageID": c.imageID,
			"Labels": c.labels, "State": c.status, "Status": c.status, "Mounts": e.mounts(c), "Ports": []any{}})
	}
	reply(list)
}

// upRig is a stack on an upEngine.
type upRig struct {
	t              *testing.T
	engine         *upEngine
	h              *host.Host
	root, bindRoot string
	vars           map[string]string
	rollback       bool
	prune          bool
	options        host.Options
	restore        map[string]string
	images         map[string]string // pins, which a restore needs
	timeout        time.Duration
}

func newUpRig(t *testing.T, recipe string, files map[string]string, set ...func(*host.Options)) *upRig {
	t.Helper()
	pkl := pklOptions(t)
	engine := newUpEngine(t)
	options := engineOptions(t, host.Docker, engine.Socket)
	options.PklPath = pkl.PklPath
	secrets, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	options.SecretsDir = filepath.Join(secrets, "files")
	for _, change := range set {
		change(&options)
	}
	h, err := host.Open(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	schema, err := os.ReadFile("../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]string{"dill.pkl": string(schema), "app/main.pkl": recipe}
	maps.Copy(all, files)
	root, err := filepath.EvalSymlinks(project(t, all))
	if err != nil {
		t.Fatal(err)
	}
	bindRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &upRig{t: t, engine: engine, h: h, options: options, root: root, bindRoot: bindRoot, vars: map[string]string{"VERSION": "1"}}
}

func (r *upRig) write(rel, body string) {
	r.t.Helper()
	p := filepath.Join(r.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *upRig) request() host.Request {
	return host.Request{Action: host.Up, Stack: "app", Rollback: r.rollback, Prune: r.prune, Restore: maps.Clone(r.restore), Images: maps.Clone(r.images), Timeout: cmp.Or(r.timeout, 3*time.Second),
		Recipe: &host.Recipe{Root: r.root, Entrypoint: "app/main.pkl", BindRoot: r.bindRoot, ShipBinds: true, Variables: maps.Clone(r.vars)}}
}

func newID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (r *upRig) plan() (host.Plan, error) { return r.h.Plan(context.Background(), r.request()) }

// apply sends a reviewed plan, with the at-th engine request of it going wrong.
func (r *upRig) apply(plan host.Plan, at int, how fault) (host.Result, error) {
	r.engine.arm(at, how)
	defer func() {
		r.engine.mu.Lock()
		r.engine.at = 0
		r.engine.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := r.h.Apply(ctx, host.ApplyRequest{RequestID: newID(), Request: r.request(), Digest: plan.Digest}, nil)
	if ctx.Err() != nil {
		r.t.Errorf("Apply did not end by itself; faulted %q", r.engine.faulted)
	}
	return res, err
}

// up plans and applies, with nothing going wrong.
func (r *upRig) up() host.Result {
	r.t.Helper()
	plan, err := r.plan()
	if err != nil {
		r.t.Fatal("plan: ", err, detailOf(err))
	}
	res, err := r.apply(plan, 0, "")
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		r.t.Fatal("apply: ", err, detailOf(err), res)
	}
	return res
}

// container is what the engine has under a service's name.
func (r *upRig) container(service string) upContainer {
	r.engine.mu.Lock()
	defer r.engine.mu.Unlock()
	if c := r.engine.find("app_" + service); c != nil {
		return *c
	}
	return upContainer{}
}
