package importer

import (
	"fmt"
	"math"

	"gopkg.in/yaml.v3"
)

// composeText is the string Compose passes for a value of environment or labels:
// a string as written, and a number or true/false as Compose writes it back,
// which can differ from the file (1.10 becomes 1.1, 0777 becomes 511). rewritten
// reports that it does.
func composeText(n *yaml.Node, label string) (text string, rewritten bool, err error) {
	if n != nil && n.Kind == yaml.ScalarNode {
		switch n.Tag {
		case "!!int", "!!float", "!!bool":
			var v any
			if n.Decode(&v) != nil {
				break
			}
			if f, ok := v.(float64); ok && (math.IsNaN(f) || math.IsInf(f, 0)) {
				break
			}
			text = fmt.Sprint(v)
			return text, text != n.Value, nil
		case "!!null":
			return "", false, problem(n, label+" has no value: Compose takes it from the host's environment")
		}
	}
	text, err = interpolated(n, label)
	return text, false, err
}
