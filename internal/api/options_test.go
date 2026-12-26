package api

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeOptionsIsStrict(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]bool{
		"": true, "  ": true, "{}": true, `{"confirm":"a","forget":true} `: true,
		"null": false, "[]": false, "{": false, `{"confirm":"a",}`: false,
		`{"other":"a"}`: false, `{"Confirm":"a"}`: false, `{"confirm":"a","confirm":"a"}`: false,
		`{"confirm":null}`: false, `{"confirm":1}`: false, `{"forget":"true"}`: false,
		`{"confirm":"a"}{}`: false, `{"confirm":"a"}x`: false,
		"{\"confirm\":\"\xff\"}": false, "{}" + strings.Repeat(" ", maxStackActionOptionsBytes): false,
	} {
		var confirm string
		var forget bool
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		if got := decodeOptions(httptest.NewRecorder(), r, map[string]any{"confirm": &confirm, "forget": &forget}); got != want {
			t.Errorf("%.60q: %v", body, got)
		}
	}
}
