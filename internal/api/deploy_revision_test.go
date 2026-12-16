package api

import (
	"context"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
)

func TestDeployRevisionOnlyForWorkspaceDeploys(t *testing.T) {
	rev := strings.Repeat("c", 64)
	calls := 0
	h := &stackHandler{sourceRevision: func(context.Context, *store.Stack) string { calls++; return rev }}
	ws := &store.Stack{Name: "demo"}
	git := &store.Stack{Name: "demo", Git: &store.GitSource{URL: "https://example.invalid/x.git", Branch: "main"}}
	for _, tc := range []struct {
		action string
		stack  *store.Stack
		want   string
	}{
		{"deploy", ws, rev}, {"restart", ws, ""}, {"down", ws, ""}, {"teardown", ws, ""}, {"deploy", git, ""}, {"deploy", nil, ""},
	} {
		if got := h.deployRevision(context.Background(), tc.stack, tc.action); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.action, got, tc.want)
		}
	}
	if calls != 1 {
		t.Fatalf("lookup ran %d times; only a workspace deploy needs it", calls)
	}
	if got := (&stackHandler{}).deployRevision(context.Background(), ws, "deploy"); got != "" {
		t.Fatalf("no lookup installed must record nothing, got %q", got)
	}
}
