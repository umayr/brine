//go:build linux || darwin

package host_test

import (
	"context"
	"net"
	"sync/atomic"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// A check that may not use the network opens no connection, however the recipe
// asks for one.
func TestValidateWithoutNetworkOpensNoConnection(t *testing.T) {
	options := pklOptions(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var connections atomic.Int32
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			conn.Close()
		}
	}()
	address := listener.Addr().String()
	const module = "amends \"schema.pkl\"\n\n"
	for name, files := range map[string]map[string]string{
		"read":             {"compose.pkl": module + "local x = read(\"https://" + address + "/x\")\n\nconfig { name = x.text }\n"},
		"read?":            {"compose.pkl": module + "config { name = read?(\"https://" + address + "/x\")?.text ?? \"app\" }\n"},
		"import":           {"compose.pkl": module + "import \"https://" + address + "/x.pkl\"\n\nconfig { name = x.name }\n"},
		"amends":           {"compose.pkl": "amends \"https://" + address + "/x.pkl\"\n"},
		"imported file":    {"compose.pkl": module + "import \"other.pkl\"\n\nconfig { name = other.name }\n", "other.pkl": "name = read(\"https://" + address + "/x\").text\n"},
		"package":          {"compose.pkl": "amends \"package://" + address + "/dill@9.9.9#/dill.pkl\"\n"},
		"package resource": {"compose.pkl": module + "config { name = read(\"package://" + address + "/dill@9.9.9#/x\").text }\n"},
	} {
		t.Run(name, func(t *testing.T) {
			files["schema.pkl"] = schema
			recipe := host.Recipe{Root: project(t, files), Entrypoint: "compose.pkl"}
			offline := options
			offline.NoNetwork = true
			got, err := host.Validate(context.Background(), offline, recipe, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got.Valid || !got.NeedsNetwork || len(got.Diagnostics) != 0 {
				t.Fatalf("got %+v", got)
			}
		})
	}
	if n := connections.Load(); n != 0 {
		t.Fatalf("%d connections were opened", n)
	}
	// The same recipe does reach the address when the network is allowed, so
	// the count above could have been more than none.
	recipe := host.Recipe{Root: project(t, map[string]string{"compose.pkl": "amends \"https://" + address + "/x.pkl\"\n"}), Entrypoint: "compose.pkl"}
	if _, err := host.Validate(context.Background(), options, recipe, nil); err != nil {
		t.Fatal(err)
	}
	if connections.Load() == 0 {
		t.Fatal("the listener is never reached, so it proves nothing")
	}
}
