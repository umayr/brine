package git

import (
	"context"
	"slices"
	"testing"
)

func TestMerge(t *testing.T) {
	const base = "a\nb\nc\nd\ne\nf\ng\n"
	for _, c := range []struct {
		name, base, mine, theirs string
		want                     []Part
	}{
		{"apart", base, "A\nb\nc\nd\ne\nf\ng\n", "a\nb\nc\nd\ne\nf\nG", []Part{{Text: "A\nb\nc\nd\ne\nf\nG\n"}}},
		{"same change", base, "a\nb\nc\nX\ne\nf\ng\n", "a\nb\nc\nX\ne\nf\ng\n", []Part{{Text: "a\nb\nc\nX\ne\nf\ng\n"}}},
		{"meet", base, "a\nb\nc\nmine\ne\nf\ng\n", "a\r\nb\r\nc\r\ntheirs\r\ne\r\nf\r\ng\r\n",
			[]Part{{Text: "a\nb\nc\n"}, {Conflict: true, Mine: "mine\n", Theirs: "theirs\n"}, {Text: "e\nf\ng\n"}}},
		// Lines that look like markers are only lines.
		{"markers", "x\n", "<<<<<<< mine\n=======\n", ">>>>>>> theirs\n=======\n",
			[]Part{{Conflict: true, Mine: "<<<<<<< mine\n", Theirs: ">>>>>>> theirs\n"}, {Text: "=======\n"}}},
		{"all removed", "a\n", "a\n", "", nil},
	} {
		got, err := New().Merge(context.Background(), c.base, c.mine, c.theirs)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %+v, %v", c.name, got, err)
		}
	}
}
