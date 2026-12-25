package git

import (
	"errors"
	"strings"
)

var (
	// ErrSignIn means the Git server refused the sign-in, or asked for one.
	ErrSignIn = errors.New("signing in to the Git server failed; check the token or key for this host in Settings → Git")
	// ErrNoBranch means the remote has no such branch.
	ErrNoBranch = errors.New("the remote has no such branch: it was deleted or renamed, or the repository is empty")
	// ErrNoGit means there is no git program to run.
	ErrNoGit = errors.New("git is not installed where Brine runs; install it, then retry")
)

// failureKind names what Git's words mean, where they mean something the owner
// can act on. Git is run in the C locale, so the words are these.
func failureKind(words string) error {
	words = strings.ToLower(words)
	for _, phrase := range []string{
		"authentication failed", "could not read username", "could not read password", "permission denied (publickey",
		"returned error: 401", "returned error: 403", "http basic: access denied", "invalid username or password",
		"marked as read only", "does not have write access",
	} {
		if strings.Contains(words, phrase) {
			return ErrSignIn
		}
	}
	if strings.Contains(words, "couldn't find remote ref") || strings.Contains(words, "not found in upstream") {
		return ErrNoBranch
	}
	return nil
}

// head keeps the start of what is written to it, up to a limit.
type head struct{ data []byte }

func (h *head) Write(p []byte) (int, error) {
	h.data = append(h.data, p[:min(len(p), 16<<10-len(h.data))]...)
	return len(p), nil
}
