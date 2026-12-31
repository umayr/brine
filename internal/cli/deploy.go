package cli

// diff and deploy, which work from the folder of a clone.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// The answer of a diff, as the API gives it.
type compared struct {
	Stack            string           `json:"stack"`
	DiffersFromSaved bool             `json:"differs_from_saved"`
	Files            []comparedFile   `json:"files"` // null: not known
	Changes          []comparedChange `json:"changes"`
	Unknown          []string         `json:"unknown"`
}

type comparedFile struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Added   *int   `json:"added"`
	Removed *int   `json:"removed"`
	Why     string `json:"why,omitempty"`
}

type comparedChange struct {
	Kind     string   `json:"kind"`
	Name     string   `json:"name"`
	Service  string   `json:"service,omitempty"`
	Verb     string   `json:"verb"`
	Restarts []string `json:"restarts,omitempty"`
}

// stays reports whether the plan leaves it as it is.
func (x comparedChange) stays() bool { return x.Verb == "none" || x.Verb == "keep" }

func diff(ctx context.Context, c *call) (int, error) {
	here := c.folderStack(ctx)
	switch {
	case here == "":
		return 0, wrongUse("diff sends the files of the folder it is run in: run it in a stack's folder, as brinectl clone makes it")
	case c.stack != here:
		return 0, wrongUse("this folder is %s, not %s: run diff in that stack's folder", here, c.stack)
	}
	files, err := c.folderFiles(ctx)
	if err != nil {
		return 0, err
	}
	var out compared
	if _, err := c.whole(ctx, http.MethodPost, c.path("/diff"), map[string]any{"files": files}, &out); err != nil {
		if said := (*answerError)(nil); errors.As(err, &said) {
			for _, line := range said.details {
				fmt.Fprintln(c.Err, safe(line))
			}
		}
		return 0, planning(err)
	}
	out.Stack = c.stack
	nothing := !slices.ContainsFunc(out.Changes, func(x comparedChange) bool { return !x.stays() })
	c.print(out, func(w io.Writer) {
		if len(out.Files) > 0 {
			fmt.Fprintln(w, "Files, against the last deploy:")
			rows := [][]string{}
			for _, f := range out.Files {
				lines := f.Why
				if f.Added != nil && f.Removed != nil {
					lines = fmt.Sprintf("+%d −%d", *f.Added, *f.Removed)
				}
				if f.Status != "changed" {
					lines = strings.TrimSpace(f.Status + " " + lines)
				}
				rows = append(rows, []string{"  " + f.Name, lines})
			}
			table(w, rows)
		} else if out.Files != nil {
			fmt.Fprintln(w, "No file differs from the last deploy.")
		}
		if nothing {
			fmt.Fprintf(w, "%s: nothing to change.\n", c.stack)
		} else {
			fmt.Fprintln(w, "What a deploy changes:")
			for _, x := range out.Changes {
				if x.stays() {
					continue
				}
				text := "  " + x.Verb + " " + x.Kind + " " + x.Name
				if x.Verb == "unknown" {
					text = "  " + x.Kind + " " + x.Name + ": not known"
				}
				if len(x.Restarts) > 0 {
					text += ", restarts " + strings.Join(x.Restarts, ", ")
				}
				fmt.Fprintln(w, safe(text))
			}
		}
		if len(out.Unknown) > 0 {
			fmt.Fprintln(w, "Not known:")
			for _, line := range out.Unknown {
				fmt.Fprintln(w, safe("  "+line))
			}
		}
	})
	if nothing {
		return exitNothing, nil
	}
	return exitDone, nil
}

// maxSent is more than a stack may keep, so that a folder with something large
// in it is not read whole.
const maxSent = 8 << 20

