package engine

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/docker/docker/client"
)

func TestInspectContainerAttachments(t *testing.T) {
	for _, tt := range []struct {
		name, networks, mounts string
		wantNetworks           []NetworkAttachment
		wantMounts             []MountAttachment
	}{
		{"reported", `,"Networks":{"z":null,"a":{"IPAddress":"192.0.2.20","GlobalIPv6Address":"2001:db8::20"}}`, `,"Mounts":[{"Type":"volume","Name":"test","Destination":"/z","RW":true},{"Type":"bind","Source":"/private/host","Destination":"/a","RW":false}]`, []NetworkAttachment{{"a", "192.0.2.20", "2001:db8::20"}, {"z", "", ""}}, []MountAttachment{{"/a", "bind", "", false, "/private/host"}, {"/z", "volume", "test", true, ""}}},
		{"empty", `,"Networks":{}`, `,"Mounts":[]`, []NetworkAttachment{}, []MountAttachment{}},
		{"unavailable", "", "", nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1.45/containers/test/json" {
					t.Errorf("unexpected engine request %s %s", r.Method, r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"Id":"test","Config":{},"State":{},"NetworkSettings":{ "Ports":{}`+tt.networks+`}`+tt.mounts+`}`)
			}))
			defer s.Close()
			cli, err := client.NewClientWithOpts(client.WithHost(s.URL), client.WithVersion("1.45"))
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()
			got, err := (&DockerEngine{cli: cli}).InspectContainer(context.Background(), "test")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Networks, tt.wantNetworks) || !reflect.DeepEqual(got.Mounts, tt.wantMounts) {
				t.Fatalf("networks = %#v, mounts = %#v", got.Networks, got.Mounts)
			}
		})
	}
}
