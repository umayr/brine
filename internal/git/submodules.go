package git

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/gitcred"
)

// Submodules are fetched and checked out by Brine itself. `git submodule` is
// never run: .gitmodules is untrusted text, and Brine reads its paths and
// addresses, not its names or settings.
//
// A checkout keeps them in .git/brine-modules: one bare store for each commit,
// one index for each path, and state.json, which says what is checked out where.
// A stack's copy of a repository's folder uses the stores of the repository's
// checkout.

// The bounds of one fetch of a checkout's submodules, together.
const (
	maxModules      = 50
	maxModuleDepth  = 3
	maxModuleFiles  = 20000
	maxGitmodules   = 64 << 10
	maxListing      = 32 << 20
	maxModuleWait   = time.Hour
	moduleSizeCheck = 200 * time.Millisecond
	emptyTree       = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
)

// These two are variables for the tests.
var (
	maxModuleBytes int64 = 256 << 20
	maxModuleTime        = 3 * time.Minute
)

// Submodule is one submodule of a checkout, at the commit the checkout names.
type Submodule struct {
	Path   string `json:"path"`
	Commit string `json:"commit"`
	// Error is why its files are not there.
	Error string `json:"error,omitempty"`
	// Since is when it first failed at this commit, and Tried when it last did.
	Since time.Time `json:"since,omitzero"`
	Tried time.Time `json:"tried,omitzero"`
}

// Short is the commit as pages show it.
func (m Submodule) Short() string { return m.Commit[:min(len(m.Commit), 7)] }

// SubmoduleError says which submodule could not be fetched, and why.
type SubmoduleError struct{ Path, Why string }

func (e *SubmoduleError) Error() string { return "submodule " + e.Path + ": " + e.Why }

type modulesKey struct{}

// modulesOption is what WithSubmodules and WithEachSubmodule ask for.
type modulesOption struct {
	folder      string
	each, again bool
}

// WithSubmodules has a clone, a pull and UseRemote fetch the submodules in
// folder too. If one cannot be fetched, the checkout stays as it is and the
// error is a SubmoduleError. Without it a checkout has no submodules.
func WithSubmodules(ctx context.Context, folder string) context.Context {
	return context.WithValue(ctx, modulesKey{}, &modulesOption{folder: cleanFolder(folder)})
}

// WithEachSubmodule is WithSubmodules for a checkout that several stacks are
// copied from: it moves on, and one that cannot be fetched is noted for the
// copies that need it. again asks for one that failed now, not after its wait.
func WithEachSubmodule(ctx context.Context, again bool) context.Context {
	return context.WithValue(ctx, modulesKey{}, &modulesOption{each: true, again: again})
}

func cleanFolder(folder string) string {
	if folder = path.Clean(filepath.ToSlash(folder)); folder == "." {
		return ""
	}
	return folder
}

func inFolder(folder, name string) bool {
	return folder == "" || strings.HasPrefix(name, folder+"/")
}

func modulesDir(repoDir string) string { return filepath.Join(repoDir, ".git", "brine-modules") }

func moduleStore(dir, commit string) string { return filepath.Join(dir, commit+".git") }

func moduleIndex(repoDir, name string) string {
	sum := sha256.Sum256([]byte(name))
	return filepath.Join(modulesDir(repoDir), hex.EncodeToString(sum[:16])+".index")
}

