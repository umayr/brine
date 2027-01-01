package orchestrator_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/pkg/stdcopy"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// execFake serves the three calls of a command in a container, for both
// engines. One that hangs keeps its output open until the caller hangs up.
type execFake struct {
	stdout, stderr string
	code           int
	hang           bool
	asked          chan map[string]any
	hungUp         chan struct{}
}

func (f *execFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Libpod-API-Version", "5.0.0")
	w.Header().Set("Api-Version", "1.45")
	switch {
	case strings.HasSuffix(r.URL.Path, "/containers/abc/exec"):
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.asked <- body
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"Id": "e1"})
	case strings.HasSuffix(r.URL.Path, "/exec/e1/json"):
		// Podman's bindings take a command without these for one with a terminal.
		_ = json.NewEncoder(w).Encode(map[string]any{"Running": false, "ExitCode": f.code, "ProcessConfig": map[string]any{"tty": false}})
	case strings.HasSuffix(r.URL.Path, "/exec/e1/start"):
		_, _ = io.Copy(io.Discard, r.Body)
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			panic(err)
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.multiplexed-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
		for text, stream := range map[string]stdcopy.StdType{f.stdout: stdcopy.Stdout, f.stderr: stdcopy.Stderr} {
			if text != "" {
				_, _ = stdcopy.NewStdWriter(buf, stream).Write([]byte(text))
			}
		}
		_ = buf.Flush()
		if f.hang {
			_, _ = io.Copy(io.Discard, conn)
			close(f.hungUp)
		}
	}
}

// Both engines run a command the same way: the same request, the same end of
// its output, and no waiting past the context.
func TestExec(t *testing.T) {
	t.Parallel()
	engines := map[string]func(string) (orchestrator.Engine, error){
		"docker": func(at string) (orchestrator.Engine, error) { return orchestrator.NewDockerEngineAt("tcp://" + at) },
		"podman": func(at string) (orchestrator.Engine, error) {
			return orchestrator.NewPodmanEngine(context.Background(), "tcp://"+at)
		},
	}
	for kind, open := range engines {
		start := func(t *testing.T, f *execFake) orchestrator.Engine {
			t.Helper()
			f.asked, f.hungUp = make(chan map[string]any, 1), make(chan struct{})
			server := httptest.NewServer(f)
			t.Cleanup(server.Close)
			engine, err := open(server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { engine.Close() })
			return engine
		}
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			f := &execFake{stdout: strings.Repeat("x", orchestrator.MaxTailBytes) + "the end\n", code: 7}
			got, err := start(t, f).Exec(context.Background(), "abc", []string{"check", "--now"}, "app")
			if err != nil || got.ExitCode != 7 || !got.Cut || len(got.Output) != orchestrator.MaxTailBytes || !strings.HasSuffix(string(got.Output), "the end\n") {
				t.Fatal(err, got.ExitCode, got.Cut, len(got.Output))
			}
			asked := <-f.asked
			var command []string
			for _, part := range asked["Cmd"].([]any) {
				command = append(command, part.(string))
			}
			if !slices.Equal(command, []string{"check", "--now"}) || asked["User"] != "app" || asked["AttachStdout"] != true || asked["AttachStderr"] != true {
				t.Fatal(asked)
			}
		})
		t.Run(kind+" stderr", func(t *testing.T) {
			t.Parallel()
			got, err := start(t, &execFake{stderr: "no\n"}).Exec(context.Background(), "abc", []string{"check"}, "")
			if err != nil || got.ExitCode != 0 || got.Cut || string(got.Output) != "no\n" {
				t.Fatal(err, got)
			}
		})
		t.Run(kind+" hangs", func(t *testing.T) {
			t.Parallel()
			f := &execFake{stdout: "looking\n", hang: true}
			engine := start(t, f)
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			began := time.Now()
			_, err := engine.Exec(ctx, "abc", []string{"check"}, "")
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 5*time.Second {
				t.Fatal(err, time.Since(began))
			}
			select {
			case <-f.hungUp:
			case <-time.After(5 * time.Second):
				t.Fatal("the connection stayed open")
			}
			// The engine serves the next command.
			<-f.asked
			f.hang = false
			f.hungUp = make(chan struct{})
			if _, err := engine.Exec(context.Background(), "abc", []string{"check"}, ""); err != nil {
				t.Fatal(err)
			}
		})
	}
}
