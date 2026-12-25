package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"

	"github.com/docker/docker/client"
)

func TestAdapterContainerRemovalFailures(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			body := `{"message":"injected","response":` + fmt.Sprint(status) + `}`
			transport := contextTransport(func(r *http.Request) (*http.Response, error) { return contextResponse(r, status, body), nil })
			cli, err := client.NewClientWithOpts(client.WithHost("http://localhost"), client.WithVersion("1.44"), client.WithHTTPClient(&http.Client{Transport: transport}))
			if err != nil {
				t.Fatal(err)
			}
			p, conn := newContextTestEngine(t, context.Background())
			conn.Client.Transport = transport
			for _, engine := range []Engine{&DockerEngine{cli: cli}, p} {
				for _, op := range []func(context.Context, string) error{engine.StopService, engine.RemoveService} {
					err := op(context.Background(), "immutable-id")
					if (err != nil) != (status != http.StatusNotFound) {
						t.Errorf("%T status %d: %v", engine, status, err)
					}
				}
			}
		})
	}
}

func TestDockerCanceledStartCleanupUsesCreatedID(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var removed string
	transport := contextTransport(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/create"):
			return contextResponse(r, 201, `{"Id":"created-immutable-id"}`), nil
		case strings.HasSuffix(r.URL.Path, "/start"):
			cancel()
			return nil, context.Canceled
		case r.Method == http.MethodDelete:
			removed = r.URL.Path
			if r.Context().Err() != nil {
				t.Error("cleanup inherited cancellation")
			}
			deadline, ok := r.Context().Deadline()
			if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > time.Minute {
				t.Error("cleanup missing bounded deadline")
			}
			return contextResponse(r, 500, `{"message":"cleanup denied"}`), nil
		default:
			t.Fatalf("unexpected request %s", r.URL)
			return nil, nil
		}
	})
	cli, err := client.NewClientWithOpts(client.WithHost("http://localhost"), client.WithVersion("1.44"), client.WithHTTPClient(&http.Client{Transport: transport}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = (&DockerEngine{cli: cli}).StartService(ctx, "web", &config.Service{Image: "busybox"}, "stack", StartOptions{})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "cleanup denied") || !strings.Contains(removed, "created-immutable-id") {
		t.Fatalf("err %v, removed %q", err, removed)
	}
}

func TestCanceledCreateReportsUnknownOutcomeWithoutNameCleanup(t *testing.T) {
	for _, adapter := range []string{"docker", "podman"} {
		t.Run(adapter, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var deletes []string
			creates := 0
			transport := contextTransport(func(r *http.Request) (*http.Response, error) {
				// The Podman binding can invoke its transport again with a cancelled
				// context; model a transport that refuses to send those attempts.
				if err := r.Context().Err(); err != nil {
					return nil, err
				}
				if r.Method == http.MethodDelete {
					deletes = append(deletes, r.URL.Path)
					return contextResponse(r, 204, ""), nil
				}
				if strings.HasSuffix(r.URL.Path, "/containers/create") {
					creates++
					cancel()
					return nil, context.Canceled
				}
				t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				return nil, nil
			})
			var engine Engine
			if adapter == "docker" {
				cli, err := client.NewClientWithOpts(client.WithHost("http://localhost"), client.WithVersion("1.44"), client.WithHTTPClient(&http.Client{Transport: transport}))
				if err != nil {
					t.Fatal(err)
				}
				defer cli.Close()
				engine = &DockerEngine{cli: cli}
			} else {
				p, conn := newContextTestEngine(t, context.Background())
				conn.Client.Transport = transport
				engine = p
			}
			_, err := engine.StartService(ctx, "web", &config.Service{Image: "busybox"}, "stack", StartOptions{})
			if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "unknown") || !strings.Contains(err.Error(), "stack_web") {
				t.Fatalf("create outcome not reported: %v", err)
			}
			if len(deletes) != 0 || creates != 1 {
				t.Fatalf("creates=%d, unsafe deletions=%v", creates, deletes)
			}
		})
	}
}

func TestResourceErrorUnwrap(t *testing.T) {
	x := errors.New("failure")
	err := &ResourceError{Operation: "remove", Resource: "x", ID: "id", Err: x}
	if !errors.Is(err, x) {
		t.Fatal(err)
	}
}