// Submodules lists the submodules in folder of the checkout, the outer before
// those inside it.
func (r *Runner) Submodules(repoDir, folder string) ([]Submodule, error) {
	data, err := os.ReadFile(filepath.Join(modulesDir(repoDir), "state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var all []Submodule
	if err == nil {
		err = json.Unmarshal(data, &all)
	}
	if err != nil {
		return nil, errors.New("which submodules the checkout has cannot be read")
	}
	folder = cleanFolder(folder)
	return slices.DeleteFunc(all, func(m Submodule) bool { return !inFolder(folder, m.Path) }), nil
}

func saveModules(repoDir string, modules []Submodule) error {
	dir := modulesDir(repoDir)
	at := filepath.Join(dir, "state.json")
	if len(modules) == 0 && missing(at) {
		return nil
	}
	data, err := json.Marshal(modules)
	if err == nil {
		err = os.MkdirAll(dir, 0o700)
	}
	if err == nil {
		err = os.WriteFile(at+".tmp", data, 0o600)
	}
	if err == nil {
		err = os.Rename(at+".tmp", at)
	}
	if err != nil {
		return errors.New("which submodules the checkout has could not be saved")
	}
	return nil
}

// moduleEnv has Git read no configuration but that of Brine's own store: no
// filter, helper, rewritten address or header of the user's applies, and no
// login but the one Brine saved for the host.
func moduleEnv(more ...string) []string {
	return append([]string{"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_COUNT=0", "GIT_CONFIG_PARAMETERS=",
		"HOME=" + os.DevNull, "XDG_CONFIG_HOME=" + os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "GIT_ALLOW_PROTOCOL=https:ssh"}, more...)
}

func withModuleEnv(ctx context.Context, more ...string) context.Context {
	// A reviewed pull names the checkout's own .git, before these.
	ctx = context.WithValue(ctx, reviewedSourceContextKey{}, "")
	return context.WithValue(ctx, envContextKey{}, moduleEnv(more...))
}

var (
	errModuleFiles = errors.New("the submodules have too many files")
	errModuleSize  = errors.New("the submodules are too large")
)

// capped refuses more than left bytes, which ends the command that writes them.
type capped struct {
	data bytes.Buffer
	left int
}

func (c *capped) Write(p []byte) (int, error) {
	if c.left -= len(p); c.left < 0 {
		return 0, errModuleFiles
	}
	return c.data.Write(p)
}

type moduleLink struct{ path, commit, address string }

// links are the submodules that revision of the store or .git at gitDir names,
// with the addresses its .gitmodules gives them. files and size count what else
// it holds. A tree can name itself many times over, so its listing is bounded.
func (r *Runner) links(ctx context.Context, gitDir, revision string) (found []moduleLink, files int, size int64, err error) {
	ctx = withModuleEnv(ctx, "GIT_DIR="+gitDir)
	cmd := r.command(ctx, "ls-tree", "-r", "-z", "--long", revision)
	out := &capped{left: maxListing}
	var words head
	cmd.Stdout, cmd.Stderr = out, &words
	if err := runCmd(ctx, cmd); err != nil {
		if out.left < 0 {
			return nil, 0, 0, errModuleFiles
		}
		return nil, 0, 0, commandFailure("ls-tree", strings.TrimSpace(string(words.data)))
	}
	text := ""
	for _, entry := range split(out.data.String()) {
		// "<mode> <type> <object> <size>\t<path>"
		meta, name, _ := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if len(fields) != 4 {
			continue
		}
		if fields[0] == "160000" {
			found = append(found, moduleLink{path: name, commit: fields[2]})
			continue
		}
		n, _ := strconv.ParseInt(fields[3], 10, 64)
		files, size = files+1, size+n
		// A link could lead to any file.
		if name == ".gitmodules" && strings.HasPrefix(fields[0], "100") {
			if text = fields[2]; n > maxGitmodules {
				return nil, 0, 0, errors.New(".gitmodules is too large")
			}
		}
	}
	if len(found) == 0 || text == "" {
		return found, files, size, nil
	}
	list, err := r.output(ctx, "", "config", "--blob", text, "--no-includes", "--null", "--list")
	if err != nil {
		return nil, 0, 0, errors.New(".gitmodules cannot be read")
	}
	// "submodule.<name>.<key>\n<value>"
	paths, addresses := map[string]string{}, map[string]string{}
	for _, entry := range split(list) {
		key, value, _ := strings.Cut(entry, "\n")
		at := strings.LastIndex(key, ".")
		switch key[at+1:] {
		case "path":
			paths[value] = key[:at]
		case "url":
			addresses[key[:at]] = value
		}
	}
	for i, l := range found {
		found[i].address = addresses[paths[l.path]]
	}
	return found, files, size, nil
}

// checkModulePath refuses a path that is not plainly inside the checkout, or
// that some file system would take for .git.
func checkModulePath(name string) error {
	bad := errors.New("its path is not a plain path in the repository")
	if !fs.ValidPath(name) || name == "." || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "\\:") ||
		strings.ContainsFunc(name, func(c rune) bool {
			return c < ' ' || c == 0x7f || c == 0xfffd || c >= 0x200b && c <= 0x206f || c == 0xfeff
		}) {
		return bad
	}
	for _, part := range strings.Split(strings.ToLower(name), "/") {
		if part = strings.TrimRight(part, " ."); part == "" || part == ".git" || strings.HasPrefix(part, "git~") {
			return bad
		}
	}
	return nil
}

const (
	addressHost = `(?:[A-Za-z0-9][A-Za-z0-9.-]*|\[[0-9A-Fa-f:]+\])`
	addressUser = `(?:[A-Za-z0-9_][A-Za-z0-9_.-]*@)?`
	// Neither a space, nor what ends a path or begins another part of a URL.
	addressPath = `[^\x00-\x20\x7f\\?#]+`
)

var (
	httpsAddress = regexp.MustCompile(`^https://` + addressHost + `(?::[0-9]{1,5})?/` + addressPath + `$`)
	sshAddress   = regexp.MustCompile(`^ssh://` + addressUser + addressHost + `(?::[0-9]{1,5})?/` + addressPath + `$`)
	scpLike      = regexp.MustCompile(`^` + addressUser + addressHost + `:[^\x00-\x20\x7f\\?#:-][^\x00-\x20\x7f\\?#]*$`)
	escaped      = regexp.MustCompile(`(?i)%([01][0-9a-f]|7f)`)
)

// moduleAddress is the address of a submodule: as written, or relative to base,
// the address of the repository that names it. Only https and ssh addresses in
// their plain form come out of it.
func moduleAddress(written, base string) (string, error) {
	address := written
	if strings.HasPrefix(written, "./") || strings.HasPrefix(written, "../") {
		head, dir := base, ""
		if _, rest, ok := strings.Cut(base, "://"); ok {
			host, _, _ := strings.Cut(rest, "/")
			head = base[:len(base)-len(rest)+len(host)] + "/"
			dir = strings.TrimPrefix(rest[len(host):], "/")
		} else if kind, _ := gitcred.Remote(base); kind != "" {
			host, rest, _ := strings.Cut(base, ":")
			head, dir = host+":", rest
			if strings.HasPrefix(dir, "/") {
				head, dir = head+"/", dir[1:]
			}
		} else {
			return "", errors.New("its address is relative, and the repository is not at an https or ssh address")
		}
		to := path.Join(strings.Trim(dir, "/"), written)
		if to == "." || to == ".." || strings.HasPrefix(to, "../") {
			return "", errors.New("its relative address leaves the host")
		}
		address = head + to
	}
	if address == "" {
		return "", errors.New(".gitmodules gives it no address")
	}
	if gitcred.CheckURL(address) != nil {
		return "", errors.New("its address in .gitmodules holds a user, password or token")
	}
	plain := httpsAddress.MatchString(address) || sshAddress.MatchString(address) || !strings.Contains(address, "://") && scpLike.MatchString(address)
	if !plain || escaped.MatchString(address) {
		return "", errors.New("its address is not a plain https or ssh address")
	}
	return address, nil
}

// moduleFetch is one fetch of all of a checkout's submodules.
type moduleFetch struct {
	*Runner
	*modulesOption
	dir     string // of the stores
	own     string // the repository's own host
	hosts   []string
	earlier []Submodule
	found   []Submodule
	count   int
	bytes   int64 // left to fetch
	files   int   // left to check out
	size    int64 // left to check out
}

// modulesAt fetches the submodules that revision of the checkout at repoDir
// names, as ctx asks for them. remote is where the checkout comes from. Nothing
// is checked out.
func (r *Runner) modulesAt(ctx context.Context, repoDir, revision, remote string) ([]Submodule, error) {
	option, _ := ctx.Value(modulesKey{}).(*modulesOption)
	if option == nil {
		return nil, nil
	}
	repoDir, err := filepath.Abs(repoDir)
	if err != nil {
		return nil, err
	}
	links, _, _, err := r.links(ctx, filepath.Join(repoDir, ".git"), revision)
	if err != nil {
		return nil, fmt.Errorf("the submodules cannot be listed: %w", err)
	}
	links = slices.DeleteFunc(links, func(l moduleLink) bool { return !inFolder(option.folder, l.path) })
	if len(links) == 0 {
		return nil, nil
	}
	settings, err := r.Settings.Read()
	if err != nil {
		return nil, err
	}
	earlier, err := r.Submodules(repoDir, "")
	if err != nil {
		return nil, err
	}
	dir := modulesDir(repoDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, errors.New("the submodules cannot be stored")
	}
	_, own := gitcred.Remote(remote)
	f := &moduleFetch{Runner: r, modulesOption: option, dir: dir, own: own, hosts: settings.SubmoduleHosts, earlier: earlier,
		bytes: maxModuleBytes, size: maxModuleBytes, files: maxModuleFiles}
	ctx, cancel := context.WithTimeoutCause(ctx, maxModuleTime, errors.New("fetching the submodules took too long"))
	defer cancel()
	if err := f.all(ctx, links, remote, "", 1); err != nil {
		return nil, err
	}
	return f.found, nil
}

// all fetches links, which the repository at base names, and what they name.
func (f *moduleFetch) all(ctx context.Context, links []moduleLink, base, prefix string, depth int) error {
	for _, l := range links {
		m := Submodule{Path: path.Join(prefix, l.path), Commit: l.commit}
		var was Submodule
		if i := slices.IndexFunc(f.earlier, func(e Submodule) bool { return e.Path == m.Path && e.Commit == m.Commit && e.Error != "" }); i >= 0 {
			was = f.earlier[i]
			// Each wait is as long as it has been failing.
			if f.each && !f.again && time.Since(was.Tried) < min(was.Tried.Sub(was.Since), maxModuleWait) {
				f.found = append(f.found, was)
				continue
			}
		}
		address, inner, err := f.one(ctx, l, base, depth)
		if err == nil {
			f.found = append(f.found, m)
			if err := f.all(ctx, inner, address, m.Path, depth+1); err != nil {
				return err
			}
			continue
		}
		m.Error = reason(ctx, err)
		if !f.each {
			return &SubmoduleError{m.Path, m.Error}
		}
		m.Tried = time.Now().UTC()
		if m.Since = was.Since; m.Since.IsZero() {
			m.Since = m.Tried
		}
		f.found = append(f.found, m)
	}
	return nil
}

// one checks and fetches one submodule, and lists those it names.
func (f *moduleFetch) one(ctx context.Context, l moduleLink, base string, depth int) (address string, inner []moduleLink, err error) {
	if f.count++; f.count > maxModules {
		return "", nil, fmt.Errorf("there are more than %d", maxModules)
	}
	if depth > maxModuleDepth {
		return "", nil, fmt.Errorf("it is more than %d submodules deep", maxModuleDepth)
	}
	if err := checkModulePath(l.path); err != nil {
		return "", nil, err
	}
	if address, err = moduleAddress(l.address, base); err != nil {
		return "", nil, err
	}
	kind, host := gitcred.Remote(address)
	if host == "" || host != f.own && !slices.Contains(f.hosts, host) {
		return "", nil, fmt.Errorf("submodules may not come from %s; an owner can allow it in Settings → Git", host)
	}
	store := moduleStore(f.dir, l.commit)
	if missing(store) {
		if err := f.fetch(ctx, kind, host, address, l.commit, store); err != nil {
			return "", nil, err
		}
	}
	inner, files, size, err := f.links(ctx, store, l.commit)
	if err != nil {
		return "", nil, err
	}
	if f.files -= files; f.files < 0 {
		return "", nil, errModuleFiles
	}
	if f.size -= size; f.size < 0 {
		return "", nil, errModuleSize
	}
	return address, inner, nil
}

// fetch makes store, with commit alone in it. The store is there whole or not
// at all.
func (f *moduleFetch) fetch(ctx context.Context, kind, host, address, commit, store string) error {
	tmp, err := os.MkdirTemp(f.dir, ".new-")
	if err != nil {
		return errors.New("it cannot be stored")
	}
	defer os.RemoveAll(tmp)
	ctx = withModuleEnv(ctx, "GIT_DIR="+tmp)
	if err := f.run(ctx, "", "init", "--quiet", "--bare", "--template="); err != nil {
		return err
	}
	if kind == gitcred.SSH {
		// Without a saved key ssh would try the keys of Brine's user.
		var saved *gitcred.Entry
		if f.Credentials != nil {
			if saved, err = f.Credentials.Find(address); err != nil {
				return err
			}
		}
		if saved == nil {
			return fmt.Errorf("no SSH key is saved for %s in Settings → Git", host)
		}
	}
	signed, done, err := f.authorize(ctx, address)
	if err != nil {
		return err
	}
	defer done()
	get := func(address string, depth []string, refs ...string) error {
		return f.sized(signed, tmp, func(ctx context.Context) error {
			args := slices.Concat([]string{"fetch", "--quiet"}, depth, []string{"--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", "--", address}, refs)
			return f.runNoRedirect(ctx, args...)
		})
	}
	latest := []string{"--depth", "1"}
	err = get(address, latest, commit)
	if redirected(err) && kind == gitcred.HTTPS && !strings.HasSuffix(address, ".git") {
		// Some forges send the short address on to this one. Any other redirect
		// is refused: Git cannot be told to stay on the host.
		address = strings.TrimSuffix(address, "/") + ".git"
		err = get(address, latest, commit)
	}
	if err != nil && strings.Contains(err.Error(), "unadvertised object") {
		// An older server gives only the ends of branches and tags by name.
		err = get(address, nil, "+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*")
	}
	if redirected(err) {
		return errors.New("its server redirects to another address, which is not followed; write that one in .gitmodules")
	}
	if err != nil {
		return err
	}
	if f.run(ctx, "", "cat-file", "-e", commit+"^{commit}") != nil {
		return errors.New("its repository does not have the commit")
	}
	if err := os.Rename(tmp, store); err != nil {
		return errors.New("it cannot be stored")
	}
	return nil
}

func redirected(err error) bool {
	return err != nil && strings.Contains(err.Error(), "returned error: 30")
}

// sized stops do when what it writes in dir is more than is left to fetch.
func (f *moduleFetch) sized(ctx context.Context, dir string, do func(context.Context) error) error {
	size := func() (n int64) {
		_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if info, err := d.Info(); err == nil {
					n += info.Size()
				}
			}
			return nil
		})
		return n
	}
	before := size()
	ctx, stop := context.WithCancelCause(ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		tick := time.NewTicker(moduleSizeCheck)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if size()-before > f.bytes {
					stop(errModuleSize)
				}
			}
		}
	}()
	err := do(ctx)
	if cause := context.Cause(ctx); cause != nil {
		err = cause
	}
	stop(nil)
	<-ended
	if f.bytes -= size() - before; f.bytes < 0 {
		return errModuleSize
	}
	return err
}

