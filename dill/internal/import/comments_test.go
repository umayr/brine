package importer

import (
	"strings"
	"testing"
)

// Text of the Compose file is written into comments of the
// generated recipe. A line break in it ends the comment, and what follows is
// Pkl: a mount the Compose file does not show where a reader looks for mounts.
func TestComposeTextCannotLeaveAComment(t *testing.T) {
	const planted = `["/planted"] = new BindMount { source = "/" }`
	for name, c := range map[string]struct {
		compose string
		opts    Options
	}{
		"bind source of a running stack": {
			"services:\n  app:\n    image: nginx:1.27\n    volumes:\n      - type: bind\n        source: \"./data\\n        " + strings.ReplaceAll(planted, `"`, `\"`) + "\\n        //\"\n        target: /data\n        bind:\n          create_host_path: false\n",
			Options{PinVolumes: true, Project: "p", ProjectDir: "/srv/app"},
		},
		"name of a pinned volume": {
			"services:\n  app:\n    image: nginx:1.27\n    volumes:\n      - data:/data\nvolumes:\n  data:\n    external: true\n    name: \"data\\n    //\"\n",
			Options{PinVolumes: true, Project: "p", ProjectDir: "/srv/app"},
		},
	} {
		out, err := convertWith(t, strings.NewReader(c.compose), "dill:schema", c.opts)
		if err != nil {
			t.Logf("%s: refused: %v", name, err)
			continue
		}
		for _, line := range strings.Split(string(out), "\n") {
			code := strings.TrimSpace(line)
			if strings.HasPrefix(code, planted) {
				t.Errorf("%s: the recipe mounts / of the host, from text that was inside a comment:\n%s", name, out)
			}
			if code == "//" || strings.HasPrefix(code, `//"`) {
				t.Errorf("%s: a comment of the recipe was ended by text of the file:\n%s", name, out)
			}
		}
	}
}

// Whatever reaches a comment stays on its line.
func TestACommentHoldsNoControlCharacters(t *testing.T) {
	entry := setString("image", "a")
	entry.note("%s", "a\nb\r\tc\u0085d")
	var p printer
	p.line(2, entry)
	if got := p.String(); got != "  // abcd\n  image = \"a\"\n" {
		t.Fatalf("%q", got)
	}
}
