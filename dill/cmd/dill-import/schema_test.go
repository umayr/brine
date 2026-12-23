package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/schema"
)

func TestDefaultSchemaIsThePublishedOne(t *testing.T) {
	var out, stderr bytes.Buffer
	code := run([]string{"compose", "-"}, strings.NewReader("services: {web: {image: nginx}}"), &out, &stderr)
	if code != 0 || !strings.HasPrefix(firstAmends(out.String()), `amends "`+schema.URI+`"`) {
		t.Fatalf("exit %d, output %q, stderr %q", code, out.String(), stderr.String())
	}
}

func firstAmends(recipe string) string {
	for _, line := range strings.Split(recipe, "\n") {
		if strings.HasPrefix(line, "amends ") {
			return line
		}
	}
	return ""
}
