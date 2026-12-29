// Package enginefake is a stand-in for an engine's Docker-compatible API, for
// tests of the agent and of the engine that talks to it.
package enginefake

import (
	"cmp"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
)

var (
	ContainerID = strings.Repeat("a", 64)
	ManagedID   = strings.Repeat("b", 64)
	ImageID     = "sha256:" + strings.Repeat("c", 64)
)

// Planted stands for a secret: it is in environment values and error texts,
// and must never reach Brine.
const Planted = "PLANTED-SECRET-VALUE"

var versionPrefix = regexp.MustCompile(`^/v[0-9.]+`)

// Engine speaks enough of the Docker API for the agent's calls.
type Engine struct {
	mu         sync.Mutex
	Down       bool
	API        string // the API version, when not a current one
	ID         string
	Changes    []string
	Pull       string
	PullAuth   string
	Images     int
	Following  chan struct{} // receives when a followed log stream is abandoned
	Rootless   bool
	UID        uint32
	NoUser     bool // the uidmap has no entry for container ID 0
	Hung       bool // the engine accepts requests and never answers
	PullHangs  bool // a pull sends its progress and never ends
	PullStatus int  // a pull is refused with this HTTP status and a one-line message, as Podman does
	StopHangs  bool // a stop is never confirmed
	// Health is the running container's health as Docker's list reports it,
	// in Status ("Up 1 second (unhealthy)"). PodmanHealth reports it as Podman
	// does instead: Status says only "Up 1 second", and Podman's own list has
	// it. Without PodmanHealth that list is missing, as on Docker.
	Health       string
	PodmanHealth string
	// Volumes is the answer to the volume list, which fails when it is empty.
	Volumes string
	// Mounts are those of the running container, as the list has them.
	Mounts []map[string]any
}

