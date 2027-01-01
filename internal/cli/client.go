package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

const (
	configFile  = ".config/brine/cli.json"
	maxAnswer   = 16 << 20
	readTimeout = time.Minute
)

// client talks to one Brine. It follows no redirect, so the token goes nowhere
// else, and opens a connection for each request, so that Go's client never sends
// one a second time.
type client struct {
	base, host, token, agent string
	http                     *http.Client
	// missed is set once Brine did not have an address that was asked for, to
	// the release it says it is, "" where it says none.
	missed atomic.Pointer[string]
}

// The headers Brine answers a token with: its release, and what the token acts
// as, in words.
const (
	releaseHeader = "Brine-Version"
	tokenHeader   = "Brine-Token"
)

// target is the address and token from the environment, or else from the file.
// They are never mixed: a saved token goes only to the address saved with it.
func target(env Env) (address, token string, err error) {
	address, token = env.Getenv("BRINE_URL"), env.Getenv("BRINE_TOKEN")
	file := env.Getenv("BRINE_TOKEN_FILE")
	switch {
	case address == "" && token == "" && file == "":
		return savedTarget(filepath.Join(env.Home, configFile))
	case token != "" && file != "":
		return "", "", wrongUse("set BRINE_TOKEN_FILE or BRINE_TOKEN, not both")
	case address == "" || token == "" && file == "":
		return "", "", wrongUse("set both BRINE_URL and BRINE_TOKEN_FILE (or BRINE_TOKEN)")
	case file != "":
		data, err := os.ReadFile(file)
		if err != nil {
			return "", "", wrongUse("BRINE_TOKEN_FILE cannot be read: %v", errors.Unwrap(err))
		}
		token = string(data)
	}
	return address, token, nil
}

func savedTarget(path string) (address, token string, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", wrongUse("not logged in: run brinectl login, or set BRINE_URL and BRINE_TOKEN_FILE")
	}
	if err != nil {
		return "", "", wrongUse("~/%s cannot be read: %v", configFile, errors.Unwrap(err))
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", "", wrongUse("~/%s is not a file", configFile)
	}
	if info.Mode().Perm()&0077 != 0 {
		return "", "", wrongUse("others can read ~/%s, which holds a token; run: chmod 600 ~/%s", configFile, configFile)
	}
	var saved struct {
		URL   string `json:"url"`
		Token string `json:"token"`
	}
	d := json.NewDecoder(io.LimitReader(f, 64<<10))
	d.DisallowUnknownFields()
	if d.Decode(&saved) != nil || saved.URL == "" || saved.Token == "" {
		return "", "", wrongUse(`~/%s has to be {"url": "https://…", "token": "…"}`, configFile)
	}
	return saved.URL, saved.Token, nil
}

func newClient(env Env, insecure bool) (*client, error) {
	address, token, err := target(env)
	if err != nil {
		return nil, err
	}
	return dial(env.Version, address, token, insecure)
}

// parseAddress is Brine's address. Its errors do not repeat what was given,
// which may be a token typed in the wrong place.
func parseAddress(address string, insecure bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSuffix(strings.TrimSpace(address), "/"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, wrongUse("the address of Brine has to be like https://brine.example.com")
	}
	if u.Scheme == "http" && !insecure && !loopback(u.Hostname()) {
		return nil, wrongUse("http would send the token readable to anyone on the way; use https, or --insecure-http to do it all the same")
	}
	return u, nil
}

// dial makes the client of the Brine at address. Nothing is sent.
func dial(version, address, token string, insecure bool) (*client, error) {
	token = strings.TrimSpace(token)
	if token == "" || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return nil, wrongUse("the token is empty or not one line of text")
	}
	u, err := parseAddress(address, insecure)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	transport.ForceAttemptHTTP2 = false
	// The clone's own offers HTTP/2, which a proxy then answers with.
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	return &client{base: u.String(), host: u.Host, token: token, agent: "brinectl/" + version,
		http: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

// answerError is an answer that is not a success. brine says it is Brine's own.
type answerError struct {
	status int
	brine  bool
	text   string
	// details are the lines Brine says beside it.
	details []string
	// asked are the services that said not now.
	asked []notNow
}

func (e *answerError) Error() string { return e.text }

// linkError is no whole answer. sent is false when nothing can have been sent.
type linkError struct {
	sent bool
	text string
}

func (e *linkError) Error() string { return e.text }

// do sends one request, once. The caller closes the body of a success.
func (c *client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	sent := false
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { sent = true }})
	r, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Accept", "application/json")
	r.Header.Set("User-Agent", c.agent)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(r)
	if err != nil {
		return nil, &linkError{sent: sent, text: c.linkText(err)}
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	out := &answerError{status: resp.StatusCode}
	var said struct {
		Error   string   `json:"error"`
		Details []string `json:"details"`
		Asked   []notNow `json:"asked"`
	}
	text, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case json.Unmarshal(text, &said) == nil && said.Error != "":
		out.brine, out.text, out.details, out.asked = true, said.Error, said.Details, said.Asked
	case resp.StatusCode/100 == 3:
		out.text = c.host + " answered with a redirect, which is not followed; use the address it leads to"
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
		// Brine answers what it has in JSON, so this address is not there.
		release := resp.Header.Get(releaseHeader)
		c.missed.Store(&release)
		out.text = c.host + " does not have this address; it may not be Brine"
	default:
		out.text = fmt.Sprintf("%s answered %d %s", c.host, resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	return nil, out
}

func (c *client) linkText(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return c.host + " did not answer in time"
	case errors.Is(err, context.Canceled):
		return "interrupted"
	}
	if u := (*url.Error)(nil); errors.As(err, &u) {
		err = u.Err
	}
	return "the connection to " + c.host + " failed: " + err.Error()
}

// whole reads all of a success, and into, when set, takes its JSON.
func (c *client) whole(ctx context.Context, method, path string, body, into any) ([]byte, error) {
	resp, err := c.do(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	switch {
	case err != nil:
		return nil, &linkError{sent: true, text: c.linkText(err)}
	case len(data) > maxAnswer:
		return nil, &linkError{sent: true, text: "the answer is too long"}
	case into != nil && json.Unmarshal(data, into) != nil:
		return nil, &linkError{sent: true, text: c.host + " gave an answer that is not Brine's"}
	}
	return data, nil
}

func (c *client) get(ctx context.Context, path string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	_, err := c.whole(ctx, http.MethodGet, path, nil, into)
	return err
}
