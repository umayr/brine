package cli

import (
	"cmp"
	"context"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

// folderStack is the stack whose clone from this Brine the folder is in, or "".
// Only the origin's address says so, never a folder's name.
func (c *call) folderStack(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", cmp.Or(c.Dir, "."), "remote", "get-url", "origin").Output()
	if err != nil {
		return ""
	}
	return stackOfRemote(c.base, strings.TrimSpace(string(out)))
}

// stackOfRemote is the stack that remote is Brine's address of, when the Brine
// at base is the one: base/git/<host>/<stack>.git.
func stackOfRemote(base, remote string) string {
	at, err := url.Parse(base)
	if err != nil {
		return ""
	}
	u, err := url.Parse(remote)
	if err != nil || u.Scheme != at.Scheme || !strings.EqualFold(u.Hostname(), at.Hostname()) || port(u) != port(at) || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	rest, ok := strings.CutPrefix(u.EscapedPath(), "/git/")
	if !ok {
		return ""
	}
	rest, ok = strings.CutSuffix(strings.TrimSuffix(rest, "/"), ".git")
	if !ok || !isStack(rest) {
		return ""
	}
	return rest
}

func port(u *url.URL) string {
	return cmp.Or(u.Port(), map[string]string{"http": "80", "https": "443"}[u.Scheme])
}
