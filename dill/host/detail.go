package host

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/umayr/brine/dill/internal/config"
)

const redacted = "[redacted]"

// detail removes the known values from text and bounds it.
func detail(text string, values []string) string {
	return cut(remove(text, values), MaxDetailBytes)
}

func remove(text string, values []string) string {
	return strings.ToValidUTF8(config.Redact(text, values), "")
}

func cut(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

func diagnostics(found []config.Diagnostic, values []string) []Diagnostic {
	var out []Diagnostic
	for _, d := range found[:min(len(found), MaxDiagnostics)] {
		out = append(out, Diagnostic{File: d.File, Line: d.Line, Column: d.Column, Message: cut(remove(d.Message, values), MaxDiagnosticMessageBytes)})
	}
	return out
}

func contextError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &Error{Reason: ReasonTimeout}
	}
	return &Error{Reason: ReasonCancelled}
}
