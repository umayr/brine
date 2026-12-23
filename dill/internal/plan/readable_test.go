package plan

import (
	"bytes"
	"strings"
	"testing"
)

// The raw hashes are left out beside a difference that says what changed, and
// are put in words when they are the only reason. The kind is not theirs to
// change.
func TestReadableLeavesTheHashOutBesideAReason(t *testing.T) {
	hash := FieldDiff{Field: "config_hash", Before: "aaaa1111", After: "bbbb2222"}
	image := FieldDiff{Field: "image", Before: "app:1", After: "app:2"}
	both := []FieldDiff{hash, image}
	if got := Readable(both); len(got) != 1 || got[0] != image {
		t.Fatalf("beside a reason: %+v", got)
	}
	if len(both) != 2 || both[0] != hash {
		t.Fatal("the plan's own differences were changed")
	}
	alone := Readable([]FieldDiff{hash})
	if len(alone) != 1 || alone[0].Field == "config_hash" || strings.Contains(alone[0].Before+alone[0].After, "aaaa1111") || strings.Contains(alone[0].Before+alone[0].After, "bbbb2222") || alone[0].After == "" {
		t.Fatalf("alone: %+v", alone)
	}
	if got := Readable([]FieldDiff{image}); len(got) != 1 || got[0] != image {
		t.Fatalf("without a hash: %+v", got)
	}

	p := &Plan{Changes: []Change{
		{Service: "web", Kind: KindRecreate, Diffs: both},
		{Service: "db", Kind: KindRecreate, Diffs: []FieldDiff{hash}},
	}}
	var out bytes.Buffer
	if err := Render(p, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if strings.Contains(text, "config_hash") || strings.Contains(text, "aaaa1111") || !strings.Contains(text, "app:2") || !strings.Contains(text, "configuration") {
		t.Fatal(text)
	}
	if !strings.Contains(text, "2 to recreate") {
		t.Fatal("the decision changed: ", text)
	}
}
