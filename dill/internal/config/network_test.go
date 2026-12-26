//go:build linux || darwin

package config

import (
	"errors"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Reading a recipe opens no connection, however the recipe asks for one, in a
// long-lived caller and by hand alike. The refusal says where and what to do.
func TestRecipeIsReadWithoutTheNetwork(t *testing.T) {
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
	service := func(image string) string {
		return "config { name = \"app\"; engine = \"docker\"; services { [\"web\"] { image = " + image + " } } }\n"
	}
	recipe := amending("0.43.0")
	const project = "amends \"pkl:Project\"\n"
	for name, tc := range map[string]struct {
		files map[string]string
		file  string // where it is refused, if Pkl says
		line  int
		want  string
	}{
		"read":        {map[string]string{"compose.pkl": recipe + service(`read("https://`+address+`/x").text`)}, "compose.pkl", 2, readRefused},
		"read http":   {map[string]string{"compose.pkl": recipe + service(`read("http://`+address+`/x").text`)}, "compose.pkl", 2, readRefused},
		"read?":       {map[string]string{"compose.pkl": recipe + service(`read?("https://`+address+`/x")?.text ?? "busybox"`)}, "compose.pkl", 2, readRefused},
		"assembled":   {map[string]string{"compose.pkl": recipe + "local scheme = \"https\"\n" + service(`read("\(scheme)://`+address+`/x").text`)}, "compose.pkl", 3, readRefused},
		"import":      {map[string]string{"compose.pkl": recipe + "import \"https://" + address + "/x.pkl\"\n" + service("x.image")}, "compose.pkl", 2, importRefused},
		"amends":      {map[string]string{"compose.pkl": "amends \"https://" + address + "/x.pkl\"\n"}, "compose.pkl", 1, importRefused},
		"package":     {map[string]string{"compose.pkl": recipe + "import \"package://" + address + "/lib@1.0.0#/x.pkl\"\n" + service("x.image")}, "compose.pkl", 2, importRefused},
		"its files":   {map[string]string{"compose.pkl": recipe + service(`read("package://`+address+`/lib@1.0.0#/x").text`)}, "compose.pkl", 2, readRefused},
		"other file":  {map[string]string{"compose.pkl": recipe + "import \"other.pkl\"\n" + service("other.image"), "other.pkl": "image = read(\"https://" + address + "/x\").text\n"}, "other.pkl", 1, readRefused},
		"PklProject":  {map[string]string{"compose.pkl": recipe + service(`"busybox"`), "PklProject": project + "import \"https://" + address + "/x.pkl\"\ndependencies { [\"lib\"] { uri = x.uri } }\n"}, "", 0, importRefused},
		"its package": {map[string]string{"compose.pkl": recipe + "import \"@lib/x.pkl\"\n" + service("x.image"), "PklProject": project + "dependencies { [\"lib\"] { uri = \"package://" + address + "/lib@1.0.0\" } }\n", "PklProject.deps.json": `{"schemaVersion":1,"resolvedDependencies":{"package://` + address + `/lib@1":{"type":"remote","uri":"projectpackage://` + address + `/lib@1.0.0","checksums":{"sha256":"00"}}}}`}, "compose.pkl", 2, importRefused},
	} {
		c := confinedIn(t, tc.files)
		path := filepath.Join(c.Root, "compose.pkl")
		check := func(how string, err error) {
			t.Helper()
			var failed *EvaluatorError
			if !errors.As(err, &failed) || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "allowlist") {
				t.Errorf("%s, %s: %v", name, how, err)
				return
			}
			if tc.file != "" && (len(failed.Diagnostics) == 0 || failed.Diagnostics[0] != (Diagnostic{File: tc.file, Line: tc.line, Message: tc.want})) {
				t.Errorf("%s, %s: %+v", name, how, failed.Diagnostics)
			}
		}
		_, err := c.Load(t.Context(), path)
		check("confined", err)
		// By hand Pkl looks for the PklProject from the working directory.
		if tc.files["PklProject"] == "" {
			_, err = Load(t.Context(), path)
			check("by hand", err)
		}
	}
	if n := connections.Load(); n != 0 {
		t.Fatalf("%d connections were opened", n)
	}
	// Pkl by itself does reach the address, so the count could have been more
	// than none.
	c := confinedIn(t, map[string]string{"compose.pkl": "amends \"https://" + address + "/x.pkl\"\n"})
	_ = exec.Command(c.Pkl, "eval", filepath.Join(c.Root, "compose.pkl")).Run()
	if connections.Load() == 0 {
		t.Fatal("the listener is never reached, so it proves nothing")
	}
}
