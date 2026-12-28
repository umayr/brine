package web

import (
	"strings"
	"testing"

	"github.com/umayr/brine/internal/engine"
)

// Each state has one word, on Containers, in the stack's lines and in Needs
// attention.
func TestAContainerStateHasOneWord(t *testing.T) {
	t.Parallel()
	unhealthy := "unhealthy"
	for _, tc := range []struct {
		state, status, word string
		health              *string
		waits, attention    bool
		cutOff              string
	}{
		{state: "running", status: "Up 1 hour", word: "running"},
		{state: "running", status: "Up 1 hour", word: "unhealthy", health: &unhealthy, attention: true},
		{state: "restarting", status: "Restarting (1)", word: "restarting", attention: true},
		{state: "exited", status: "Exited (1) 1 hour ago", word: "waiting for storage", waits: true, attention: true},
		{state: "exited", status: "Exited (1) 1 hour ago", word: "crashed", attention: true},
		// Cut off from a shared network: however it ended, or running.
		{state: "exited", status: "Exited (0) 1 hour ago", word: "no network", cutOff: engine.CutOffDue, attention: true},
		{state: "running", status: "Up 1 hour", word: "no network", cutOff: engine.CutOffDue, attention: true},
		{state: "exited", status: "Exited (137) 1 hour ago", word: "killed", attention: true},
		{state: "exited", status: "Exited (0) 1 hour ago", word: "stopped"},
		{state: "paused", status: "Up 1 hour (Paused)", word: "paused"},
		{state: "exited", status: "Exited", word: "unknown", attention: true},
		{state: "unknown", word: "unknown", attention: true},
		{state: "dead", status: "Dead", word: "crashed", attention: true},
		{state: "created", status: "Created", word: "stopped"},
	} {
		c := engine.ContainerInfo{ID: "c1", Name: "shop-db-1", Stack: "shop", State: tc.state, Status: tc.status,
			HealthStatus: tc.health, WaitsForStorage: tc.waits, CutOff: tc.cutOff}
		name := tc.word + " " + tc.status

		// Containers: the label, and the group's count of what is not running.
		g := ctrGroupOf(localGroupID, "shop", false, []engine.ContainerInfo{c}, false)
		if label := strings.ToLower(g.Members[0].Label); label != tc.word {
			t.Errorf("%s: Containers says %q", name, label)
		}
		if tc.word != "running" && g.Mark != "1 "+tc.word {
			t.Errorf("%s: the group says %q", name, g.Mark)
		}

		// The stack's lines: its pip, its row and what is said of the stack.
		pips, said := pipsOf("shop", []engine.ContainerInfo{c}, false, nil)
		if pips[0].Label != "db "+tc.word {
			t.Errorf("%s: the pip says %q", name, pips[0].Label)
		}
		if words, _ := rowWords(c); tc.word != "running" && !strings.Contains(words, tc.word) {
			t.Errorf("%s: the row says %q", name, words)
		}

		items := containerAttention([]engine.ContainerInfo{c}, map[string]bool{"local/shop": true}, containerPlace{Prefix: "local/", Href: func(engine.ContainerInfo) string { return "" }})
		if !tc.attention {
			if len(items) != 0 || len(said) != 0 {
				t.Errorf("%s: is a problem: %v %v", name, items, said)
			}
			continue
		}
		if len(said) != 1 || said[0].words != "db "+tc.word {
			t.Errorf("%s: the stack says %v", name, said)
		}
		if len(items) != 1 || items[0].Kind != "db "+tc.word {
			t.Errorf("%s: Needs attention says %v", name, items)
		}
	}

	// One an update set aside is said the same, of the stack as a whole.
	aside := engine.ContainerInfo{ID: "c2", Name: "shop-db-1.dill-previous", Stack: "shop", State: "exited", Status: "Exited (0) 1 hour ago"}
	_, said := pipsOf("shop", []engine.ContainerInfo{aside}, false, nil)
	if label := classifyContainer(aside).Label; label != "Set aside" || len(said) != 1 || said[0].words != "set aside" {
		t.Errorf("set aside: Containers says %q, the stack %v", label, said)
	}
}
