// Package gitcred keeps the owner's credentials for Git hosts. They are written
// by the owner and read only by Brine's Git commands: nothing shows them again.
package gitcred

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
)

const (
	HTTPS = "https"
	SSH   = "ssh"

	// File is the store's name in the data directory.
	File = "git-credentials.json"

	maxEntries = 100
)

// ErrUnreadable means the file is there and cannot be used. It is never read as
// "no credentials".
var ErrUnreadable = errors.New("the saved Git credentials cannot be read")

// Entry is one host's credential. Host is a name, with the port when it is not
// the usual one.
type Entry struct {
	Host     string `json:"host"`
	Kind     string `json:"kind"`
	Username string `json:"username,omitempty"`
	Token    string `json:"token,omitempty"`
	Key      string `json:"key,omitempty"`
	// HostKeys are the host's public keys, one authorized_keys line each.
	HostKeys []string `json:"host_keys,omitempty"`
}

// Summary is what may be shown of an entry: nothing secret.
type Summary struct {
	Host, Kind   string
	Fingerprints []string // of the host's keys, for SSH
}

// Store reads and writes the file in a data directory.
type Store struct {
	path string
	mu   sync.Mutex
}

// Open returns the store of dataDir. Nothing is created until the first save.
func Open(dataDir string) *Store { return &Store{path: filepath.Join(dataDir, File)} }

func (s *Store) read() ([]Entry, error) {
	info, err := os.Lstat(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, ErrUnreadable
	}
	data, err := os.ReadFile(s.path)
	var entries []Entry
	if err != nil || json.Unmarshal(data, &entries) != nil {
		return nil, ErrUnreadable
	}
	return entries, nil
}

func (s *Store) write(entries []Entry) error {
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".git-credentials-*") // mode 0600
	if err != nil {
		return errors.New("the credential could not be saved")
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if errors.Join(err, f.Sync(), f.Close()) != nil || os.Rename(f.Name(), s.path) != nil {
		return errors.New("the credential could not be saved")
	}
	return nil
}

// List is every saved credential, without its secrets.
func (s *Store) List() ([]Summary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := s.read()
	if err != nil {
		return nil, err
	}
	out := make([]Summary, 0, len(entries))
	for _, e := range entries {
		sum := Summary{Host: e.Host, Kind: e.Kind}
		for _, line := range e.HostKeys {
			if key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line)); err == nil {
				sum.Fingerprints = append(sum.Fingerprints, ssh.FingerprintSHA256(key))
			}
		}
		out = append(out, sum)
	}
	return out, nil
}

// Save adds a credential, or replaces the one of the same host and kind.
func (s *Store) Save(e Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := s.read()
	if err != nil {
		return err
	}
	entries = slices.DeleteFunc(entries, func(x Entry) bool { return x.Host == e.Host && x.Kind == e.Kind })
	if len(entries) >= maxEntries {
		return errors.New("too many saved credentials")
	}
	return s.write(append(entries, e))
}

// Delete removes the credential of a host and kind.
func (s *Store) Delete(host, kind string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := s.read()
	if err != nil {
		return err
	}
	return s.write(slices.DeleteFunc(entries, func(x Entry) bool { return x.Host == host && x.Kind == kind }))
}

// Find is the credential for a remote, or nil when none is saved for it or the
// remote is not one that takes a credential.
func (s *Store) Find(remote string) (*Entry, error) {
	kind, host := Remote(remote)
	if kind == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := s.read()
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Kind == kind && e.Host == host {
			return &e, nil
		}
	}
	return nil, nil
}

// Remote reads a Git remote's kind and host as credentials are kept by. Both are
// empty for a local path or any other transport.
func Remote(remote string) (kind, host string) {
	if !strings.Contains(remote, "://") {
		// scp style: user@host:path. A slash before the colon is a local path.
		at, _, ok := strings.Cut(remote, ":")
		if !ok || strings.Contains(at, "/") {
			return "", ""
		}
		at = at[strings.LastIndex(at, "@")+1:]
		return SSH, strings.ToLower(at)
	}
	u, err := url.Parse(remote)
	if err != nil || u.Hostname() == "" {
		return "", ""
	}
	switch u.Scheme {
	case HTTPS:
		return HTTPS, normalizeHost(u.Host, "443")
	case SSH:
		return SSH, normalizeHost(u.Host, "22")
	}
	return "", ""
}

