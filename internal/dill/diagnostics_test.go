package dill

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func evalFailure(diags string) string {
	return `{"valid":false,"error":"Pkl failed","kind":"evaluator_failure"` + diags + `}`
}

func TestParseValidateJSONDiagnostics(t *testing.T) {
	err := parseValidateJSON(evalFailure(`,"diagnostics":[{"file":"mod/a.pkl","line":3,"message":"bad"},{"file":"compose.pkl","line":2,"column":5,"message":"referenced from here: x"}]`))
	var ev *EvaluatorError
	if !errors.As(err, &ev) || ev.Error() != "Pkl failed" || len(ev.Diagnostics) != 2 {
		t.Fatalf("got %#v", err)
	}
	if d := ev.Diagnostics[0]; d != (Diagnostic{File: "mod/a.pkl", Line: 3, Message: "bad"}) {
		t.Fatalf("first %#v", d)
	}
	if d := ev.Diagnostics[1]; d.Column != 5 || d.File != "compose.pkl" {
		t.Fatalf("second %#v", d)
	}
}

func TestParseValidateJSONWithoutDiagnostics(t *testing.T) {
	for name, in := range map[string]string{
		"absent (v0.23.0)":     evalFailure(""),
		"empty array":          evalFailure(`,"diagnostics":[]`),
		"null":                 evalFailure(`,"diagnostics":null`),
		"wrong kind":           `{"valid":false,"error":"Pkl failed","kind":"invalid_input","diagnostics":[{"file":"a.pkl","line":1,"message":"m"}]}`,
		"no kind":              `{"valid":false,"error":"Pkl failed","diagnostics":[{"file":"a.pkl","line":1,"message":"m"}]}`,
		"not an array":         evalFailure(`,"diagnostics":{"file":"a.pkl"}`),
		"missing file":         evalFailure(`,"diagnostics":[{"line":1,"message":"m"}]`),
		"missing line":         evalFailure(`,"diagnostics":[{"file":"a.pkl","message":"m"}]`),
		"missing message":      evalFailure(`,"diagnostics":[{"file":"a.pkl","line":1}]`),
		"line zero":            evalFailure(`,"diagnostics":[{"file":"a.pkl","line":0,"message":"m"}]`),
		"negative line":        evalFailure(`,"diagnostics":[{"file":"a.pkl","line":-4,"message":"m"}]`),
		"huge line":            evalFailure(`,"diagnostics":[{"file":"a.pkl","line":99999999999,"message":"m"}]`),
		"fractional line":      evalFailure(`,"diagnostics":[{"file":"a.pkl","line":1.5,"message":"m"}]`),
		"column zero":          evalFailure(`,"diagnostics":[{"file":"a.pkl","line":1,"column":0,"message":"m"}]`),
		"traversal":            evalFailure(`,"diagnostics":[{"file":"../a.pkl","line":1,"message":"m"}]`),
		"embedded traversal":   evalFailure(`,"diagnostics":[{"file":"a/../../b.pkl","line":1,"message":"m"}]`),
		"absolute":             evalFailure(`,"diagnostics":[{"file":"/etc/passwd","line":1,"message":"m"}]`),
		"backslash":            evalFailure(`,"diagnostics":[{"file":"a\\b.pkl","line":1,"message":"m"}]`),
		"drive letter":         evalFailure(`,"diagnostics":[{"file":"C:/a.pkl","line":1,"message":"m"}]`),
		"dot segment":          evalFailure(`,"diagnostics":[{"file":"./a.pkl","line":1,"message":"m"}]`),
		"empty segment":        evalFailure(`,"diagnostics":[{"file":"a//b.pkl","line":1,"message":"m"}]`),
		"control char in file": evalFailure(`,"diagnostics":[{"file":"a\u0007.pkl","line":1,"message":"m"}]`),
		"multiline message":    evalFailure(`,"diagnostics":[{"file":"a.pkl","line":1,"message":"a\nb"}]`),
		"empty message":        evalFailure(`,"diagnostics":[{"file":"a.pkl","line":1,"message":""}]`),
		"long message":         evalFailure(`,"diagnostics":[{"file":"a.pkl","line":1,"message":"` + strings.Repeat("x", 301) + `"}]`),
		"too many":             evalFailure(`,"diagnostics":[` + strings.Repeat(`{"file":"a.pkl","line":1,"message":"m"},`, 32) + `{"file":"a.pkl","line":1,"message":"m"}]`),
		"one bad drops all":    evalFailure(`,"diagnostics":[{"file":"a.pkl","line":1,"message":"ok"},{"file":"/x","line":1,"message":"bad"}]`),
		"long file":            evalFailure(`,"diagnostics":[{"file":"` + strings.Repeat("a", 513) + `","line":1,"message":"m"}]`),
	} {
		err := parseValidateJSON(in)
		var ev *EvaluatorError
		if err == nil || errors.As(err, &ev) || err.Error() != "Pkl failed" {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestParseValidateJSONDiagnosticBounds(t *testing.T) {
	entries := make([]string, 32)
	for i := range entries {
		entries[i] = fmt.Sprintf(`{"file":"a.pkl","line":%d,"message":"%s"}`, i+1, strings.Repeat("x", 300))
	}
	var ev *EvaluatorError
	if err := parseValidateJSON(evalFailure(`,"diagnostics":[` + strings.Join(entries, ",") + `]`)); !errors.As(err, &ev) || len(ev.Diagnostics) != 32 {
		t.Fatalf("max-size diagnostics rejected: %v", err)
	}
	if err := parseValidateJSON(`{"valid":true}`); err != nil {
		t.Fatal(err)
	}
}
