package plan

import (
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

// The text plan gives each command one line, cut, with nothing in it that moves
// the terminal.
func TestRenderCommands(t *testing.T) {
	cfg := &config.DillConfig{
		Jobs:     map[string]*config.Job{"backup": {Entrypoint: []string{"sh", "-c"}, Command: []string{"echo \"a\"\n\x1b[2J" + strings.Repeat("x", 300)}}},
		Services: map[string]*config.Service{"db": {Snapshot: &config.Snapshot{Save: []string{"tar", "one"}}}},
	}
	var out strings.Builder
	if err := RenderCommands(Commands(cfg), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	want := []string{"Commands:", "  job backup entrypoint: sh -c", `  job backup command: echo \"a\"\n\x1b[2Jxx`, "  snapshot db save: tar one"}
	if len(lines) != len(want) || !strings.HasPrefix(lines[2], want[2]) || !strings.HasSuffix(lines[2], " … (cut)") ||
		lines[0] != want[0] || lines[1] != want[1] || lines[3] != want[3] {
		t.Fatalf("%q", lines)
	}
}
