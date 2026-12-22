package envfile

import (
	"reflect"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	in := "# comment\n\nA=1\n  B = \"two words\" \nC='x=y'\nnoequals\nD=\nE=\"\n"
	got, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	want := []Pair{{"A", "1"}, {"B", "two words"}, {"C", "x=y"}, {"D", ""}, {"E", "\""}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestParseRejectsOperatorOwnedKeys(t *testing.T) {
	for _, k := range []string{"DILL_PKL_PATH", "DILL_SECRET_POLICY"} {
		if _, err := Parse(strings.NewReader("A=1\n" + k + "=x\n")); err == nil || !strings.Contains(err.Error(), k) || strings.Contains(err.Error(), "=x") {
			t.Errorf("%s: %v", k, err)
		}
	}
}