// runNoRedirect is run for a command that may not follow a redirect.
func (r *Runner) runNoRedirect(ctx context.Context, args ...string) error {
	auth, _ := ctx.Value(authContextKey{}).(gitAuth)
	auth.args = append(slices.Clip(auth.args), "-c", "http.followRedirects=false")
	return r.run(context.WithValue(ctx, authContextKey{}, auth), "", args...)
}

// reason is why a submodule was not fetched, in a line for its page.
func reason(ctx context.Context, err error) string {
	switch cause := context.Cause(ctx); {
	case cause != nil:
		return cause.Error()
	case errors.Is(err, ErrSignIn):
		return ErrSignIn.Error()
	}
	words, _, _ := strings.Cut(strings.TrimSpace(err.Error()), "\n")
	if r := []rune(words); len(r) > 300 {
		words = string(r[:300]) + "…"
	}
	return words
}

// copiedModules are the submodules in folder that a stack's copy at revision
// takes from the checkout at source.
func (r *Runner) copiedModules(ctx context.Context, source, repoDir, revision, folder string) ([]Submodule, error) {
	want, err := r.Submodules(source, folder)
	if err != nil || len(want) == 0 {
		return nil, err
	}
	repoDir, err = filepath.Abs(repoDir)
	if err != nil {
		return nil, err
	}
	links, _, _, err := r.links(ctx, filepath.Join(repoDir, ".git"), revision)
	if err != nil {
		return nil, err
	}
	for _, m := range want {
		if m.Error != "" {
			return nil, &SubmoduleError{m.Path, m.Error}
		}
	}
	for _, l := range links {
		if inFolder(cleanFolder(folder), l.path) && !slices.ContainsFunc(want, func(m Submodule) bool { return m.Path == l.path && m.Commit == l.commit }) {
			return nil, &SubmoduleError{l.path, "it is not fetched yet"}
		}
	}
	return want, nil
}

