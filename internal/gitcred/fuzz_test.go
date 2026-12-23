package gitcred

import (
	"net/url"
	"strings"
	"testing"
)

// An address that is accepted never carries a password, and reading one for
// its host never fails badly.
func FuzzGitAddress(f *testing.F) {
	for _, s := range []string{
		"https://git.example.com/a.git", "https://user:secret@git.example.com/a", "ssh://git@git.example.com:2222/a",
		"git@git.example.com:a/b.git", "/srv/git/a", "https://[::1]:443/a", "ext::sh -c x", "http://a@b@c/", "HTTPS://t@h", "//:@",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, address string) {
		kind, host := Remote(address)
		if (kind != "") != (host != "") && kind != SSH {
			t.Fatalf("kind %q host %q", kind, host)
		}
		_, _ = Host(address, HTTPS)
		if CheckURL(address) != nil {
			return
		}
		if u, err := url.Parse(address); err == nil && u.User != nil && u.Scheme != "" {
			if _, set := u.User.Password(); set || strings.HasPrefix(u.Scheme, "http") {
				t.Fatalf("accepted an address with a secret: %q", address)
			}
		}
	})
}

// Whatever is pasted into the credential form is refused or comes out as one
// line for each key, and nothing with a line break is saved as a login.
func FuzzCredential(f *testing.F) {
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
	f.Add("git.example.com", "user", "token", "git.example.com "+key)
	f.Add("h:22", "u\n", "t", key+"\n# comment\n@cert-authority x")
	f.Add("-h", "", "", "host")
	f.Add("h", "u", "t", `from="x" `+key)
	f.Fuzz(func(t *testing.T, host, user, token, keys string) {
		if e, err := NewHTTPS(host, user, token); err == nil && strings.ContainsAny(e.Host+e.Username+e.Token, "\r\n\x00") {
			t.Fatalf("saved a line break: %+v", e)
		}
		lines, fingerprints, err := HostKeys(keys)
		if err != nil {
			return
		}
		if len(lines) == 0 || len(lines) != len(fingerprints) || strings.ContainsAny(strings.Join(lines, ""), "\r\n") {
			t.Fatalf("keys %q", lines)
		}
		_, _ = NewSSH(host, token, keys, strings.Join(fingerprints, " "))
	})
}
