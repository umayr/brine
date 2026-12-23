package git

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/umayr/brine/internal/gitcred"
)

type authContextKey struct{}

// gitAuth is what one network command needs to use a saved credential. It holds
// paths of private files and never a secret.
type gitAuth struct {
	args, env []string
}

// authorize returns a context whose Git commands can use the credential saved
// for remote's host, and a cleanup that removes the files made for it. Without
// one the context is unchanged.
//
// The secret reaches Git only through files in a private temporary folder: a
// credential helper for that one HTTPS host, or ssh's identity file.
func (r *Runner) authorize(ctx context.Context, remote string) (context.Context, func(), error) {
	none := func() {}
	if r.Credentials == nil {
		return ctx, none, nil
	}
	entry, err := r.Credentials.Find(remote)
	if err != nil || entry == nil {
		return ctx, none, err
	}
	dir, err := os.MkdirTemp("", "brine-git-*")
	if err != nil {
		return ctx, none, errors.New("the Git credential cannot be prepared")
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	auth, err := prepare(dir, entry)
	if err != nil {
		cleanup()
		return ctx, none, errors.New("the Git credential cannot be prepared")
	}
	return context.WithValue(ctx, authContextKey{}, auth), cleanup, nil
}

// quote makes a path one word for the shell that runs a helper or ssh.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func prepare(dir string, e *gitcred.Entry) (gitAuth, error) {
	write := func(name, content string) (string, error) {
		path := filepath.Join(dir, name)
		return path, os.WriteFile(path, []byte(content), 0o600)
	}
	if e.Kind == gitcred.HTTPS {
		path, err := write("credential", "username="+e.Username+"\npassword="+e.Token+"\n")
		// The empty helper drops every configured one, which could otherwise
		// store the token. Ours is scoped to the host, so Git does not ask it
		// for another, such as one a redirect leads to.
		return gitAuth{args: []string{
			"-c", "credential.helper=",
			"-c", "credential.https://" + e.Host + ".helper=!f() { test \"$1\" = get && cat " + quote(path) + "; }; f",
		}}, err
	}
	key, err := write("key", e.Key)
	if err != nil {
		return gitAuth{}, err
	}
	name, port, err := net.SplitHostPort(e.Host)
	if err != nil {
		name, port = strings.Trim(e.Host, "[]"), "22"
	}
	if port != "22" {
		name = "[" + name + "]:" + port
	}
	var known strings.Builder
	for _, line := range e.HostKeys {
		known.WriteString(name + " " + line + "\n")
	}
	hosts, err := write("known_hosts", known.String())
	// ssh reads only what is named here: the user's configuration, agent and
	// known hosts play no part, and an unknown or changed host key is refused.
	command := "ssh -F /dev/null -i " + quote(key) + " -o UserKnownHostsFile=" + quote(hosts) +
		" -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes -o IdentitiesOnly=yes -o IdentityAgent=none" +
		" -o BatchMode=yes -o ForwardAgent=no -o UpdateHostKeys=no"
	return gitAuth{env: []string{"GIT_SSH_COMMAND=" + command, "GIT_SSH_VARIANT=ssh"}}, err
}
