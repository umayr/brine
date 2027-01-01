package core

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/secretfiles"
)

// Hiding decides what no line that an app or a hook said is shown with: the
// values of the recipe's environment, [Hiding.Values], and what the stack's
// secret files hold.
type Hiding struct {
	// Values are the other values of the request, as its variables.
	Values []string
	// Secrets is where the secret files are. The zero value reads none.
	Secrets secretfiles.Root
}

// Of are the values to hide for that stack, the longest first, so that one that
// contains another goes whole. It reports false when a secret file cannot be
// read: what it holds would not be found, so nothing said is to be shown.
func (h Hiding) Of(stack string, cfg *Config) ([]string, bool) {
	whole := true
	held := map[string]string{}
	for _, need := range secretfiles.Requirements(cfg) {
		data, _, err := h.Secrets.Read(stack, need.Name, need.Grant)
		if err != nil {
			whole = false
			continue
		}
		held[need.Name] = string(data)
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		data, whole = nil, false
	}
	values := slices.Concat(h.Values, config.KnownValues(held, data))
	slices.SortStableFunc(values, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return values, whole
}

// said is the last line of what a job printed, fit to be shown.
func (h Hiding) said(stack string, cfg *Config, output []byte, cut bool) string {
	values, whole := h.Of(stack, cfg)
	if !whole && len(bytes.TrimSpace(output)) > 0 {
		return "(left out: a secret file cannot be read)"
	}
	return lastLine(output, cut, values)
}

// reason is one line of why a job did not answer, which is Dill's own.
func (h Hiding) reason(stack string, cfg *Config, why string) string {
	values, _ := h.Of(stack, cfg)
	return lastLine([]byte(why), false, values)
}
