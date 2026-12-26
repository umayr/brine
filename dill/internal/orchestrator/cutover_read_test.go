package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/docker/docker/client"
)

// cutoverReader is the read surface both adapters add for `dill cutover`.
type cutoverReader interface {
	InspectVolume(context.Context, string) (*VolumeInfo, error)
	InspectNetwork(context.Context, string) (*NetworkInfo, error)
	ListPublishedPorts(context.Context) ([]PublishedPort, error)
	ListComposeMounts(context.Context) ([]ComposeMount, error)
}

func cutoverAdapters(t *testing.T, routes func(path string) (int, string)) (map[string]cutoverReader, *[]string) {
	t.Helper()
	var requests []string
	transport := contextTransport(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		status, body := routes(r.URL.Path)
		return contextResponse(r, status, body), nil
	})
	cli, err := client.NewClientWithOpts(client.WithHost("http://localhost"), client.WithVersion("1.44"), client.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })
	podman, conn := newContextTestEngine(t, context.Background())
	conn.Client.Transport = transport
	requests = nil // discard the handshake bookkeeping, if any
	return map[string]cutoverReader{"docker": &DockerEngine{cli: cli}, "podman": podman}, &requests
}

func TestCutoverReadsAreReadOnlyAndDecode(t *testing.T) {
	routes := func(path string) (int, string) {
		switch {
		case strings.HasSuffix(path, "/volumes/shop_data"), strings.HasSuffix(path, "/volumes/shop_data/json"):
			return 200, `{"Name":"shop_data","Driver":"local","Options":{"o":"x"},"Labels":{"com.docker.compose.project":"shop"}}`
		case strings.HasSuffix(path, "/networks/shop_default"), strings.HasSuffix(path, "/networks/shop_default/json"):
			return 200, `{"Name":"shop_default","Id":"n1","Driver":"bridge","Internal":true,"Labels":{"com.docker.compose.project":"shop"}}`
		case strings.HasSuffix(path, "/containers/json"):
			return 200, `[
{"Id":"abc","Names":["/shop-web-1"],"Labels":{"com.docker.compose.project":"shop"},"State":"running",
 "Ports":[{"IP":"0.0.0.0","PrivatePort":80,"PublicPort":8080,"Type":"tcp"},{"PrivatePort":9000,"Type":"tcp"}],
 "Command":"","Created":0,"Image":"x","ImageID":"y","Status":"Up",
 "Mounts":[{"Type":"volume","Name":"shop_data","Source":"/var/lib/docker/volumes/shop_data/_data","Destination":"/data","RW":true},
  {"Type":"bind","Source":"/srv/shop","Destination":"/conf","RW":false}],
 "HostConfig":{},"NetworkSettings":{"Networks":{}}}]`
		}
		return 404, `{"cause":"no such object","message":"no such object","response":404}`
	}
	podmanContainers := `[{"Id":"abc","Names":["shop-web-1"],"Labels":{"com.docker.compose.project":"shop"},"State":"running",
 "Ports":[{"host_ip":"0.0.0.0","container_port":80,"host_port":8080,"range":2,"protocol":"tcp,udp"},{"container_port":9000,"host_port":0,"range":1,"protocol":"tcp"}]}]`
	for name := range map[string]bool{"docker": true, "podman": true} {
		t.Run(name, func(t *testing.T) {
			wrapped := func(path string) (int, string) {
				if name == "podman" && strings.HasSuffix(path, "/containers/json") {
					return 200, podmanContainers
				}
				// Podman's list gives no sources, so each container is read.
				if name == "podman" && strings.HasSuffix(path, "/containers/abc/json") {
					return 200, `{"Id":"abc","Name":"shop-web-1","Mounts":[
{"Type":"volume","Name":"shop_data","Source":"/var/lib/docker/volumes/shop_data/_data","Destination":"/data","RW":true},
{"Type":"bind","Source":"/srv/shop","Destination":"/conf","RW":false}]}`
				}
				return routes(path)
			}
			adapters, requests := cutoverAdapters(t, wrapped)
			e := adapters[name]
			ctx := context.Background()

			v, err := e.InspectVolume(ctx, "shop_data")
			want := &VolumeInfo{Name: "shop_data", Driver: "local", Options: map[string]string{"o": "x"}, Labels: map[string]string{"com.docker.compose.project": "shop"}}
			if err != nil || !reflect.DeepEqual(v, want) {
				t.Fatalf("volume: %+v %v", v, err)
			}
			if v, err := e.InspectVolume(ctx, "missing"); err != nil || v != nil {
				t.Fatalf("missing volume must be nil,nil: %+v %v", v, err)
			}
			n, err := e.InspectNetwork(ctx, "shop_default")
			if err != nil || n == nil || n.Name != "shop_default" || n.Driver != "bridge" || !n.Internal || n.Labels["com.docker.compose.project"] != "shop" {
				t.Fatalf("network: %+v %v", n, err)
			}
			if n, err := e.InspectNetwork(ctx, "missing"); err != nil || n != nil {
				t.Fatalf("missing network must be nil,nil: %+v %v", n, err)
			}
			ports, err := e.ListPublishedPorts(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range ports {
				if p.Container != "shop-web-1" || p.Labels["com.docker.compose.project"] != "shop" {
					t.Fatalf("holder: %+v", p)
				}
				got = append(got, p.HostIP+":"+strings.ToLower(p.Protocol)+":"+strconv.Itoa(p.Port))
			}
			wantPorts := []string{"0.0.0.0:tcp:8080"}
			if name == "podman" {
				// A range expands to one entry per host port and protocol; a zero host port is skipped.
				wantPorts = []string{"0.0.0.0:tcp:8080", "0.0.0.0:udp:8080", "0.0.0.0:tcp:8081", "0.0.0.0:udp:8081"}
			}
			if !reflect.DeepEqual(got, wantPorts) {
				t.Fatalf("ports %v, want %v", got, wantPorts)
			}
			mounts, err := e.ListComposeMounts(ctx)
			wantMounts := []ComposeMount{
				{Container: "shop-web-1", Project: "shop", Type: "volume", Name: "shop_data", Source: "/var/lib/docker/volumes/shop_data/_data"},
				{Container: "shop-web-1", Project: "shop", Type: "bind", Source: "/srv/shop", ReadOnly: true},
			}
			if err != nil || !reflect.DeepEqual(mounts, wantMounts) {
				t.Fatalf("mounts: %+v %v", mounts, err)
			}
			if len(*requests) == 0 {
				t.Fatal("no requests recorded")
			}
			for _, r := range *requests {
				if !strings.HasPrefix(r, "GET ") && !strings.HasPrefix(r, "HEAD ") {
					t.Fatalf("non-read request %q", r)
				}
			}
		})
	}
}

// A container a systemd unit runs writes as one of Compose does. Dill's own and
// one nothing runs are not listed.
func TestMountsOfSystemdContainers(t *testing.T) {
	const mounts = `[{"Type":"volume","Name":"systemd-data","RW":true}]`
	list := func(of string) string {
		return `[{"Id":"abc","Names":["systemd-db"],"Labels":{"PODMAN_SYSTEMD_UNIT":"db.service"},"State":"running","Mounts":` + of + `},
{"Id":"own","Names":["a"],"Labels":{"PODMAN_SYSTEMD_UNIT":"x.service","dill.project":"s"},"State":"running"},
{"Id":"man","Names":["b"],"Labels":{},"State":"running"}]`
	}
	for _, name := range []string{"docker", "podman"} {
		adapters, _ := cutoverAdapters(t, func(path string) (int, string) {
			switch {
			case strings.HasSuffix(path, "/containers/abc/json"):
				return 200, `{"Id":"abc","Mounts":` + mounts + `}`
			case name == "podman": // its list gives only where mounts are
				return 200, list(`["/data"]`)
			}
			return 200, list(mounts)
		})
		want := []ComposeMount{{Container: "systemd-db", Unit: "db.service", Service: "db", Type: "volume", Name: "systemd-data"}}
		if got, err := adapters[name].ListComposeMounts(context.Background()); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}

// Podman's containers are read one at a time: one that went is left out, and any
// other failure fails the read.
func TestPodmanComposeMountsOfAGoneContainer(t *testing.T) {
	for name, test := range map[string]struct {
		status int
		fails  bool
	}{"gone": {404, false}, "unreadable": {500, true}} {
		t.Run(name, func(t *testing.T) {
			adapters, _ := cutoverAdapters(t, func(path string) (int, string) {
				switch {
				case strings.HasSuffix(path, "/containers/json"):
					return 200, `[{"Id":"gone","Names":["old-1"],"Labels":{"com.docker.compose.project":"shop"},"State":"running"},
{"Id":"abc","Names":["shop-web-1"],"Labels":{"com.docker.compose.project":"shop"},"State":"running"}]`
				case strings.HasSuffix(path, "/containers/abc/json"):
					return 200, `{"Id":"abc","Mounts":[{"Type":"volume","Name":"shop_data","RW":true}]}`
				}
				return test.status, `{"cause":"no such container","message":"no such container","response":` + strconv.Itoa(test.status) + `}`
			})
			mounts, err := adapters["podman"].ListComposeMounts(context.Background())
			if test.fails {
				if err == nil {
					t.Fatalf("mounts: %+v, want an error", mounts)
				}
				return
			}
			want := []ComposeMount{{Container: "shop-web-1", Project: "shop", Type: "volume", Name: "shop_data"}}
			if err != nil || !reflect.DeepEqual(mounts, want) {
				t.Fatalf("mounts: %+v %v", mounts, err)
			}
		})
	}
}

// The message for a name a systemd unit's container holds names the unit.
func TestAConflictWithASystemdContainerNamesItsUnit(t *testing.T) {
	for unit, want := range map[string]string{
		"db.service": `is run by systemd unit "db.service"`, "podman-compose@app.service": "remove the conflicting container", "": "remove the conflicting container",
	} {
		err := CheckOwnership("systemd-db", "shop", "db", &LiveConfig{UserLabels: map[string]string{systemdUnitLabel: unit}})
		if !errors.Is(err, ErrOwnershipConflict) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", unit, err)
		}
	}
}
