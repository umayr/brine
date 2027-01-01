package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The SecretSource contract, described on the provider interface. Every
// built-in kind runs the same invariants through Registry. Where the secure
// file reader is unavailable, acquisitions must fail closed instead.

const (
	sentinel         = "SENTINEL-6f1c"
	contractEndpoint = "https://secrets.invalid"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func respond(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: -1}, nil
}

type contractSource struct {
	name   string
	kind   Kind
	remote bool // acquisition goes through the transport
	// config writes the credential or source file holding content.
	config   func(t *testing.T, dir, content string) Config
	selector Selector
	// reply is the upstream answer that yields value from a remote source.
	reply func(r *http.Request, value string) (*http.Response, error)
}

func contractSources() []contractSource {
	return []contractSource{
		{
			name: "vault", kind: KindVault, remote: true,
			config: func(t *testing.T, dir, content string) Config {
				return vaultFixture(t, contractEndpoint, writeFixture(t, dir, sentinel+"-token", content))
			},
			selector: vaultBinding(),
			reply: func(_ *http.Request, value string) (*http.Response, error) {
				return respond(200, `{"data":{"data":{"password":`+strconv.Quote(value)+`},"metadata":{"version":3}}}`)
			},
		},
		{
			name: "infisical", kind: KindInfisical, remote: true,
			config: func(t *testing.T, dir, content string) Config {
				ref := writeFixture(t, dir, sentinel+"-credential", content)
				return Config{Version: SchemaVersion, Connections: map[string]ConnectionConfig{
					"infisical": {Infisical: &InfisicalConfig{Endpoint: contractEndpoint, ProjectID: "fixture-project", Environment: "prod", Folder: "/approved", ClientIDFile: ref, ClientSecretFile: ref}},
				}}
			},
			selector: Selector{Version: SchemaVersion, Connection: "infisical", Infisical: &InfisicalSelector{Key: "PASSWORD"}},
			reply: func(r *http.Request, value string) (*http.Response, error) {
				if r.Method == http.MethodPost {
					return respond(200, `{"accessToken":"`+sentinel+`-access"}`)
				}
				return respond(200, `{"secret":{"secretKey":"PASSWORD","secretValue":`+strconv.Quote(value)+`,"version":5}}`)
			},
		},
		{
			name: "files", kind: KindFile,
			config: func(t *testing.T, dir, content string) Config {
				return Config{Version: SchemaVersion, Connections: map[string]ConnectionConfig{
					"files": {Files: &FilesConfig{Sources: map[string]FileRef{"approved": writeFixture(t, dir, sentinel+"-source", content)}}},
				}}
			},
			selector: Selector{Version: SchemaVersion, Connection: "files", File: &FileSelector{Source: "approved"}},
		},
	}
}

// registry builds a source whose file holds content and whose upstream, if
// any, is transport.
func (s contractSource) registry(t *testing.T, content string, transport roundTripFunc) (*Registry, string) {
	t.Helper()
	dir := t.TempDir()
	r, err := newRegistry(s.config(t, dir, content), nil, transport)
	if err != nil {
		t.Fatal(err)
	}
	return r, dir
}

// assertContractError requires a bare package Error that discloses none of the
// endpoint, the fixture directory or planted sentinel data.
func assertContractError(t *testing.T, err error, want Error, dir string) {
	t.Helper()
	got, ok := err.(Error)
	if !ok || got != want {
		t.Fatalf("got error %v (%T), want %v", err, err, want)
	}
	message := fmt.Sprintf("%s %+v %#v", err.Error(), err, err)
	for _, forbidden := range []string{contractEndpoint, "secrets.invalid", dir, sentinel} {
		if forbidden != "" && strings.Contains(message, forbidden) {
			t.Fatalf("error disclosed %q", forbidden)
		}
	}
}

func assertContractFailure(t *testing.T, r *Registry, ctx context.Context, sel Selector, want Error, dir string) {
	t.Helper()
	v, err := r.Acquire(ctx, sel)
	assertContractError(t, err, want, dir)
	if v.Bytes() != nil {
		t.Fatal("failed acquisition returned plaintext")
	}
}

