package targetregistry

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReviewStringsRejectInvalidAndDeceptiveText(t *testing.T) {
	for _, suffix := range []string{string([]byte{0xff}), "\x1b", "\t", "\u202e", "\u2066", "\u200b", "\u2028", "\u034f", "\ufe0f", "é"} {
		original := record()
		rv := reflect.ValueOf(&original).Elem()
		for i := 0; i < rv.NumField(); i++ {
			// The pairing bundle is JSON, so it is not display text.
			if rv.Field(i).Kind() != reflect.String || rv.Type().Field(i).Name == "HTTPSPairing" {
				continue
			}
			x := record()
			v := reflect.ValueOf(&x).Elem().Field(i)
			v.SetString(v.String() + suffix)
			if x.Validate() == nil {
				t.Fatalf("accepted %s in %s", suffix, rv.Type().Field(i).Name)
			}
		}
	}
	r := registry(t)
	x := record()
	x.ID = "valid\xff"
	if r.Add(x, x) == nil {
		t.Fatal("invalid UTF-8 persisted")
	}
	if _, err := os.Stat(filepath.Join(r.dir, "targets.json")); !os.IsNotExist(err) {
		t.Fatalf("unexpected file: %v", err)
	}
}