// folderFiles are the files of the clone as they are there, committed or not,
// and none that Git ignores. What a push would not take is not sent either.
func (c *call) folderFiles(ctx context.Context) (map[string][]byte, error) {
	top, err := c.top(ctx)
	if err != nil {
		return nil, err
	}
	list, err := c.git(ctx, top, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return nil, &failure{exitFailed, err.Error()}
	}
	files, size := map[string][]byte{}, 0
	for name := range strings.SplitSeq(list, "\x00") {
		if name == "" || !realParents(top, name) {
			continue
		}
		refused := func(why string) error {
			return &failure{exitRefused, name + " " + why + ". Nothing was sent"}
		}
		path := filepath.Join(top, filepath.FromSlash(name))
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue // deleted, and not yet committed
		case err != nil:
			return nil, &failure{exitFailed, err.Error()}
		case !utf8.ValidString(name):
			return nil, refused("has a name that is not UTF-8")
		case info.Mode()&fs.ModeSymlink != 0:
			return nil, refused("is a link, and a stack keeps only plain files")
		case info.IsDir():
			return nil, refused("is a repository of its own, and a stack keeps only plain files")
		case !info.Mode().IsRegular():
			return nil, refused("is not a plain file")
		case info.Mode()&0o100 != 0:
			return nil, refused("is executable, which Brine does not keep (chmod -x takes that away)")
		case info.Size() > int64(maxSent-size):
			return nil, &failure{exitRefused, "the files of this folder are larger than a stack keeps. Nothing was sent"}
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, &failure{exitFailed, err.Error()}
		}
		files[name], size = data, size+len(data)
	}
	return files, nil
}