func normalizeHost(host, usual string) string {
	return strings.TrimSuffix(strings.ToLower(host), ":"+usual)
}

// ErrPasswordInURL refuses a secret in a repository's address.
var ErrPasswordInURL = errors.New("the Git URL has a password or token in it; remove it and save a credential in Settings → Git")

// CheckURL refuses a URL that carries a secret: a password, or any user name in
// an HTTP URL, where forges take a token as the user name.
func CheckURL(remote string) error {
	scheme, rest, ok := strings.Cut(remote, "://")
	if !ok {
		return nil
	}
	authority, _, _ := strings.Cut(rest, "/")
	at := strings.LastIndex(authority, "@")
	if at < 0 {
		return nil
	}
	if strings.HasPrefix(strings.ToLower(scheme), "http") || strings.Contains(authority[:at], ":") {
		return ErrPasswordInURL
	}
	return nil
}

var hostName = func(c rune) bool {
	return !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == ':' || c == '[' || c == ']')
}

// Host checks a host as typed and returns it as credentials are kept by.
func Host(typed, kind string) (string, error) {
	host := strings.ToLower(strings.TrimSpace(typed))
	if host == "" || len(host) > 259 || strings.IndexFunc(host, hostName) >= 0 || strings.HasPrefix(host, "-") {
		return "", errors.New("enter the host alone, such as github.com or git.example.com:2222")
	}
	usual := "443"
	if kind == SSH {
		usual = "22"
	}
	return normalizeHost(host, usual), nil
}

// NewHTTPS checks a user name and token.
func NewHTTPS(typedHost, username, token string) (Entry, error) {
	host, err := Host(typedHost, HTTPS)
	if err != nil {
		return Entry{}, err
	}
	if username == "" || token == "" || len(username) > 256 || len(token) > 4096 || strings.ContainsAny(username+token, "\x00\r\n") {
		return Entry{}, errors.New("enter a user name and a token, each on one line")
	}
	return Entry{Host: host, Kind: HTTPS, Username: username, Token: token}, nil
}

// HostKeys reads the host's public keys, as ssh-keyscan or known_hosts writes
// them or as bare public keys, and their fingerprints.
func HostKeys(text string) (lines, fingerprints []string, err error) {
	bad := errors.New("paste the host's public key lines, as ssh-keyscan prints them")
	if len(text) > 16<<10 {
		return nil, nil, bad
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "@") {
			return nil, nil, bad // a marker such as @cert-authority
		}
		// A known_hosts line names the host before the key; a public key starts
		// with its type.
		fields := strings.Fields(line)
		if !strings.HasPrefix(fields[0], "ssh-") && !strings.HasPrefix(fields[0], "ecdsa-") && !strings.HasPrefix(fields[0], "sk-") {
			fields = fields[1:]
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.Join(fields, " ")))
		if err != nil || key.Type() != fields[0] {
			return nil, nil, bad
		}
		lines = append(lines, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))))
		fingerprints = append(fingerprints, ssh.FingerprintSHA256(key))
	}
	if len(lines) == 0 || len(lines) > 8 {
		return nil, nil, bad
	}
	return lines, fingerprints, nil
}

// NewSSH checks a private key and the host's keys. confirmed is what the owner
// confirmed: every fingerprint of those keys, separated by spaces.
func NewSSH(typedHost, key, hostKeys, confirmed string) (Entry, error) {
	host, err := Host(typedHost, SSH)
	if err != nil {
		return Entry{}, err
	}
	key = strings.TrimSpace(strings.ReplaceAll(key, "\r\n", "\n")) + "\n"
	if len(key) > 16<<10 {
		return Entry{}, errors.New("the private key is too large")
	}
	if _, err := ssh.ParsePrivateKey([]byte(key)); err != nil {
		var locked *ssh.PassphraseMissingError
		if errors.As(err, &locked) {
			return Entry{}, errors.New("the private key has a passphrase; use a key without one")
		}
		return Entry{}, errors.New("that is not an SSH private key")
	}
	lines, fingerprints, err := HostKeys(hostKeys)
	if err != nil {
		return Entry{}, err
	}
	if confirmed != strings.Join(fingerprints, " ") {
		return Entry{}, errors.New("check the host key fingerprint and confirm it")
	}
	return Entry{Host: host, Kind: SSH, Key: key, HostKeys: lines}, nil
}
