package agents

import (
	"strings"
	"testing"
)

func TestTheGuideNamesTheReleaseThatServesIt(t *testing.T) {
	if got := guide("dill:schema@9.8.7"); !strings.Contains(got, "ghcr.io/umayr/brine:v9.8.7 validate") || strings.Count(got, "ghcr.io/umayr/brine:v") != 1 {
		t.Error(got)
	}
}
