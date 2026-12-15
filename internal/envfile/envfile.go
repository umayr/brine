// Package envfile parses dotenv files. The Dill CLI (--env-file) and the host
// agent (operator-configured stack env files) share this one parser.
package envfile

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

// Pair is one KEY=VALUE assignment, in file order.
type Pair struct{ Key, Value string }

// Parse reads KEY=VALUE lines. Blank lines, lines beginning with # and lines
// without "=" are ignored. One pair of surrounding single or double quotes is
// stripped from values. A file may not set the operator-owned settings
// DILL_PKL_PATH or DILL_SECRET_POLICY.
func Parse(r io.Reader) ([]Pair, error) {
	var pairs []Pair
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		// An env file is project-adjacent input; it must not choose the
		// evaluator executable or trusted operator policy.
		if key == "DILL_PKL_PATH" || key == "DILL_SECRET_POLICY" {
			return nil, fmt.Errorf("env file may not set %s", key)
		}
		val = strings.TrimSpace(val)
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') ||
			(val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		pairs = append(pairs, Pair{key, val})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return pairs, nil
}
