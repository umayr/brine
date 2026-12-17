package agentclient

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func refusalClient(t *testing.T, h http.HandlerFunc) *Client {
	c := testClient(t, h)
	c.bearer, c.deployBearer, c.epochCtx = "monitor", "deploy", context.Background()
	return c
}

func refusalBody(code, effects string) string {
	return `{"refused":{"code":"` + code + `","message":"fixed text","effects":"` + effects + `"}}`
}

func TestDecodeRefusalStrict(t *testing.T) {
	for _, code := range []string{"STALE_REVIEW", "REVIEW_UNAVAILABLE", "NOT_ELIGIBLE"} {
		if got, ok := decodeRefusal(strings.NewReader(refusalBody(code, "none"))); !ok || got != code {
			t.Fatalf("%s: %q %v", code, got, ok)
		}
	}
	for name, body := range map[string]string{
		"unknown code":    refusalBody("NEW_CODE", "none"),
		"effects":         refusalBody("STALE_REVIEW", "unknown"),
		"lowercase code":  refusalBody("stale_review", "none"),
		"extra top key":   `{"refused":{"code":"STALE_REVIEW","message":"m","effects":"none"},"x":1}`,
		"extra inner key": `{"refused":{"code":"STALE_REVIEW","message":"m","effects":"none","x":1}}`,
		"missing message": `{"refused":{"code":"STALE_REVIEW","effects":"none","x":"y"}}`,
		"empty message":   `{"refused":{"code":"STALE_REVIEW","message":"","effects":"none"}}`,
		"duplicate key":   `{"refused":{"code":"STALE_REVIEW","code":"NOT_ELIGIBLE","message":"m","effects":"none"}}`,
		"malformed":       `{"refused":`,
		"not object":      `[]`,
		"empty":           ``,
		"oversize":        `{"refused":{"code":"STALE_REVIEW","message":"` + strings.Repeat("a", 2000) + `","effects":"none"}}`,
		"non-string code": `{"refused":{"code":1,"message":"m","effects":"none"}}`,
	} {
		if _, ok := decodeRefusal(strings.NewReader(body)); ok {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestCodedRefusalIsNotAdmittedOnlyWhenExact(t *testing.T) {
	id, journal := strings.Repeat("a", 32), strings.Repeat("c", 32)
	stage, manifest := strings.Repeat("d", 32), strings.Repeat("e", 64)
	selection := "sha256:" + strings.Repeat("f", 64)
	type tc struct {
		name, ctype, body string
		status            int
		want              string // code, or "" for unknown
	}
	for _, c := range []tc{
		{"stale", "application/json", refusalBody("STALE_REVIEW", "none"), 409, "STALE_REVIEW"},
		{"unavailable", "application/json", refusalBody("REVIEW_UNAVAILABLE", "none"), 409, "REVIEW_UNAVAILABLE"},
		{"eligible", "application/json", refusalBody("NOT_ELIGIBLE", "none"), 409, "NOT_ELIGIBLE"},
		{"absent body", "text/plain; charset=utf-8", "deployment busy\n", 409, ""},
		{"json without refused", "application/json", `{"error":"busy"}`, 409, ""},
		{"wrong type", "text/plain", refusalBody("STALE_REVIEW", "none"), 409, ""},
		{"type with charset", "application/json; charset=utf-8", refusalBody("STALE_REVIEW", "none"), 409, ""},
		{"wrong status 500", "application/json", refusalBody("STALE_REVIEW", "none"), 500, ""},
		{"wrong status 200", "application/json", refusalBody("STALE_REVIEW", "none"), 200, ""},
		{"wrong status 503", "application/json", refusalBody("STALE_REVIEW", "none"), 503, ""},
		{"unknown code", "application/json", refusalBody("OTHER", "none"), 409, ""},
		{"effects unknown", "application/json", refusalBody("STALE_REVIEW", "unknown"), 409, ""},
		{"extra key", "application/json", `{"refused":{"code":"STALE_REVIEW","message":"m","effects":"none","a":1}}`, 409, ""},
		{"oversize", "application/json", `{"refused":{"code":"STALE_REVIEW","message":"` + strings.Repeat("a", 5000) + `","effects":"none"}}`, 409, ""},
		{"malformed", "application/json", `{"refused":{`, 409, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := refusalClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(journalHeader, journal)
				w.Header().Set("Content-Type", c.ctype)
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			})
			_, err := cl.ApplyJournalDeployment(context.Background(), testEpoch, stage, manifest, "demo", selection, id, "update", journal)
			var na *NotAdmittedError
			if c.want == "" {
				if errors.As(err, &na) || !errors.Is(err, ErrDeploymentUnknown) {
					t.Fatalf("want unknown, got %v", err)
				}
				return
			}
			if !errors.As(err, &na) || na.Code != c.want || errors.Is(err, ErrDeploymentUnknown) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestCodedRefusalRequiresJournalEcho(t *testing.T) {
	journal := strings.Repeat("c", 32)
	cl := refusalClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(409)
		_, _ = w.Write([]byte(refusalBody("STALE_REVIEW", "none")))
	})
	_, err := cl.ApplyJournalDeployment(context.Background(), testEpoch, strings.Repeat("d", 32), strings.Repeat("e", 64), "demo", "sha256:"+strings.Repeat("f", 64), strings.Repeat("a", 32), "update", journal)
	if !errors.Is(err, ErrDeploymentUnknown) {
		t.Fatalf("got %v", err)
	}
}

func TestCodedRefusalOnLifecycleRemoveAndChecked(t *testing.T) {
	id, prior, journal := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	selection := "sha256:" + strings.Repeat("f", 64)
	cl := refusalClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(journalHeader, journal)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(409)
		_, _ = w.Write([]byte(refusalBody("STALE_REVIEW", "none")))
	})
	var na *NotAdmittedError
	if _, err := cl.ApplyLifecycle(context.Background(), testEpoch, "demo", "stop", selection, id, prior, journal); !errors.As(err, &na) {
		t.Fatalf("lifecycle: %v", err)
	}
	if _, err := cl.RemoveJournalDeployment(context.Background(), testEpoch, "demo", selection, id, prior, journal); !errors.As(err, &na) {
		t.Fatalf("remove: %v", err)
	}
	if _, err := cl.ApplyCheckedJournalDeployment(context.Background(), testEpoch, strings.Repeat("d", 32), strings.Repeat("e", 64), "demo", selection, id, prior, journal); !errors.As(err, &na) {
		t.Fatalf("checked: %v", err)
	}
	// Fence never maps a conflict body to not admitted.
	if _, err := cl.FenceDeployment(context.Background(), testEpoch, id, "demo", journal); errors.As(err, &na) {
		t.Fatalf("fence coded: %v", err)
	}
}

func TestCodedRefusalNeedsBoundJournal(t *testing.T) {
	newClient := func() *Client {
		return refusalClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(409)
			_, _ = w.Write([]byte(refusalBody("STALE_REVIEW", "none")))
		})
	}
	_, err := newClient().ApplyDeployment(context.Background(), testEpoch, strings.Repeat("d", 32), strings.Repeat("e", 64), "demo", "sha256:"+strings.Repeat("f", 64), strings.Repeat("a", 32), "update")
	var na *NotAdmittedError
	if errors.As(err, &na) || !errors.Is(err, ErrDeploymentUnknown) {
		t.Fatalf("unbound apply trusted a refusal: %v", err)
	}
	_, err = newClient().RemoveDeployment(context.Background(), testEpoch, "demo", "sha256:"+strings.Repeat("f", 64), strings.Repeat("a", 32), strings.Repeat("b", 32))
	if errors.As(err, &na) || !errors.Is(err, ErrDeploymentUnknown) {
		t.Fatalf("unbound remove trusted a refusal: %v", err)
	}
}