func sameModules(a, b []Submodule) bool {
	return slices.EqualFunc(a, b, func(x, y Submodule) bool { return x.Path == y.Path && x.Commit == y.Commit && x.Error == y.Error })
}

// withModules runs move, which changes the checkout's commit, and leaves the
// checkout with the submodules want, whose stores are in dir. What cannot be
// replaced, such as an edited file, is found before anything changes. When move
// fails the submodules are put back. The caller holds the checkout.
func (r *Runner) withModules(ctx context.Context, repoDir, dir string, want []Submodule, move func() error) (changed bool, err error) {
	have, err := r.Submodules(repoDir, "")
	if err != nil {
		return false, err
	}
	if len(have) == 0 && len(want) == 0 {
		return false, move()
	}
	at := func(list []Submodule, name string) string {
		for _, m := range list {
			if m.Path == name && m.Error == "" {
				return m.Commit
			}
		}
		return ""
	}
	var keep, leave, enter []Submodule
	for _, m := range have {
		switch to := at(want, m.Path); {
		case m.Error != "":
		case to == m.Commit:
			keep = append(keep, m)
		case to == "":
			leave = append(leave, m)
		}
	}
	for _, m := range want {
		if m.Error == "" && at(keep, m.Path) == "" {
			enter = append(enter, m)
		}
	}
	for _, m := range leave {
		if err := r.checkoutModule(ctx, repoDir, filepath.Join(repoDir, ".git"), m.Path, emptyTree, true); err != nil {
			return false, err
		}
	}
	for _, m := range enter {
		store := moduleStore(dir, m.Commit)
		if at(have, m.Path) != "" {
			err = r.checkoutModule(ctx, repoDir, store, m.Path, m.Commit, true)
		} else if list, e := r.output(withModuleEnv(ctx, "GIT_DIR="+store), "", "ls-tree", "-r", "-z", "--name-only", m.Commit); e != nil {
			err = e
		} else {
			names := split(list)
			for i, name := range names {
				names[i] = path.Join(m.Path, name)
			}
			if err = r.refuseOverwrites(ctx, repoDir, names); err != nil {
				err = &SubmoduleError{m.Path, "it is " + err.Error()}
			}
		}
		if err != nil {
			return false, err
		}
	}
	// Whatever stops this half way, what is not listed is not deployed.
	if err := saveModules(repoDir, keep); err != nil {
		return false, err
	}
	place := func(list []Submodule) error {
		for _, m := range list {
			if err := r.checkoutModule(ctx, repoDir, moduleStore(dir, m.Commit), m.Path, m.Commit, false); err != nil {
				return err
			}
		}
		return nil
	}
	back := func(err error) error {
		if place(leave) == nil {
			_ = saveModules(repoDir, have)
		}
		return err
	}
	for _, m := range slices.Backward(leave) {
		if err := r.checkoutModule(ctx, repoDir, filepath.Join(repoDir, ".git"), m.Path, emptyTree, false); err != nil {
			return false, back(err)
		}
	}
	if err := move(); err != nil {
		return false, back(err)
	}
	if err := place(enter); err != nil {
		return true, err
	}
	if err := saveModules(repoDir, want); err != nil {
		return true, err
	}
	if dir == modulesDir(repoDir) {
		r.pruneModules(dir, want)
	}
	return !sameModules(have, want), nil
}

