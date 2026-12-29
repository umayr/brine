package web

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/findings"
)

// All is clear only when nothing is found and nothing was left unjudged, and an
// empty list is written as one.
func TestAnAnswerIsAllClearOnlyWhenAllWasJudged(t *testing.T) {
	t.Parallel()
	clear := answer(nil, nil, nil, nil)
	body, err := json.Marshal(clear)
	if err != nil || !clear.AllClear || strings.Contains(string(body), "null") {
		t.Errorf("nothing found, all judged: %s %v", body, err)
	}
	if answer(nil, nil, []findings.Unjudged{{Source: findings.SourceDisk, Why: findings.WhyNotRead}}, nil).AllClear {
		t.Error("all clear with something not judged")
	}
	if answer([]findings.Told{{Kind: findings.DiskFull}}, nil, nil, nil).AllClear {
		t.Error("all clear with a finding")
	}
}
