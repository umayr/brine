//go:build linux || darwin

package host_test

import (
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeEngine answers what Docker and Podman are asked about themselves.
type fakeEngine struct {
	Socket string // unix:///...

	mu                            sync.Mutex
	daemonID, graphRoot, hostname string
	rootless                      bool
	uid                           int
	volumes                       map[string]map[string]string // name: labels
	containers                    []any                        // running, of no stack
	// stopped are containers of no stack that have exited, and what each
	// mounts: name to volume.
	stopped  map[string]string
	networks map[string]map[string]string // name: labels
	ipam     map[string]json.RawMessage   // of the networks an up made
	deleted  []string
	// beforeCreate runs, once, as a volume create arrives: what another program
	// did between this one's inspect and its create.
	beforeCreate func()
	creates      int
	podman       string         // its version
	info         map[string]any // more of what Docker's /info says
}

func (f *fakeEngine) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func newFakeEngine(t *testing.T) *fakeEngine {
	t.Helper()
	// A socket path has to be short.
	dir, err := os.MkdirTemp("", "d")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeEngine{Socket: "unix://" + path, podman: "5.5.0", daemonID: "DAEMON:ONE", graphRoot: "/var/lib/containers/storage", hostname: "one", uid: 1000, volumes: map[string]map[string]string{}}
	server := &http.Server{Handler: http.HandlerFunc(f.serve)}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return f
}

func (f *fakeEngine) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Api-Version", "1.45")
	w.Header().Set("Libpod-Api-Version", f.podman)
	w.Header().Set("Content-Type", "application/json")
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	switch {
	case strings.Contains(r.URL.Path, "/volumes"):
		f.serveVolume(w, r, reply)
	case strings.Contains(r.URL.Path, "/networks"):
		f.serveNetwork(w, r, reply)
	case strings.HasSuffix(r.URL.Path, "/images/json"):
		reply([]any{})
	case strings.Contains(r.URL.Path, "/images/"):
		w.WriteHeader(http.StatusNotFound)
		reply(map[string]any{"message": "no such image", "cause": "no such image", "response": 404})
	case strings.HasSuffix(r.URL.Path, "/containers/json") && f.stopped != nil:
		f.serveStopped(r, reply)
	case strings.HasSuffix(r.URL.Path, "/containers/json"):
		// A listing filtered to a stack finds none of them.
		if f.containers == nil || r.URL.Query().Get("filters") != "" {
			reply([]any{})
		} else {
			reply(f.containers)
		}
	case strings.HasSuffix(r.URL.Path, "/_ping"):
		w.Write([]byte("OK"))
	case strings.HasSuffix(r.URL.Path, "/libpod/info"):
		reply(map[string]any{
			"host": map[string]any{
				"hostname":   f.hostname,
				"security":   map[string]any{"rootless": f.rootless},
				"idMappings": map[string]any{"uidmap": []map[string]int{{"container_id": 0, "host_id": f.uid, "size": 1}}},
			},
			"store": map[string]any{"graphRoot": f.graphRoot},
		})
	case strings.HasSuffix(r.URL.Path, "/version"):
		reply(map[string]any{})
	case strings.HasSuffix(r.URL.Path, "/info"):
		options := []string{"name=seccomp"}
		if f.rootless {
			options = append(options, "name=rootless")
		}
		info := map[string]any{"ID": f.daemonID, "OSType": "linux", "SecurityOptions": options,
			"host": map[string]any{"security": map[string]any{"rootless": f.rootless}}}
		maps.Copy(info, f.info)
		reply(info)
	default:
		http.NotFound(w, r)
	}
}

