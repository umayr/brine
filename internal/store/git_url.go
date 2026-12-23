package store

import "regexp"

var (
	// The user and password of a URL, as in https://user:token@host/.
	urlUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/?#\s'"]*@`)
	// The user of an scp-style address (git@host:path), which ssh also repeats
	// without the path (git@host: Permission denied).
	scpUser = regexp.MustCompile(`[^\s'"/@:<>()=,]+@([A-Za-z0-9._\[\]-]+(?::|'s ))`)
)

// RedactURLs removes the user and password from every Git URL in s. Use it on
// anything that is shown, returned or logged; the stored URL keeps them.
func RedactURLs(s string) string {
	return scpUser.ReplaceAllString(urlUserinfo.ReplaceAllString(s, "$1"), "$1")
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
