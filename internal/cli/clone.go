package cli

// clone keeps a folder of clones, one for each workspace stack, as
// <host>/<stack>. It only ever adds a clone or moves one forward: whatever a
// person may have made is left as it is, and no folder is removed or renamed.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// clonesAtOnce is how many stacks are cloned or fetched at a time. Brine takes
// eight for everyone.
const clonesAtOnce = 4

// How clone left a stack.
const (
	stackCloned   = "cloned"
	stackUpdated  = "updated"
	stackCurrent  = "up_to_date"
	stackAlone    = "left_alone"
	stackLeftOut  = "left_out"
	stackGone     = "gone"
	stackFailed   = "failure"
	stackNotTaken = "this token may not read its files"
)

type cloned struct {
	Stack   string `json:"stack"`
	Outcome string `json:"outcome"`
	Detail  string `json:"detail,omitempty"`
	// behind says that something of Brine did not arrive.
	behind bool
}

func (c cloned) words() string {
	word := map[string]string{stackCloned: "cloned", stackUpdated: "updated", stackCurrent: "up to date",
		stackAlone: "left alone", stackLeftOut: "left out", stackGone: "gone", stackFailed: "failed"}[c.Outcome]
	if c.Detail != "" {
		word += ": " + c.Detail
	}
	return word
}

func clone(ctx context.Context, c *call) (int, error) {
	folder := c.workDir()
	if len(c.args) == 1 {
		if folder = c.args[0]; !filepath.IsAbs(folder) {
			folder = filepath.Join(c.workDir(), folder)
		}
	}
	folder, err := filepath.Abs(folder)
	if err != nil {
		return 0, err
	}
	// The clones that are there before anything is cloned.
	had := c.clonesIn(ctx, folder)
	if len(c.args) == 0 && len(had) == 0 {
		return 0, wrongUse("name the folder to clone into: this one was not made by brinectl clone from %s", c.host)
	}
	stacks, err := c.listStacks(ctx)
	if err != nil {
		return 0, err
	}
	if c.gitOff(ctx) {
		return 0, c.gitIsOff()
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return 0, &failure{exitFailed, "the folder cannot be made: " + err.Error()}
	}

	var out []cloned
	var take []string
	// Two names that differ in their case only may be one folder.
	seen := map[string]bool{}
	listed, unread := map[string]bool{}, map[string]bool{}
	for _, s := range stacks {
		ref := s.ref()
		listed[ref] = true
		switch {
		case s.Unreadable:
			unread[s.Name] = true
			out = append(out, cloned{Stack: ref, Outcome: stackLeftOut, Detail: "Brine cannot read it"})
		case s.Source == "git":
			out = append(out, cloned{Stack: ref, Outcome: stackLeftOut, Detail: "its files come from a Git repository; clone that one"})
		case !isStack(ref) || strings.HasPrefix(ref, "."):
			out = append(out, cloned{Stack: ref, Outcome: stackFailed, Detail: "its name cannot be a folder here", behind: true})
		case seen[strings.ToLower(ref)]:
			out = append(out, cloned{Stack: ref, Outcome: stackFailed, Detail: "its folder is another stack's, but for the case of the letters", behind: true})
		default:
			seen[strings.ToLower(ref)] = true
			take = append(take, ref)
		}
	}

	results := make([]cloned, len(take))
	var wait sync.WaitGroup
	places := make(chan struct{}, clonesAtOnce)
	for i, ref := range take {
		places <- struct{}{}
		wait.Go(func() {
			defer func() { <-places }()
			results[i] = c.bring(ctx, folder, ref)
		})
	}
	wait.Wait()
	out = append(out, results...)

	for _, dir := range slices.Sorted(maps.Keys(had)) {
		ref := had[dir]
		if _, name, _ := strings.Cut(ref, "/"); !listed[ref] && !unread[name] {
			why := "deleted, moved or renamed in Brine, or no longer this token's; its folder stays"
			if dir != filepath.Join(folder, filepath.FromSlash(ref)) {
				why += " (" + dir + ")"
			}
			out = append(out, cloned{Stack: ref, Outcome: stackGone, Detail: why})
		}
	}
	slices.SortStableFunc(out, func(a, b cloned) int { return strings.Compare(a.Stack, b.Stack) })

	code, taken, refused := exitDone, 0, 0
	for _, s := range out {
		if s.behind {
			code = exitFailed
		}
		switch {
		case s.Outcome == stackLeftOut && s.Detail == stackNotTaken:
			refused++
		case s.Outcome != stackLeftOut && s.Outcome != stackGone:
			taken++
		}
	}
	if code == exitDone && taken == 0 && refused > 0 {
		code = exitRefused
	}
	if ctx.Err() != nil {
		code = exitFailed
	}
	doc := struct {
		Folder string   `json:"folder"`
		Stacks []cloned `json:"stacks"`
	}{folder, out}
	if doc.Stacks == nil {
		doc.Stacks = []cloned{}
	}
	c.print(doc, func(w io.Writer) {
		rows := [][]string{{"STACK", "RESULT"}}
		for _, s := range out {
			rows = append(rows, []string{s.Stack, s.words()})
		}
		if len(out) == 0 {
			fmt.Fprintln(w, "There are no stacks that this token reads.")
		} else {
			table(w, rows)
		}
		fmt.Fprintln(w, "Folder:", safe(folder))
	})
	return code, nil
}

