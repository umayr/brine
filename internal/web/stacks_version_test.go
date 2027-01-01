package web

import (
	"bytes"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/testutil"
)

func TestDefaultStackPklUsesTheBundledDill(t *testing.T) {
	t.Parallel()
	for _, engine := range []string{"", "docker", "podman"} {
		name := engine
		if name == "" {
			name = "default"
		}
		t.Run(name, func(t *testing.T) {
			source := defaultStackPkl(engine)
			if !strings.HasPrefix(source, `amends "`+pkl.SchemaURI+`"`) {
				t.Fatalf("starter must use the bundled Dill schema: %s", source)
			}
			wantEngine := engine
			if wantEngine == "" {
				wantEngine = "docker"
			}
			if !strings.Contains(source, `engine = "`+wantEngine+`"`) {
				t.Fatalf("starter does not select %q: %s", wantEngine, source)
			}
			if !strings.Contains(source, `name = "my-app"`) {
				t.Fatal("starter must retain the stack-name placeholder")
			}
		})
	}
}

func TestNewStackPageUsesCurrentDill(t *testing.T) {
	t.Parallel()
	ts, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	data := &newStackData{
		pageData:   pageData{Page: "stacks"},
		DefaultPkl: defaultStackPkl("docker"),
		Ways:       newWays("", nil),
	}
	testutil.OK(t, ts["stacks/new.html"].Execute(&body, data))
	if got := strings.Count(body.String(), pkl.SchemaURI); got != 2 {
		t.Fatalf("want current schema in starter and placeholder, got %d references", got)
	}
	if strings.Contains(body.String(), "dill@0.4.0") {
		t.Fatal("new stack page must not offer the old schema")
	}
}
