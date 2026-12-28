package deploys

import (
	"context"
	"errors"
	"log"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
	"github.com/umayr/brine/internal/webhooks"
)

// The image of a service, changed in the text of a stack's recipe.

// Place is a line of one of the stack's files.
type Place struct {
	File string
	Line int
}

// wholeString is a string on one line, which may have // in it, as an address does.
var wholeString = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// assigns matches what stands before a string that is assigned to something,
// such as `image = ` or `hidden db: ImageReference = `, and not in a line comment.
var assigns = regexp.MustCompile(`(^|[\s{;])[A-Za-z_]\w*(\s*:\s*[A-Z]\w*\??)?\s*=\s*$`)

// FindImage finds where the files write the image as a whole string. one is
// set when that is a single place where it is assigned.
func FindImage(files map[string]string, ref string) (places []Place, one bool) {
	quoted, assigned := `"`+ref+`"`, 0
	for name, content := range files {
		for i, line := range strings.Split(content, "\n") {
			for from := 0; ; {
				at := strings.Index(line[from:], quoted)
				if at < 0 {
					break
				}
				at += from
				places = append(places, Place{name, i + 1})
				if before := line[:at]; assigns.MatchString(before) && !strings.Contains(wholeString.ReplaceAllString(before, ""), "//") {
					assigned++
				}
				from = at + len(quoted)
			}
		}
	}
	return places, len(places) == 1 && assigned == 1
}

// Retag is ref with another tag, and the digest of that tag when ref pins one.
func Retag(ref, tag, digest string) (string, bool) {
	base, _, pinned := strings.Cut(ref, "@")
	_, old, ok := updates.Tagged(ref)
	repository, cut := strings.CutSuffix(base, ":"+old)
	if !ok || !cut || pinned && digest == "" {
		return "", false
	}
	if pinned {
		return repository + ":" + tag + "@" + digest, true
	}
	return repository + ":" + tag, true
}

// SharedImage finds where the files that the stack shares with others of its
// repository write the image as a whole string, by their path there.
func (s *Service) SharedImage(ctx context.Context, id store.StackID, ref string) ([]Place, error) {
	modules, folder, err := s.RepositoryModules(ctx, id, s.stacks.ReadEditorFile)
	if err != nil || folder == "" {
		return nil, err
	}
	maps.DeleteFunc(modules, func(at, _ string) bool { return strings.HasPrefix(at, folder+"/") })
	places, _ := FindImage(modules, ref)
	return places, nil
}

// Modules are the contents of the stack's own Pkl files, each read by read.
func Modules(stacks *store.FSStore, stack store.StackID, read func(stack store.StackID, file string) (string, error)) (map[string]string, error) {
	names, err := stacks.SourceFiles(stack)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, name := range names {
		if !store.IsPklFile(path.Base(name)) {
			continue
		}
		if out[name], err = read(stack, name); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Service) modules(stack store.StackID) (map[string]string, error) {
	return Modules(s.stacks, stack, func(stack store.StackID, file string) (string, error) { return s.stacks.ReadEditorFile(stack, file) })
}

// recipeEdit is the change of one image in a stack's recipe that is planned
// before it is written.
type recipeEdit struct {
	s       *Service
	stack   *store.Stack
	change  webhooks.UpdateChange
	planned *hostdeploy.Record

	file, old, new string
	written        bool
	unlock         func()
}

// plan has u read the recipe as changed, and pulls only the new image.
func (e *recipeEdit) plan(u *Update) error {
	plan, err := hostdeploy.PlanOf(u.probe)
	if err != nil {
		return err
	}
	var used []string
	for _, image := range plan.GetImages().GetItems() {
		if image.GetReference() == e.change.From {
			used = append(append(used, image.GetServices()...), image.GetJobs()...)
			// A service's own data is saved with it, before the update.
			for _, service := range image.GetSnapshots() {
				if service != e.change.Service {
					used = append(used, service)
				}
			}
		}
	}
	at := slices.IndexFunc(u.Pulls.Images, func(p hostdeploy.Pull) bool { return p.Ref == e.change.From })
	files, err := e.s.modules(e.stack.ID)
	if err != nil {
		return ErrSource
	}
	places, one := FindImage(files, e.change.From)
	// Written twice, it could not be told apart to be put back.
	there, _ := FindImage(files, e.change.To)
	if !one || len(there) > 0 || at < 0 || !slices.Equal(used, []string{e.change.Service}) {
		return ruleStop("image_not_plain")
	}
	e.file = places[0].File
	e.old = files[e.file]
	e.new = strings.Replace(e.old, `"`+e.change.From+`"`, `"`+e.change.To+`"`, 1)
	u.In.Source = e.source()
	u.In.WriteSource = e.write
	u.Pulls = hostdeploy.UpdatePulls{Images: []hostdeploy.Pull{{Ref: e.change.To, Platform: u.Pulls.Images[at].Platform}}, Users: map[string][]string{e.change.To: {e.change.Service}}}
	return nil
}

func (e *recipeEdit) source() hostdeploy.Source {
	return hostdeploy.Source{Kind: "workspace", Archive: e.s.workspaceArchive(e.stack, nil, map[string]string{e.file: e.new})}
}

// hold takes the stack from other changes until the recipe is written, and
// refuses when its files are no longer those that were planned.
func (e *recipeEdit) hold(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	unlock, err := e.s.Lock(ctx, e.stack.ID)
	if err != nil {
		return err
	}
	e.unlock = sync.OnceFunc(unlock)
	now, err := e.s.stacks.ReadEditorFile(e.stack.ID, e.file)
	if err != nil {
		return ErrSource
	}
	digest, err := hostdeploy.ArchiveDigest(e.source())
	if err != nil {
		return err
	}
	if now != e.old || digest != e.planned.ArchiveDigest {
		return ruleStop("undeployed_changes")
	}
	return nil
}

func (e *recipeEdit) release() {
	if e.unlock != nil {
		e.unlock()
	}
}

func (e *recipeEdit) write() error {
	defer e.release()
	e.written = true
	defer e.s.versions.Saving(context.Background(), e.stack.ID, "", history.UpdateRule)()
	return e.s.stacks.WriteEditorFile(e.stack.ID, e.file, e.new)
}

// putBackUpdate writes the image that a rule's change replaced into the recipe
// again. A recipe that no longer holds the change is left as it is.
func (s *Service) putBackUpdate(ctx context.Context, id store.StackID, change webhooks.UpdateChange) {
	if change.To == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	err := func() error {
		unlock, err := s.Lock(ctx, id)
		if err != nil {
			return err
		}
		defer unlock()
		st, err := s.stacks.Get(id)
		if err != nil || st.Git != nil {
			return err
		}
		files, err := s.modules(id)
		if err != nil {
			return err
		}
		places, one := FindImage(files, change.To)
		if !one {
			return errors.New("the recipe was changed since")
		}
		defer s.versions.Saving(ctx, id, "", history.UpdateRule)()
		file := places[0].File
		return s.stacks.WriteEditorFile(id, file, strings.Replace(files[file], `"`+change.To+`"`, `"`+change.From+`"`, 1))
	}()
	// The stack then holds a change that is not deployed, which its rule stops at.
	if err != nil {
		log.Printf("update rule of %s: the recipe was not put back: %v", s.stacks.Label(id), err)
	}
}