func TestLocalImageIDRejectsEmptyInspectID(t *testing.T) {
	for _, adapter := range []string{"docker", "podman"} {
		for _, tc := range []struct {
			name, body string
			wantErr    bool
		}{
			{"empty ID", `{}`, true},
			{"valid ID", `{"Id":"sha256:immutable"}`, false},
		} {
			t.Run(adapter+"/"+tc.name, func(t *testing.T) {
				transport := contextTransport(func(r *http.Request) (*http.Response, error) {
					if strings.HasSuffix(r.URL.Path, "/exists") {
						return contextResponse(r, 204, ""), nil
					}
					return contextResponse(r, 200, tc.body), nil
				})
				var engine Engine
				if adapter == "docker" {
					cli, err := client.NewClientWithOpts(client.WithHost("http://localhost"), client.WithVersion("1.44"), client.WithHTTPClient(&http.Client{Transport: transport}))
					if err != nil {
						t.Fatal(err)
					}
					defer cli.Close()
					engine = &DockerEngine{cli: cli}
				} else {
					p, conn := newContextTestEngine(t, context.Background())
					conn.Client.Transport = transport
					engine = p
				}
				id, err := engine.LocalImageID(context.Background(), "example:tag", "")
				if tc.wantErr {
					if err == nil || !strings.Contains(err.Error(), "example:tag") || !strings.Contains(err.Error(), "retained") {
						t.Fatalf("id=%q error=%v", id, err)
					}
				} else if err != nil || id != "sha256:immutable" {
					t.Fatalf("id=%q error=%v", id, err)
				}
			})
		}
	}
}

func TestLocalImageIDAbsentAndInspectFailure(t *testing.T) {
	for _, adapter := range []string{"docker", "podman"} {
		for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
			t.Run(adapter+"/"+http.StatusText(status), func(t *testing.T) {
				transport := contextTransport(func(r *http.Request) (*http.Response, error) {
					return contextResponse(r, status, fmt.Sprintf(`{"message":"injected","response":%d}`, status)), nil
				})
				var engine Engine
				if adapter == "docker" {
					cli, err := client.NewClientWithOpts(client.WithHost("http://localhost"), client.WithVersion("1.44"), client.WithHTTPClient(&http.Client{Transport: transport}))
					if err != nil {
						t.Fatal(err)
					}
					defer cli.Close()
					engine = &DockerEngine{cli: cli}
				} else {
					p, conn := newContextTestEngine(t, context.Background())
					conn.Client.Transport = transport
					engine = p
				}
				id, err := engine.LocalImageID(context.Background(), "example:tag", "")
				if id != "" || (err != nil) != (status != http.StatusNotFound) {
					t.Fatalf("id=%q error=%v", id, err)
				}
			})
		}
	}
}

func TestCreateEmptyIDReportsActualContainerWithoutCleanup(t *testing.T) {
	for _, adapter := range []string{"docker", "podman"} {
		for _, containerName := range []string{"", "custom-name"} {
			t.Run(adapter+"/"+containerName, func(t *testing.T) {
				var calls []string
				transport := contextTransport(func(r *http.Request) (*http.Response, error) {
					calls = append(calls, r.Method+" "+r.URL.Path)
					if !strings.HasSuffix(r.URL.Path, "/containers/create") {
						t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
					}
					return contextResponse(r, 201, `{"Id":""}`), nil
				})
				var engine Engine
				if adapter == "docker" {
					cli, err := client.NewClientWithOpts(client.WithHost("http://localhost"), client.WithVersion("1.44"), client.WithHTTPClient(&http.Client{Transport: transport}))
					if err != nil {
						t.Fatal(err)
					}
					defer cli.Close()
					engine = &DockerEngine{cli: cli}
				} else {
					p, conn := newContextTestEngine(t, context.Background())
					conn.Client.Transport = transport
					engine = p
				}
				_, err := engine.StartService(context.Background(), "web", &config.Service{Image: "busybox", ContainerName: containerName}, "stack", StartOptions{})
				wantName := containerName
				if wantName == "" {
					wantName = "stack_web"
				}
				if err == nil || !strings.Contains(err.Error(), "outcome unknown") || !strings.Contains(err.Error(), fmt.Sprintf("container %q may be retained", wantName)) || len(calls) != 1 {
					t.Fatalf("err=%v calls=%v", err, calls)
				}
			})
		}
	}
}