func TestSecretSourceContract(t *testing.T) {
	fileReader := runtime.GOOS == "linux"
	// closed is the result wherever a file must be read first.
	closed := func(want Error) Error {
		if fileReader {
			return want
		}
		return ErrUnavailable
	}

	for _, source := range contractSources() {
		t.Run(source.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := func(value string) roundTripFunc {
				return func(r *http.Request) (*http.Response, error) {
					calls.Add(1)
					return source.reply(r, value)
				}
			}
			// content is the file content that lets acquisition return value.
			content := func(value string) string {
				if source.remote {
					return sentinel + "-credential"
				}
				return value
			}

			t.Run("capabilities", func(t *testing.T) {
				r, _ := source.registry(t, content(sentinel), upstream(sentinel))
				caps, err := r.Capabilities(source.selector.Connection)
				if err != nil || caps.Kind != source.kind {
					t.Fatalf("capabilities: got %+v, %v, want kind %q", caps, err, source.kind)
				}
			})

			t.Run("value", func(t *testing.T) {
				calls.Store(0)
				r, dir := source.registry(t, content(sentinel), upstream(sentinel))
				if !fileReader {
					assertContractFailure(t, r, context.Background(), source.selector, ErrUnavailable, dir)
					if calls.Load() != 0 {
						t.Fatal("request sent without a readable credential")
					}
					return
				}
				v, err := r.Acquire(context.Background(), source.selector)
				if err != nil || string(v.Bytes()) != sentinel {
					t.Fatalf("acquisition failed: %v", err)
				}
				defer v.Close()
				data, err := json.Marshal(v)
				if len(data) != 0 || !errors.Is(err, ErrValueSerialization) || strings.Contains(err.Error(), sentinel) {
					t.Fatal("acquired value was not refused by JSON serialization")
				}
			})

			t.Run("too large", func(t *testing.T) {
				large := sentinel + strings.Repeat("x", MaxValueBytes)
				r, dir := source.registry(t, content(large), upstream(large))
				assertContractFailure(t, r, context.Background(), source.selector, closed(ErrTooLarge), dir)
			})

			t.Run("context already done", func(t *testing.T) {
				calls.Store(0)
				r, dir := source.registry(t, content(sentinel), upstream(sentinel))
				canceled, cancel := context.WithCancel(context.Background())
				cancel()
				assertContractFailure(t, r, canceled, source.selector, ErrCanceled, dir)
				expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				defer stop()
				assertContractFailure(t, r, expired, source.selector, ErrDeadline, dir)
				if calls.Load() != 0 {
					t.Fatal("request sent after the context was done")
				}
			})

			if source.remote {
				// The upstream blocks until the request context ends, then
				// reports an error that must not reach the caller.
				blocked := func(started func()) roundTripFunc {
					return func(r *http.Request) (*http.Response, error) {
						started()
						<-r.Context().Done()
						return nil, fmt.Errorf("%s %s: %w", sentinel, r.URL, r.Context().Err())
					}
				}
				t.Run("canceled in flight", func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					r, dir := source.registry(t, content(sentinel), blocked(cancel))
					assertContractFailure(t, r, ctx, source.selector, closed(ErrCanceled), dir)
				})
				t.Run("deadline in flight", func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
					defer cancel()
					r, dir := source.registry(t, content(sentinel), blocked(func() {}))
					assertContractFailure(t, r, ctx, source.selector, closed(ErrDeadline), dir)
				})

				for _, failure := range []struct {
					name  string
					reply roundTripFunc
					want  Error
				}{
					{"transport failure", func(r *http.Request) (*http.Response, error) {
						return nil, fmt.Errorf("%s %s", sentinel, r.URL)
					}, ErrUnavailable},
					{"denied", func(*http.Request) (*http.Response, error) { return respond(403, sentinel) }, ErrDenied},
					{"missing", func(*http.Request) (*http.Response, error) { return respond(404, sentinel) }, ErrNotFound},
					{"server failure", func(*http.Request) (*http.Response, error) { return respond(502, sentinel) }, ErrUnavailable},
					{"malformed", func(*http.Request) (*http.Response, error) { return respond(200, sentinel) }, ErrInvalidResponse},
				} {
					t.Run(failure.name, func(t *testing.T) {
						r, dir := source.registry(t, content(sentinel), failure.reply)
						assertContractFailure(t, r, context.Background(), source.selector, closed(failure.want), dir)
					})
				}
				t.Run("invalid credential", func(t *testing.T) {
					r, dir := source.registry(t, sentinel+" two words", upstream(sentinel))
					assertContractFailure(t, r, context.Background(), source.selector, closed(ErrDenied), dir)
				})
			}

			t.Run("wrong selector kind", func(t *testing.T) {
				r, dir := source.registry(t, content(sentinel), upstream(sentinel))
				for _, other := range contractSources() {
					if other.kind == source.kind {
						continue
					}
					sel := other.selector
					sel.Connection = source.selector.Connection
					assertContractFailure(t, r, context.Background(), sel, ErrInvalidSelector, dir)
				}
			})

			t.Run("unknown connection", func(t *testing.T) {
				r, dir := source.registry(t, content(sentinel), upstream(sentinel))
				sel := source.selector
				sel.Connection = sentinel
				assertContractFailure(t, r, context.Background(), sel, ErrDenied, dir)
				_, err := r.Capabilities(sentinel)
				assertContractError(t, err, ErrDenied, dir)
			})
		})
	}
}
