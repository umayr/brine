//go:build linux || darwin

// managed-stop-proxy is disposable test instrumentation, never a product
// endpoint or executor. It gates one real HTTP204 Stop reply after the effect.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

var denied = errors.New("disposable Stop fixture unavailable")
var stopPath = regexp.MustCompile(`^/(?:v[0-9]+\.[0-9]+/)?containers/([a-f0-9]{64})/stop$`)
var immutableID = regexp.MustCompile(`^[a-f0-9]{64}$`)

type gate struct {
	arm, event, counts string
	wait               time.Duration
	mu                 sync.Mutex
}

func privateRead(path string) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "fixture control")
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode() != 0600 || st.Size() > 4096 {
		return nil, denied
	}
	stat, ok := st.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		return nil, denied
	}
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(data) > 4096 {
		return nil, denied
	}
	return data, nil
}

func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return denied
	}
	_, e := f.Write(data)
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil || closeErr != nil {
		return denied
	}
	return nil
}

// publishEvent makes the event visible only after its complete bytes are
// durable: a reader never observes an empty or partial event file.
func publishEvent(path string, data []byte) error {
	pending := path + ".pending"
	if writeNew(pending, data) != nil {
		return denied
	}
	if os.Link(pending, path) != nil || os.Remove(pending) != nil {
		return denied
	}
	return syncParent(path)
}

func syncParent(path string) error {
	f, err := os.Open(filepath.Dir(path))
	if err != nil {
		return denied
	}
	defer f.Close()
	return f.Sync()
}

func (g *gate) before(id string) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	armed := false
	data, err := privateRead(g.arm)
	if err == nil {
		if string(data) != id+"\n" {
			return false, denied
		}
		armed = true
	} else if !os.IsNotExist(err) {
		return false, denied
	}
	counts := map[string]int{}
	data, err = privateRead(g.counts)
	if err == nil {
		if json.Unmarshal(data, &counts) != nil || counts == nil || len(counts) > 8 {
			return false, denied
		}
		canonical, err := json.Marshal(counts)
		if err != nil || !bytes.Equal(data, canonical) {
			return false, denied
		}
		for key, n := range counts {
			if !immutableID.MatchString(key) || n < 1 || n > 8 {
				return false, denied
			}
		}
	} else if !os.IsNotExist(err) {
		return false, denied
	}
	counts[id]++
	if len(counts) > 8 || counts[id] > 8 {
		return false, denied
	}
	data, err = json.Marshal(counts)
	if err != nil {
		return false, denied
	}
	pending := g.counts + ".pending"
	if writeNew(pending, data) != nil || os.Rename(pending, g.counts) != nil || syncParent(g.counts) != nil {
		return false, denied
	}
	return armed, nil
}
func (g *gate) after(ctx context.Context, id string, status int) error {
	if status != http.StatusNoContent {
		return nil
	}
	g.mu.Lock()
	data, err := privateRead(g.arm)
	if err == nil && string(data) == id+"\n" {
		err = publishEvent(g.event, []byte(id+"\n"))
	} else {
		err = denied
	}
	g.mu.Unlock()
	if err != nil {
		return denied
	}
	timer := time.NewTimer(g.wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
	return denied // Neither cancellation nor timeout forwards the reply or retries.
}

type requestGateKey struct{}
type gatedRequest struct {
	id    string
	armed bool
}

func (g *gate) handler(upstream http.RoundTripper) http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(&url.URL{Scheme: "http", Host: "fixture-docker"})
			p.Out.GetBody = nil
		},
		Transport: upstream,
		ErrorLog:  log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "disposable Stop transport unavailable", http.StatusBadGateway)
		},
		ModifyResponse: func(response *http.Response) error {
			selected, _ := response.Request.Context().Value(requestGateKey{}).(gatedRequest)
			if !selected.armed || response.StatusCode != http.StatusNoContent {
				return nil
			}
			if response.Body.Close() != nil {
				return denied
			}
			return g.after(response.Request.Context(), selected.id, response.StatusCode)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop") {
			match := stopPath.FindStringSubmatch(r.URL.Path)
			if len(match) != 2 {
				http.Error(w, "immutable Stop ID required", http.StatusForbidden)
				return
			}
			armed, err := g.before(match[1])
			if err != nil {
				http.Error(w, "disposable Stop controls unavailable", http.StatusForbidden)
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), requestGateKey{}, gatedRequest{match[1], armed}))
		}
		proxy.ServeHTTP(w, r)
	})
}

func allowed(actions, runner, goos string) bool {
	return actions == "true" && runner == "github-hosted" && goos == "linux"
}
func run(args []string) error {
	if !allowed(os.Getenv("GITHUB_ACTIONS"), os.Getenv("RUNNER_ENVIRONMENT"), runtime.GOOS) {
		return denied
	}
	flags := flag.NewFlagSet("managed-stop-proxy", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var socket, upstream string
	g := &gate{wait: 30 * time.Second}
	flags.StringVar(&socket, "socket", "", "")
	flags.StringVar(&upstream, "upstream", "", "")
	flags.StringVar(&g.arm, "arm", "", "")
	flags.StringVar(&g.event, "event", "", "")
	flags.StringVar(&g.counts, "counts", "", "")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return denied
	}
	parent := filepath.Dir(socket)
	for _, path := range []string{socket, upstream, g.arm, g.event, g.counts} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return denied
		}
	}
	seen := map[string]bool{upstream: true}
	for _, path := range []string{socket, g.arm, g.event, g.counts} {
		if filepath.Dir(path) != parent || seen[path] {
			return denied
		}
		seen[path] = true
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return denied
		}
	}
	st, err := os.Lstat(parent)
	if err != nil || !st.IsDir() || st.Mode() != os.ModeDir|0700 {
		return denied
	}
	stat, ok := st.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return denied
	}
	st, err = os.Lstat(upstream)
	if err != nil || st.Mode()&os.ModeSocket == 0 {
		return denied
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return denied
	}
	defer listener.Close()
	if os.Chmod(socket, 0600) != nil {
		return denied
	}
	transport := &http.Transport{MaxConnsPerHost: 8, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", upstream)
	}}
	defer transport.CloseIdleConnections()
	server := &http.Server{Handler: g.handler(transport), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 35 * time.Second, MaxHeaderBytes: 16 << 10}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = server.Close()
		case <-stopped:
		}
	}()
	err = server.Serve(listener)
	close(stopped)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return denied
}
func main() {
	if run(os.Args[1:]) != nil {
		fmt.Fprintln(os.Stderr, denied)
		os.Exit(1)
	}
}
