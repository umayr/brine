package store

import "testing"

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
