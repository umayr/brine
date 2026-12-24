package registrylogin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewChecksWhatIsTyped(t *testing.T) {
	for typed, want := range map[string]string{
		"ghcr.io": "ghcr.io", " GHCR.io ": "ghcr.io", "registry.example.com:5000": "registry.example.com:5000", "192.0.2.1:5000": "192.0.2.1:5000", "192.168.1.5:5000": "192.168.1.5:5000",
		"docker.io": "docker.io", "index.docker.io": "docker.io", "registry-1.docker.io": "docker.io",
		"": "", "acme": "", "ghcr.io/acme": "", "https://ghcr.io": "", "user@ghcr.io": "", ".docker.io": "", "evil-docker.io": "evil-docker.io", "x.docker.io": "x.docker.io",
	} {
		l, err := New(typed, "u", "p", true, nil)
		if l.Registry != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", typed, l.Registry, err)
		}
	}
	for _, bad := range [][2]string{{"", "p"}, {"u", ""}, {"u", "p\nq"}, {"u\r", "p"}} {
		if _, err := New("ghcr.io", bad[0], bad[1], true, nil); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	// Each host has another registry at such an address.
	for _, own := range []string{"localhost:5000", "registry:5000", "localhost", "127.0.0.1:5000", "127.0.0.2:5000", "127.1:5000", "0.0.0.0:5000", "registry.localhost:5000", "[::1]:5000"} {
		if _, err := New(own, "u", "p", true, nil); err == nil || !strings.Contains(err.Error(), "another registry on each host") {
			t.Errorf("%s for all hosts: %v", own, err)
		}
		if l, err := New(own, "u", "p", false, []string{"one"}); err != nil || l.Registry != own {
			t.Errorf("%s for one host: %v", own, err)
		}
	}
	if _, err := New("ghcr.io", "u", "p", false, nil); err == nil {
		t.Error("a login for no host was taken")
	}
}

func TestStoreGivesALoginToItsHostsOnly(t *testing.T) {
	s := Open(t.TempDir())
	for _, l := range []struct {
		registry string
		all      bool
		hosts    []string
	}{{"ghcr.io", false, []string{"one"}}, {"docker.io", true, nil}} {
		login, err := New(l.registry, "u", "p-"+l.registry, l.all, l.hosts)
		if err != nil || s.Save(login) != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		host, registry string
		want           bool
	}{{"one", "ghcr.io", true}, {"two", "ghcr.io", false}, {"two", "docker.io", true}, {"one", "ghcr.io.example.com", false}, {"one", "", false}} {
		if l, err := s.For(c.host, c.registry); err != nil || (l != nil) != c.want || (l != nil && l.Password != "p-"+c.registry) {
			t.Error(c, l, err)
		}
	}
	if err := s.Delete("ghcr.io"); err != nil {
		t.Fatal(err)
	}
	if list, err := s.List(); err != nil || len(list) != 1 || list[0].Registry != "docker.io" {
		t.Fatal(list, err)
	}
	// A file others can read, or that is damaged, is not "no logins".
	path := filepath.Join(filepath.Dir(s.path), File)
	for name, spoil := range map[string]func() error{
		"readable by others": func() error { return os.Chmod(path, 0o644) },
		"damaged":            func() error { os.Remove(path); return os.WriteFile(path, []byte("{"), 0o600) },
	} {
		if err := spoil(); err != nil {
			t.Fatal(err)
		}
		if _, err := s.For("one", "docker.io"); err != ErrUnreadable {
			t.Error(name, err)
		}
		if err := s.Delete("docker.io"); err != ErrUnreadable {
			t.Error(name, "was written over: ", err)
		}
	}
}
