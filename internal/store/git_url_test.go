package store

import (
	"strings"
	"testing"
)

func TestRedactURLs(t *testing.T) {
	for in, want := range map[string]string{
		"https://example.invalid/repo.git":                                     "https://example.invalid/repo.git",
		"https://synthetic-token@example.invalid/repo.git":                     "https://example.invalid/repo.git",
		"https://user:synthetic-pass@example.invalid:8443/a/b.git":             "https://example.invalid:8443/a/b.git",
		"https://user:p@ss@example.invalid/repo.git":                           "https://example.invalid/repo.git",
		"ssh://git@example.invalid:22/repo.git":                                "ssh://example.invalid:22/repo.git",
		"git@example.invalid:org/repo.git":                                     "example.invalid:org/repo.git",
		"/srv/git/repo.git":                                                    "/srv/git/repo.git",
		"fatal: unable to access 'https://u:secret@example.invalid/r.git/': x": "fatal: unable to access 'https://example.invalid/r.git/': x",
		"git@example.invalid: Permission denied (publickey).":                  "example.invalid: Permission denied (publickey).",
		"deploy@example.invalid's password: ":                                  "example.invalid's password: ",
		"Author: Synthetic <someone@example.invalid>":                          "Author: Synthetic <someone@example.invalid>",
	} {
		if got := RedactURLs(in); got != want {
			t.Errorf("RedactURLs(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDisplayURLKeepsOnlyAnSSHUser(t *testing.T) {
	for in, want := range map[string]string{
		"git@example.invalid:org/repo.git":                         "git@example.invalid:org/repo.git",
		"ssh://git@example.invalid:22/repo.git":                    "ssh://git@example.invalid:22/repo.git",
		"ssh://git:synthetic-pass@example.invalid/repo.git":        "ssh://git@example.invalid/repo.git",
		"https://synthetic-token@example.invalid/repo.git":         "https://example.invalid/repo.git",
		"https://user:synthetic-pass@example.invalid:8443/a/b.git": "https://example.invalid:8443/a/b.git",
		"user:synthetic-pass@example.invalid:org/repo.git":         "user:example.invalid:org/repo.git",
		"/srv/git/repo.git":                                        "/srv/git/repo.git",
	} {
		got := (&GitSource{URL: in}).DisplayURL()
		if strings.Contains(got, "synthetic") {
			t.Errorf("DisplayURL(%q) shows a secret: %q", in, got)
		}
		if !strings.HasPrefix(in, "user:") && got != want {
			t.Errorf("DisplayURL(%q) = %q, want %q", in, got, want)
		}
	}
}