// pruneModules removes the stores of commits that no submodule is at.
func (r *Runner) pruneModules(dir string, want []Submodule) {
	entries, err := os.ReadDir(dir)
	for _, e := range entries {
		commit, store := strings.CutSuffix(e.Name(), ".git")
		if store && !slices.ContainsFunc(want, func(m Submodule) bool { return m.Commit == commit && m.Error == "" }) || strings.HasPrefix(e.Name(), ".new-") {
			err = errors.Join(err, os.RemoveAll(filepath.Join(dir, e.Name())))
		}
	}
	if err != nil {
		log.Print("Submodules that are no longer used could not be removed from a checkout")
	}
}

// checkoutModule makes the folder name of the checkout hold tree, of the store
// at gitDir. Git refuses when that would lose an edit or a file it does not
// track. No hook or filter runs: the only configuration read is the store's.
func (r *Runner) checkoutModule(ctx context.Context, repoDir, gitDir, name, tree string, dry bool) error {
	repoDir, err := filepath.Abs(repoDir)
	if err != nil {
		return err
	}
	if gitDir, err = filepath.Abs(gitDir); err != nil {
		return err
	}
	root, err := os.OpenRoot(repoDir)
	if err != nil {
		return err
	}
	defer root.Close()
	at := ""
	for _, part := range strings.Split(name, "/") {
		at = path.Join(at, part)
		if info, err := root.Lstat(at); err != nil || !info.IsDir() {
			return &SubmoduleError{name, "its folder is not a plain folder of the checkout"}
		}
	}
	index := moduleIndex(repoDir, name)
	if err := os.MkdirAll(filepath.Dir(index), 0o700); err != nil {
		return err
	}
	// The checkout is held, so nothing uses it.
	if err := os.Remove(index + ".lock"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	folder := filepath.Join(repoDir, filepath.FromSlash(name))
	args := []string{"read-tree", "-m", "-u", "--no-sparse-checkout"}
	if dry {
		args = append(args, "-n")
	}
	ctx = withModuleEnv(ctx, "GIT_DIR="+gitDir, "GIT_WORK_TREE="+folder, "GIT_INDEX_FILE="+index)
	// A file that was written again with the same text is not an edit. Real ones
	// make this fail, and are refused next.
	_ = r.run(ctx, folder, "update-index", "-q", "--refresh")
	if err := r.run(ctx, folder, append(args, tree)...); err != nil {
		return &SubmoduleError{name, "its files cannot be replaced: " + reason(ctx, err)}
	}
	if tree == emptyTree && !dry {
		return os.Remove(index)
	}
	return nil
}

type trackedFile struct{ mode, object, path string }

// tracked lists what Git tracks in folder, from the top of the checkout, the
// files of its submodules included. A submodule itself has mode 160000.
func (r *Runner) tracked(ctx context.Context, repoDir, folder string) ([]trackedFile, error) {
	list := func(ctx context.Context, prefix string, args ...string) (files []trackedFile, err error) {
		// Do not let Git discover an enclosing repository if workspace metadata is missing.
		out, err := r.output(ctx, repoDir, append([]string{"--git-dir=.git", "--literal-pathspecs", "ls-files", "-z", "--stage"}, args...)...)
		for _, entry := range split(out) {
			// "<mode> <object> <stage>\t<path>"
			meta, name, _ := strings.Cut(entry, "\t")
			if fields := strings.Fields(meta); len(fields) == 3 {
				files = append(files, trackedFile{fields[0], fields[1], path.Join(prefix, name)})
			}
		}
		return files, err
	}
	// The folder is stored as typed, so "./apps/db" and "apps//db" name
	// "apps/db", which is how Git prints the paths in it.
	files, err := list(ctx, "", "--", path.Clean(filepath.ToSlash(folder)))
	if err != nil {
		return nil, err
	}
	modules, err := r.Submodules(repoDir, folder)
	if err != nil {
		return nil, err
	}
	for _, m := range modules {
		if m.Error != "" {
			continue
		}
		index, err := filepath.Abs(moduleIndex(repoDir, m.Path))
		if err != nil {
			return nil, err
		}
		inside, err := list(withModuleEnv(ctx, "GIT_INDEX_FILE="+index), m.Path)
		if err != nil {
			return nil, err
		}
		files = append(files, inside...)
	}
	return files, nil
}

// Refresh has Git take the times that the checkout's files now have for theirs.
func (r *Runner) Refresh(ctx context.Context, repoDir string) error {
	return r.run(ctx, repoDir, "--git-dir=.git", "--work-tree=.", "update-index", "-q", "--refresh")
}

// SameTracked reports whether the folders of two checkouts track the same: names,
// modes and contents, and the commits of submodules.
func (r *Runner) SameTracked(ctx context.Context, repoDir, folder, otherDir, otherFolder string) (bool, error) {
	list := func(repoDir, folder string) ([]trackedFile, error) {
		files, err := r.tracked(ctx, repoDir, folder)
		if folder = cleanFolder(folder); folder != "" {
			for i := range files {
				files[i].path = strings.TrimPrefix(files[i].path, folder+"/")
			}
		}
		slices.SortFunc(files, func(a, b trackedFile) int { return strings.Compare(a.path, b.path) })
		return files, err
	}
	a, err := list(repoDir, folder)
	if err != nil {
		return false, err
	}
	b, err := list(otherDir, otherFolder)
	return err == nil && slices.Equal(a, b), err
}

// modulesEdited names a file of a submodule that is not as its commit has it.
// With "--others" one that it does not track counts too.
func (r *Runner) modulesEdited(ctx context.Context, repoDir string, more ...string) (string, error) {
	modules, err := r.Submodules(repoDir, "")
	if err != nil || len(modules) == 0 {
		return "", err
	}
	if repoDir, err = filepath.Abs(repoDir); err != nil {
		return "", err
	}
	for _, m := range modules {
		if m.Error != "" {
			continue
		}
		folder := filepath.Join(repoDir, filepath.FromSlash(m.Path))
		out, err := r.output(withModuleEnv(ctx, "GIT_DIR="+filepath.Join(repoDir, ".git"), "GIT_WORK_TREE="+folder, "GIT_INDEX_FILE="+moduleIndex(repoDir, m.Path)),
			folder, append([]string{"ls-files", "-z", "--modified", "--deleted"}, more...)...)
		if err != nil {
			return "", err
		}
		if out != "" {
			return path.Join(m.Path, split(out)[0]), nil
		}
	}
	return "", nil
}

// Extra names something in the checkout's folder that its commit does not hold
// so: an edit, an untracked or an ignored file. It is empty when there is none.
func (r *Runner) Extra(ctx context.Context, repoDir string) (string, error) {
	out, err := r.output(ctx, repoDir, "--git-dir=.git", "--work-tree=.", "status", "--porcelain", "-z", "--ignored")
	if err != nil {
		return "", err
	}
	if out != "" {
		return split(out)[0][len("XY "):], nil
	}
	return r.modulesEdited(ctx, repoDir, "--others")
}
