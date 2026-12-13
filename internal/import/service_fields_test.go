package importer

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func serviceFieldNodes(t *testing.T, text string) map[string]*yaml.Node {
	t.Helper()
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(text), &root); err != nil {
		t.Fatal(err)
	}
	if len(root.Content) != 1 || root.Content[0].Kind != yaml.MappingNode {
		t.Fatal("expected mapping")
	}
	n := root.Content[0]
	out := map[string]*yaml.Node{}
	for i := 0; i < len(n.Content); i += 2 {
		out[n.Content[i].Value] = n.Content[i+1]
	}
	return out
}

func TestParseServiceFieldsVectorsAndLiterals(t *testing.T) {
	f, err := parseServiceFields(serviceFieldNodes(t, `command: [run, "arg with spaces", ""]
entrypoint: [wrap, ""]
user: "user name"
restart: no
labels: {"z-key": value, "a-key": "plain"}
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.command) != 3 || f.command[1] != "arg with spaces" || f.command[2] != "" || f.entrypoint[1] != "" {
		t.Fatalf("unexpected vectors: %#v %#v", f.command, f.entrypoint)
	}
	for _, input := range []string{
		`command: ["${1NAME}"]`, `command: ["${NAME"]`,
		`command: [run]
labels: {"$NAME": value}`,
		`command: [run]
labels: {key: "${ NAME}"}`,
		`command: [run]
user: "${NAME:=x}"`,
		`command: [run]
restart: "$NAME"`,
	} {
		if _, err := parseServiceFields(serviceFieldNodes(t, input)); err == nil || strings.Contains(err.Error(), "$NAME") {
			t.Errorf("input %q: expected redacted interpolation error, got %v", input, err)
		}
	}
}

func TestParseServiceFieldsRejectsInvalidVectorsLabelsAndEntryPoint(t *testing.T) {
	for _, input := range []string{
		`command: []`, `entrypoint: []`, `command: [""]`,
		`entrypoint: [wrap]`, `command: [run]
labels: {"": value}`,
		`command: [run]
labels: {"dill.internal": value}`,
	} {
		if _, err := parseServiceFields(serviceFieldNodes(t, input)); err == nil {
			t.Errorf("input %q: expected rejection", input)
		}
	}
}

func TestParseServiceFieldsRenderSortedLabelsAndIndent(t *testing.T) {
	f, err := parseServiceFields(serviceFieldNodes(t, `command: [run]
labels: {z: last, a: first}
`))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	f.render(&b)
	got := b.String()
	if strings.Index(got, `        ["a"]`) > strings.Index(got, `        ["z"]`) || !strings.Contains(got, "      command =") {
		t.Fatalf("unexpected rendered output:\n%s", got)
	}
}
