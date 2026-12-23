package importer

import (
	"strings"

	"gopkg.in/yaml.v3"
)

// Limits on a document once its aliases and merges are written out, so that a
// small file cannot stand for a huge one.
const (
	maxNodes     = 20000
	maxDepth     = 32
	maxTextBytes = 2 * MaxInputBytes
)

// expander writes aliases and merge keys out, as YAML defines them.
type expander struct{ nodes, text int }

// expand returns a copy of n holding no alias, anchor or merge key. A copied
// node keeps its line, which is the line of the anchored text.
func (e *expander) expand(n *yaml.Node, depth int) (*yaml.Node, error) {
	e.nodes++
	e.text += len(n.Value)
	// An alias that holds itself ends here too.
	if e.nodes > maxNodes || depth > maxDepth || e.text > maxTextBytes {
		return nil, problem(n, "YAML structure exceeds limits")
	}
	if n.Kind == yaml.AliasNode {
		if n.Alias == nil {
			return nil, problem(n, "YAML alias has no anchor")
		}
		return e.expand(n.Alias, depth)
	}
	out := *n
	out.Anchor, out.Alias, out.Content = "", nil, make([]*yaml.Node, 0, len(n.Content))
	var merges []*yaml.Node
	for i := 0; i < len(n.Content); i++ {
		if n.Kind == yaml.MappingNode && i%2 == 0 && isMerge(n.Content[i]) {
			merges = append(merges, n.Content[i+1])
			i++
			continue
		}
		child, err := e.expand(n.Content[i], depth+1)
		if err != nil {
			return nil, err
		}
		out.Content = append(out.Content, child)
	}
	// The mapping's own keys win over merged ones, and an earlier merged
	// mapping wins over a later one.
	seen := map[string]bool{}
	for i := 0; n.Kind == yaml.MappingNode && i < len(out.Content); i += 2 {
		seen[out.Content[i].Value] = true
	}
	for _, merge := range merges {
		sources := []*yaml.Node{merge}
		if merge.Kind == yaml.SequenceNode {
			sources = merge.Content
		}
		for _, source := range sources {
			merged, err := e.expand(source, depth+1)
			if err != nil {
				return nil, err
			}
			if merged.Kind != yaml.MappingNode {
				return nil, problem(source, "a merge key needs a mapping or a list of mappings")
			}
			for i := 0; i+1 < len(merged.Content); i += 2 {
				if key := merged.Content[i]; !seen[key.Value] {
					seen[key.Value] = true
					out.Content = append(out.Content, key, merged.Content[i+1])
				}
			}
		}
	}
	return &out, nil
}

func isMerge(key *yaml.Node) bool {
	return key.Kind == yaml.ScalarNode && key.Tag == "!!merge"
}

// removeExtensions drops the top-level x- blocks, which Compose ignores. What
// services take from them by alias or merge is already written out.
func removeExtensions(top *yaml.Node) (removed bool) {
	if top.Kind != yaml.MappingNode {
		return false
	}
	kept := top.Content[:0]
	for i := 0; i+1 < len(top.Content); i += 2 {
		if strings.HasPrefix(top.Content[i].Value, "x-") {
			removed = true
			continue
		}
		kept = append(kept, top.Content[i], top.Content[i+1])
	}
	top.Content = kept
	return removed
}