// realParents reports whether every folder of name is one, and no link that
// could lead out of the clone. Git takes a file behind a link to be gone.
func realParents(top, name string) bool {
	parts := strings.Split(strings.TrimSuffix(name, "/"), "/")
	for i := 1; i < len(parts); i++ {
		if info, err := os.Lstat(filepath.Join(top, filepath.Join(parts[:i]...))); err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

func (c *call) top(ctx context.Context) (string, error) {
	out, err := c.git(ctx, c.workDir(), "rev-parse", "--show-toplevel")
	if err != nil {
		return "", &failure{exitFailed, err.Error()}
	}
	return strings.TrimSuffix(out, "\n"), nil
}

const (
	savedNotDeployed = "The files are saved in Brine and nothing was deployed"
	nothingDone      = "Nothing was done"
)

func deploy(ctx context.Context, c *call) (int, error) {
	// Before anything is committed or pushed.
	if !c.yes && (!c.Terminal || c.json) {
		return 0, &failure{exitRefused, "deploy asks before it applies, and cannot ask here; add --yes. " + nothingDone}
	}
	here := c.folderStack(ctx)
	pushed := false
	switch {
	case c.stack == "":
		return 0, wrongUse("name the stack as host/name, or run deploy in a stack's folder")
	case here == c.stack:
		var err error
		if pushed, err = c.push(ctx); err != nil {
			return 0, err
		}
	case c.message != "":
		return 0, wrongUse("-m commits the files of a stack's folder, and this is not the folder of %s. "+nothingDone, c.stack)
	}

	// From here on a failure leaves what was pushed saved.
	after := func(err error) error {
		var f *failure
		if !pushed || !errors.As(err, &f) {
			return err
		}
		return &failure{f.code, strings.TrimSuffix(f.text, ".") + ". " + savedNotDeployed}
	}
	var read readPlan
	if _, err := c.whole(ctx, http.MethodPost, c.path("/plan"), nil, &read); err != nil {
		err = planning(err)
		var f *failure
		if !errors.As(err, &f) {
			f = &failure{exitFailed, err.Error()}
		}
		return 0, after(f)
	}
	if read.UpToDate {
		if c.json {
			c.ended(change{Outcome: "up_to_date"})
		} else {
			fmt.Fprintf(c.Out, "%s: nothing to change.\n", safe(c.stack))
		}
		return exitDone, nil
	}
	if !requestID.MatchString(read.RequestID) {
		return 0, after(&failure{exitFailed, c.host + " gave no plan to apply"})
	}
	if !c.json {
		read.of(c.stack).write(c.Out)
		if read.Rollback {
			fmt.Fprintln(c.Out, "If it fails, the previous containers are put back.")
		} else {
			fmt.Fprintln(c.Out, "If it fails, the previous containers are not put back.")
		}
	}
	if !c.yes {
		fmt.Fprint(c.Err, "Deploy? [y/N] ")
		answer, err := c.line(ctx)
		if err != nil || !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "yes") {
			why := "Nothing was deployed"
			if pushed {
				why = savedNotDeployed
			}
			return 0, &failure{exitRefused, "not confirmed. " + why}
		}
	}
	c.wait = true
	return c.send(ctx, read.RequestID)
}

// push commits what is not, where a message is given, and pushes what Brine does
// not have. It reports whether it pushed.
func (c *call) push(ctx context.Context) (bool, error) {
	top, err := c.top(ctx)
	if err != nil {
		return false, err
	}
	failed := func(err error) (bool, error) { return false, &failure{exitFailed, err.Error()} }
	refused := func(why string) (bool, error) { return false, &failure{exitRefused, why + ". " + nothingDone} }
	state, err := c.stateOf(ctx, top)
	switch {
	case err != nil:
		return failed(err)
	case state.branch != "main":
		return refused("this folder is " + state.on() + ", and deploy pushes main only")
	case state.changed && c.message == "":
		return refused(`there are uncommitted changes: commit them, or give -m "message"`)
	}
	// Where origin pushes may be set apart from where it fetches.
	to, err := c.git(ctx, top, "remote", "get-url", "--push", "--all", "origin")
	if err != nil {
		return failed(err)
	}
	if stackOfRemote(c.base, strings.TrimSpace(to)) != c.stack {
		return refused("origin of this folder pushes to another address than this stack's")
	}
	if state.changed {
		if err := c.commit(ctx, top); err != nil {
			return false, err
		}
		if state, err = c.stateOf(ctx, top); err != nil {
			return failed(err)
		}
	}
	if state.ahead == 0 {
		return false, nil
	}
	args := append(c.withHelper(filepath.Dir(filepath.Dir(top))), "push", "--porcelain", "--no-follow-tags", "origin", "HEAD:refs/heads/main")
	if _, err := c.git(ctx, top, args...); err != nil {
		return false, c.notPushed(ctx, err)
	}
	if !c.json {
		fmt.Fprintf(c.Out, "Pushed %s: the files of %s are saved in Brine.\n", commits(state.ahead), safe(c.stack))
	}
	return true, nil
}

// commit commits all that is there, as the user's Git is set up to.
func (c *call) commit(ctx context.Context, top string) error {
	const stopped = ". Nothing was pushed or deployed"
	if unmerged, err := c.git(ctx, top, "ls-files", "--unmerged"); err != nil || unmerged != "" {
		return &failure{exitRefused, "there are conflicts that are not resolved" + stopped}
	}
	if _, err := c.git(ctx, top, "add", "--all"); err != nil {
		return &failure{exitFailed, err.Error() + stopped}
	}
	cmd := c.gitCommand(ctx, top, "commit", "--quiet", "--message", c.message)
	// What a hook or the signing asks is for the person, as with git commit.
	if f, ok := c.In.(*os.File); ok {
		cmd.Stdin = f
	}
	cmd.Stdout, cmd.Stderr = c.Err, c.Err
	if err := cmd.Run(); err != nil {
		return &failure{exitFailed, "the commit failed" + stopped}
	}
	return nil
}

// notPushed is why a push did not work. Brine answers a push once it has saved
// it or not, so only an answer says which.
func (c *call) notPushed(ctx context.Context, err error) error {
	var said *gitError
	if !errors.As(err, &said) {
		return &failure{exitFailed, err.Error()}
	}
	for line := range strings.Lines(said.out) {
		parts := strings.Split(strings.TrimSpace(line), "\t")
		if len(parts) != 3 || parts[0] != "!" {
			continue
		}
		kind, why, _ := strings.Cut(parts[2], " (")
		why = strings.TrimSuffix(why, ")")
		if kind == "[remote rejected]" {
			// What Brine says of it, with the file and line of a recipe's error.
			for _, line := range said.remote() {
				fmt.Fprintln(c.Err, safe(line))
			}
			return &failure{exitRefused, "Brine did not take the push: " + why + ". Nothing was deployed"}
		}
		return &failure{exitRefused, "the push was refused: Brine has a newer version of the files (" + why + "). Run git pull --rebase here, then deploy again. Nothing was deployed"}
	}
	switch {
	case said.has("returned error: 4", "Authentication failed", "could not read Username", "' not found"):
		if c.gitOff(ctx) {
			return c.gitIsOff()
		}
		why := strings.Join(said.remote(), " ")
		if why == "" {
			why = "it did not take the token"
		}
		return &failure{exitRefused, "Brine did not take the push: " + why + " Nothing was deployed"}
	// Git says so of the first request of a push, which carries no files.
	case said.has("unable to access"):
		return &failure{exitFailed, err.Error() + ". Nothing was sent"}
	}
	return &failure{exitUnknown, fmt.Sprintf("%s. Whether the push was saved is unknown; nothing was deployed. Look with: git fetch && git status", strings.TrimSuffix(err.Error(), "."))}
}
