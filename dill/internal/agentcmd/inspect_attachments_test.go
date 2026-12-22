package agentcmd

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/hostagent"
)

func TestDockerInspectReportsNetworkAttachments(t *testing.T) {
	id := strings.Repeat("b", 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"Id":"`+id+`","Name":"/lab_app","Image":"sha256:x","Config":{"Image":"app","Labels":{"dill.managed":"true"}},
"State":{"Status":"running"},"HostConfig":{},"Mounts":[],
"NetworkSettings":{"Ports":{},"Networks":{
 "lab_back":{"Aliases":["web","db","bbbbbbbbbbbb"]},
 "lab-shared":{"Aliases":null},
 "bridgeish":null}}}`)
	}))
	defer server.Close()
	tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r.URL.Scheme = "http"
		r.URL.Host = strings.TrimPrefix(server.URL, "http://")
		return http.DefaultTransport.RoundTrip(r)
	})
	got, err := (dockerIdentity{client: &http.Client{Transport: tr}}).Inspect(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	want := []hostagent.InspectAttachment{
		{Network: "bridgeish", Aliases: []string{}},
		{Network: "lab-shared", Aliases: []string{}},
		{Network: "lab_back", Aliases: []string{"bbbbbbbbbbbb", "db", "web"}},
	}
	if !reflect.DeepEqual(got.Profile.Attachments, want) {
		t.Fatalf("attachments = %#v", got.Profile.Attachments)
	}
	if !reflect.DeepEqual(got.Profile.Networks, []string{"bridgeish", "lab-shared", "lab_back"}) {
		t.Fatalf("networks = %#v", got.Profile.Networks)
	}
}