// serveVolume keeps volumes for both engines' APIs, enough for the state
// marker: inspect, create, remove and list.
func (f *fakeEngine) serveVolume(w http.ResponseWriter, r *http.Request, reply func(any)) {
	_, rest, _ := strings.Cut(r.URL.Path, "/volumes")
	name := strings.TrimSuffix(strings.TrimPrefix(rest, "/"), "/json")
	volume := func(name string) map[string]any {
		return map[string]any{"Name": name, "Labels": f.volumes[name], "Driver": "local"}
	}
	switch {
	case r.Method == http.MethodPost && name == "create":
		var body struct {
			Name   string
			Labels map[string]string
		}
		json.NewDecoder(r.Body).Decode(&body)
		f.creates++
		if hook := f.beforeCreate; hook != nil {
			f.beforeCreate = nil
			hook()
		}
		// A name that is taken: Podman refuses, Docker answers with the volume
		// that has it. Neither changes its labels.
		_, taken := f.volumes[body.Name]
		if taken && strings.Contains(r.URL.Path, "/libpod/") {
			w.WriteHeader(http.StatusInternalServerError)
			reply(map[string]any{"message": "volume with name " + body.Name + " already exists: volume already exists", "cause": "volume already exists", "response": 500})
			return
		}
		if !taken {
			f.volumes[body.Name] = body.Labels
		}
		w.WriteHeader(http.StatusCreated)
		reply(volume(body.Name))
	case (name == "" || name == "json") && r.Method == http.MethodGet:
		list := []map[string]any{}
		for name := range f.volumes {
			list = append(list, volume(name))
		}
		if strings.Contains(r.URL.Path, "/libpod/") {
			reply(list)
		} else {
			reply(map[string]any{"Volumes": list})
		}
	case f.volumes[name] == nil:
		w.WriteHeader(http.StatusNotFound)
		reply(map[string]any{"message": "no such volume", "cause": "no such volume", "response": 404})
	case r.Method == http.MethodDelete:
		f.deleted = append(f.deleted, name)
		delete(f.volumes, name)
		w.WriteHeader(http.StatusNoContent)
	default:
		reply(volume(name))
	}
}

func (f *fakeEngine) serveStopped(r *http.Request, reply func(any)) {
	filter := r.URL.Query().Get("filters")
	list := []map[string]any{}
	for name, volume := range f.stopped {
		if filter != "" && !strings.Contains(filter, `"volume"`) || strings.Contains(filter, `"volume"`) && !strings.Contains(filter, `"`+volume+`"`) {
			continue
		}
		c := map[string]any{"Id": name, "State": "exited", "Names": []string{name}}
		if !strings.Contains(r.URL.Path, "/libpod/") {
			c["Names"] = []string{"/" + name}
			c["Mounts"] = []map[string]string{{"Type": "volume", "Name": volume}}
		}
		list = append(list, c)
	}
	reply(list)
}

func (f *fakeEngine) serveNetwork(w http.ResponseWriter, r *http.Request, reply func(any)) {
	_, rest, _ := strings.Cut(r.URL.Path, "/networks")
	name := strings.TrimSuffix(strings.TrimPrefix(rest, "/"), "/json")
	libpod := strings.Contains(r.URL.Path, "/libpod/")
	network := func(name string) map[string]any {
		if libpod {
			return map[string]any{"name": name, "id": "id-" + name, "driver": "bridge", "labels": f.networks[name]}
		}
		return map[string]any{"Name": name, "Id": "id-" + name, "Driver": "bridge", "Labels": f.networks[name], "IPAM": f.ipam[name]}
	}
	switch {
	case (name == "" || name == "json") && r.Method == http.MethodGet:
		list := []map[string]any{}
		for name := range f.networks {
			list = append(list, network(name))
		}
		reply(list)
	case r.Method == http.MethodDelete:
		name = strings.TrimPrefix(name, "id-")
		f.deleted = append(f.deleted, "network "+name)
		delete(f.networks, name)
		if libpod {
			reply([]map[string]any{{"Name": name}})
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
	case f.networks[name] == nil:
		w.WriteHeader(http.StatusNotFound)
		reply(map[string]any{"message": "no such network", "cause": "no such network", "response": 404})
	default:
		reply(network(name))
	}
}
