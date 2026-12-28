package engine

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// detailsEngine answers /info and /version as told.
func detailsEngine(t *testing.T, info, version http.HandlerFunc) *DockerEngine {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/info"):
			info(w, r)
		case strings.HasSuffix(r.URL.Path, "/version"):
			version(w, r)
		default:
			w.Header().Set("Api-Version", "1.47")
		}
	}))
	t.Cleanup(server.Close)
	e, err := NewDockerEngineWithHost("tcp://" + strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}

func says(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

func refuses(why string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"`+why+`"}`, http.StatusInternalServerError)
	}
}

func never(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

// Half of an engine's description is none of it, and the error is what the
// engine said of itself first.
func TestHostDetailsNeedBothAnswers(t *testing.T) {
	info, version := says(`{"ID":"one"}`), says(`{"Version":"29.0.0"}`)
	for name, c := range map[string]struct {
		info, version http.HandlerFunc
		want          string
	}{
		"info":    {refuses("no-info"), version, "no-info"},
		"version": {info, refuses("no-version"), "no-version"},
		"both":    {refuses("no-info"), refuses("no-version"), "no-info"},
		// A version that never comes does not hold back a refusal.
		"info, version hung": {refuses("no-info"), never, "no-info"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			details, err := detailsEngine(t, c.info, c.version).ReadHostDetails(ctx)
			if err == nil || !strings.Contains(err.Error(), c.want) || details != (HostDetails{}) || ctx.Err() != nil {
				t.Fatalf("%+v %v %v", details, err, ctx.Err())
			}
		})
	}
}

// The two are asked together, so a slow engine is waited for once.
func TestHostDetailsAreAskedTogether(t *testing.T) {
	asked := make(chan struct{})
	e := detailsEngine(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-asked:
			says(`{"ID":"one"}`)(w, r)
		case <-r.Context().Done():
		}
	}, func(w http.ResponseWriter, r *http.Request) {
		close(asked)
		says(`{"Version":"29.0.0"}`)(w, r)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	details, err := e.ReadHostDetails(ctx)
	if err != nil || details.ID != "one" || details.Version != "29.0.0" {
		t.Fatalf("%+v %v", details, err)
	}
}