// clonesIn are the folders two down that are clones of a stack of this Brine,
// each with that stack.
func (c *call) clonesIn(ctx context.Context, folder string) map[string]string {
	out := map[string]string{}
	dirs := func(path string) (names []string) {
		entries, _ := os.ReadDir(path)
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				names = append(names, e.Name())
			}
		}
		return names
	}
	for _, host := range dirs(folder) {
		for _, name := range dirs(filepath.Join(folder, host)) {
			dir := filepath.Join(folder, host, name)
			if stack := c.cloneOf(ctx, dir); stack != "" {
				out[dir] = stack
			}
		}
	}
	return out
}

// cloneOf is the stack that dir itself is a clone of, or "". A folder inside
// another repository is none.
func (c *call) cloneOf(ctx context.Context, dir string) string {
	if info, err := os.Lstat(filepath.Join(dir, ".git")); err != nil || !info.IsDir() {
		return ""
	}
	out, err := c.git(ctx, dir, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	return stackOfRemote(c.base, strings.TrimSpace(out))
}

// bring clones one stack, or moves its clone forward.
func (c *call) bring(ctx context.Context, folder, ref string) cloned {
	out := cloned{Stack: ref}
	failed := func(why string) cloned {
		out.Outcome, out.Detail, out.behind = stackFailed, why, true
		return out
	}
	// Brine's answer to a fetch or a clone that it does not allow is not a
	// failure: the token reads the stack and not its files.
	asked := func(err error) cloned {
		var said *gitError
		if errors.As(err, &said) && said.has("returned error: 403") {
			out.Outcome, out.Detail = stackLeftOut, stackNotTaken
			return out
		}
		return failed(err.Error())
	}
	host, name, _ := strings.Cut(ref, "/")
	hostDir := filepath.Join(folder, host)
	dir := filepath.Join(hostDir, name)
	// A link could lead anywhere, so none is gone through.
	if info, err := os.Lstat(hostDir); err == nil && !info.IsDir() {
		return failed("in the way: " + hostDir + " is not a folder")
	}
	info, err := os.Lstat(dir)
	empty := false
	if err == nil && info.IsDir() {
		entries, err := os.ReadDir(dir)
		empty = err == nil && len(entries) == 0
	}
	if errors.Is(err, fs.ErrNotExist) || empty {
		if err := os.MkdirAll(hostDir, 0o755); err != nil {
			return failed(err.Error())
		}
		args := []string{"clone", "--quiet"}
		// The helper is the clone's own setting from its start on.
		args = append(args, "--config", c.helperKey()+"=", "--config", c.helperKey()+"="+c.helper(folder))
		if _, err := c.git(ctx, hostDir, append(args, "--", c.address(ref), name)...); err != nil {
			return asked(err)
		}
		if err := excludeFinder(dir); err != nil {
			return failed(err.Error())
		}
		out.Outcome = stackCloned
		return out
	}
	switch {
	case err != nil:
		return failed(err.Error())
	case !info.IsDir():
		return failed("in the way: " + dir + " is not a folder")
	case c.cloneOf(ctx, dir) != ref:
		return failed("in the way: " + dir + " is not a clone of this stack")
	}
	if err := c.setHelper(ctx, dir, folder); err != nil {
		return failed(err.Error())
	}
	if _, err := c.git(ctx, dir, "fetch", "--quiet", "origin"); err != nil {
		return asked(err)
	}
	state, err := c.stateOf(ctx, dir)
	if err != nil {
		return failed(err.Error())
	}
	alone := func(behind bool, why string) cloned {
		out.Outcome, out.Detail, out.behind = stackAlone, why, behind
		return out
	}
	switch {
	case state.branch != "main":
		return alone(true, "it is "+state.on()+", not on main")
	case state.ahead > 0 && state.behind > 0:
		return alone(true, "its history and Brine's went apart ("+commits(state.ahead)+" here, "+commits(state.behind)+" there)")
	case state.ahead > 0 && state.changed:
		return alone(false, commits(state.ahead)+" not pushed, and uncommitted changes")
	case state.ahead > 0:
		return alone(false, commits(state.ahead)+" not pushed")
	case state.changed && state.behind > 0:
		return alone(true, "uncommitted changes, so what is new in Brine was not brought in")
	case state.changed:
		return alone(false, "uncommitted changes")
	case state.behind == 0:
		out.Outcome = stackCurrent
		return out
	}
	if _, err := c.git(ctx, dir, "merge", "--quiet", "--ff-only", "--no-overwrite-ignore", "refs/remotes/origin/main"); err != nil {
		return alone(true, "what is new could not be brought in: "+err.Error())
	}
	out.Outcome = stackUpdated
	return out
}

// excludeFinder has the new clone ignore what macOS leaves in every folder that
// is looked at, which Brine takes from no push.
func excludeFinder(clone string) error {
	info := filepath.Join(clone, ".git", "info")
	if err := os.MkdirAll(info, 0o755); err != nil { // a template of the user's may leave it out
		return err
	}
	f, err := os.OpenFile(filepath.Join(info, "exclude"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString("\n.DS_Store\n")
	return errors.Join(err, f.Close())
}

// cloneState is how a clone stands against what it last fetched of Brine.
type cloneState struct {
	branch        string // "" where it is on none
	changed       bool   // there is something that is not committed
	ahead, behind int
}

func (s cloneState) on() string {
	if s.branch == "" {
		return "on no branch"
	}
	return "on the branch " + s.branch
}

func (c *call) stateOf(ctx context.Context, dir string) (s cloneState, err error) {
	// It fails on no branch.
	branch, err := c.git(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err == nil {
		s.branch = strings.TrimSpace(branch)
	}
	status, err := c.git(ctx, dir, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return s, err
	}
	s.changed = status != ""
	counts, err := c.git(ctx, dir, "rev-list", "--left-right", "--count", "HEAD...refs/remotes/origin/main")
	if err != nil {
		return s, err
	}
	ahead, behind, _ := strings.Cut(strings.TrimSpace(counts), "\t")
	if s.ahead, err = strconv.Atoi(ahead); err != nil {
		return s, err
	}
	s.behind, err = strconv.Atoi(behind)
	return s, err
}

func commits(n int) string {
	if n == 1 {
		return "1 commit"
	}
	return strconv.Itoa(n) + " commits"
}
