package store

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

var (
	// The user and password of a URL, as in https://user:token@host/.
	urlUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/?#\s'"]*@`)
	// The user of an scp-style address (git@host:path), which ssh also repeats
	// without the path (git@host: Permission denied).
	scpUser = regexp.MustCompile(`[^\s'"/@:<>()=,]+@([A-Za-z0-9._\[\]-]+(?::|'s ))`)
	// A whole scp-style address. It has no place for a password.
	scpAddress = regexp.MustCompile(`^[^\s/@:]+@[^\s/@:]+:`)
)

// RedactURLs removes the user and password from every Git URL in s. Use it on
// anything that is shown, returned or logged; the stored URL keeps them.
func RedactURLs(s string) string {
	return scpUser.ReplaceAllString(urlUserinfo.ReplaceAllString(s, "$1"), "$1")
}

// DisplayURL is the address as the stack's own page shows it. An SSH address
// keeps its user, without which it names nothing that can be cloned; a user in
// any other URL may be a token and is removed, as is every password.
func (g *GitSource) DisplayURL() string {
	if u, err := url.Parse(g.URL); err == nil && u.Scheme == "ssh" && u.User != nil {
		u.User = url.User(u.User.Username())
		return u.String()
	}
	if !strings.Contains(g.URL, "://") && scpAddress.MatchString(g.URL) {
		return g.URL
	}
	return RedactURLs(g.URL)
}

// Redacted is a copy of the source that is safe to show.
func (g *GitSource) Redacted() *GitSource {
	if g == nil {
		return nil
	}
	c := *g
	c.URL, c.SyncError = RedactURLs(c.URL), RedactURLs(c.SyncError)
	return &c
}

// ErrRepositorySource refuses to change what a connected repository decides.
var ErrRepositorySource = errors.New("this stack's address, branch and folder come from its repository, and it is read-only")