func (f *Engine) Set(change func(*Engine)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *Engine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	api := cmp.Or(f.API, "1.47")
	down, id, images, pull := f.Down, f.ID, f.Images, f.Pull
	rootless, uid, noUser := f.Rootless, f.UID, f.NoUser
	hung, hangs, stopHangs, pullStatus := f.Hung, f.PullHangs, f.StopHangs, f.PullStatus
	health, podmanHealth := f.Health, f.PodmanHealth
	volumes, mounts := f.Volumes, f.Mounts
	f.mu.Unlock()
	if hung {
		<-r.Context().Done()
		return
	}
	if down {
		if connection, _, err := w.(http.Hijacker).Hijack(); err == nil {
			connection.Close()
		}
		return
	}
	path := versionPrefix.ReplaceAllString(r.URL.Path, "")
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	missing := func() {
		w.WriteHeader(http.StatusNotFound)
		reply(map[string]string{"message": "no such thing " + Planted})
	}
	labels := map[string]string{}
	if strings.Contains(path, ManagedID) {
		labels = map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "web"}
	}
	switch {
	case path == "/_ping":
		w.Header().Set("Api-Version", api)
	case path == "/info":
		reply(map[string]any{"ID": id, "Name": "nas", "OperatingSystem": "Debian 13", "OSVersion": "13", "Architecture": "x86_64", "NCPU": 4, "MemTotal": 8 << 30, "DockerRootDir": "/var/lib/docker"})
	case path == "/libpod/info":
		zero := 0
		if noUser {
			zero = 2
		}
		reply(map[string]any{"store": map[string]any{"graphRoot": "/var/lib/containers/storage"}, "host": map[string]any{
			"security":   map[string]any{"rootless": rootless},
			"idMappings": map[string]any{"uidmap": []map[string]any{{"container_id": 1, "host_id": 100000}, {"container_id": zero, "host_id": uid}}}}})
	case path == "/version":
		reply(map[string]any{"Version": "29.0.0"})
	case path == "/containers/json":
		status := "Up 1 second"
		switch health {
		case "starting":
			status += " (health: starting)"
		case "":
		default:
			status += " (" + health + ")"
		}
		reply([]map[string]any{{"Id": ContainerID, "Names": []string{"/web"}, "Image": "nginx", "ImageID": ImageID, "State": "running", "Status": status, "Created": 1700000000, "Labels": map[string]string{"app": "x"}, "Mounts": mounts}})
	case path == "/libpod/containers/json":
		if podmanHealth == "" {
			missing()
			return
		}
		reply([]map[string]any{{"Id": ContainerID, "Status": podmanHealth}})
	case strings.HasSuffix(path, "/logs"):
		if asked := resolve(strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/logs")); asked != ContainerID && asked != ManagedID {
			missing()
			return
		}
		frame := func(text string) {
			header := make([]byte, 8)
			header[0] = 1
			binary.BigEndian.PutUint32(header[4:], uint32(len(text)))
			_, _ = w.Write(append(header, text...))
			w.(http.Flusher).Flush()
		}
		if r.URL.Query().Get("timestamps") == "1" {
			frame("2026-01-02T03:04:05.000000006Z hello\n")
		} else {
			frame("hello\n")
		}
		if r.URL.Query().Get("follow") == "1" {
			<-r.Context().Done()
			select {
			case f.Following <- struct{}{}:
			default:
			}
		}
	case strings.HasSuffix(path, "/stats"):
		reply(map[string]any{"read": "2026-01-02T03:04:05Z",
			"cpu_stats":    map[string]any{"cpu_usage": map[string]any{"total_usage": 200}, "system_cpu_usage": 2000, "online_cpus": 4},
			"precpu_stats": map[string]any{"cpu_usage": map[string]any{"total_usage": 100}, "system_cpu_usage": 1000},
			"memory_stats": map[string]any{"usage": 1024, "limit": 4096},
			"networks":     map[string]any{"eth0": map[string]any{"rx_bytes": 5, "tx_bytes": 7}}})
	case strings.HasSuffix(path, "/json") && strings.HasPrefix(path, "/containers/"):
		asked := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json")
		asked = resolve(asked)
		if asked != ContainerID && asked != ManagedID {
			missing()
			return
		}
		reply(map[string]any{"Id": asked, "Name": "/web", "Image": ImageID, "Created": "2026-01-02T03:04:05Z", "RestartCount": 3,
			"Path": "nginx", "Args": []string{"-g", "daemon off;"},
			"State":           map[string]any{"Status": "running", "Running": true},
			"Config":          map[string]any{"Image": "nginx", "Labels": labels, "Env": []string{"TOKEN=" + Planted, "A=" + Planted + "=more", "BARE", "TOKEN=again"}},
			"NetworkSettings": map[string]any{"Ports": map[string]any{}, "Networks": map[string]any{}},
			"Mounts":          []any{}})
	case strings.HasSuffix(path, "/stop") && stopHangs:
		f.Set(func(f *Engine) { f.Changes = append(f.Changes, "stop") })
		<-r.Context().Done()
	case strings.HasPrefix(path, "/containers/") && r.Method == http.MethodPost:
		f.Set(func(f *Engine) { f.Changes = append(f.Changes, path[strings.LastIndex(path, "/")+1:]) })
		w.WriteHeader(http.StatusNoContent)
	case path == "/images/json":
		list := make([]map[string]any, max(images, 1))
		for i := range list {
			list[i] = map[string]any{"Id": ImageID, "RepoTags": []string{"<none>:<none>", "nginx:" + strings.Repeat("t", 100)}, "Size": 10, "Created": 1700000000}
		}
		reply(list)
	case path == "/images/create":
		f.Set(func(f *Engine) { f.PullAuth = r.Header.Get("X-Registry-Auth") })
		if pullStatus != 0 {
			w.WriteHeader(pullStatus)
			reply(map[string]string{"message": "refused " + Planted})
			return
		}
		_, _ = io.WriteString(w, pull)
		if hangs {
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	case path == "/images/"+ImageID && r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusConflict)
		reply(map[string]string{"message": "in use " + Planted})
	case path == "/networks":
		reply([]map[string]any{{"Id": "n1", "Name": "bridge", "Driver": "bridge", "Scope": "local"}})
	case path == "/volumes" && volumes != "":
		_, _ = io.WriteString(w, volumes)
	case path == "/volumes":
		w.WriteHeader(http.StatusInternalServerError)
		reply(map[string]string{"message": Planted})
	default:
		missing()
	}
}

// New returns a healthy engine.
func New() *Engine {
	return &Engine{ID: "ENGINE-ONE", Pull: `{"status":"Pulling"}` + "\r\n" + `{"status":"Done"}` + "\r\n", Following: make(chan struct{}, 8)}
}

// resolve takes a name or the start of an ID, as an engine does.
func resolve(ref string) string {
	if ref == "web" || len(ref) >= 12 && strings.HasPrefix(ContainerID, ref) {
		return ContainerID
	}
	return ref
}
