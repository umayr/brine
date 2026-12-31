package deploys

// The changed lines of a stack's files. Brine keeps no files of a deploy: each
// side is made again from the stack's source, its history or its checkout, and
// is taken only where its digest is the one the record has. Where it is not,
// nothing is said. No host is asked, nothing is fetched, and no content is saved.

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/textdiff"
)

// Why the lines of a file are not compared.
const (
	NotText  = "Not text"
	TooLarge = "Too large to compare"
)

// readTime bounds the making of both sides.
const readTime = 15 * time.Second

// LineCount is how many lines of a file are added and removed.
type LineCount struct{ Added, Removed int }

// FileChange is how one file differs. Why is set where it cannot be said.
type FileChange struct {
	LineCount
	Lines []textdiff.Line
	Why   string
}

// CompareFile compares two files. A file that was not there is the zero value.
func CompareFile(before, after hostdeploy.ProjectFile) (c FileChange) {
	switch {
	case before.Large || after.Large:
		return FileChange{Why: TooLarge}
	case store.IsBinary(before.Data) || store.IsBinary(after.Data):
		return FileChange{Why: NotText}
	}
	lines, whole := textdiff.Lines(string(before.Data), string(after.Data), textdiff.Table)
	if whole {
		return FileChange{Why: TooLarge}
	}
	for _, l := range lines {
		switch l.Kind {
		case '+':
			c.Added++
		case '-':
			c.Removed++
		}
	}
	c.Lines = lines
	return c
}

// PlanFiles are the files of the last deploy that succeeded on a plan's host and
// those the plan was made of, by their path in the project.
type PlanFiles struct {
	Before, After map[string]hostdeploy.ProjectFile
	// Shipped names the files that the plan of that deploy had on the host.
	Shipped map[string]bool
}

// comparedDeploy is the deploy of st on host that changes are said since, or nil
// where the records cannot tell what it left there.
func (s *Service) comparedDeploy(st *store.Stack, host string) (*hostdeploy.Record, Facts) {
	read, err := s.Facts(st, host)
	if err != nil || read.Last == nil || read.Newest.Unresolved() || read.Last.FilesDigest == "" {
		return nil, Facts{}
	}
	return read.Last, read
}

// DeployedFiles are the files of the last deploy of st that succeeded on its
// host, by their path in the project. ok is false where they are not known.
func (s *Service) DeployedFiles(ctx context.Context, st *store.Stack) (files map[string]hostdeploy.ProjectFile, ok bool) {
	host, hosted := s.Host(st)
	if !hosted {
		return nil, false
	}
	base, _ := s.comparedDeploy(st, host)
	if base == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, readTime)
	defer cancel()
	// A source that cannot be read now may still be in the history.
	now, _ := s.readSource(ctx, st, entrypointOf(base))
	if now.TooLarge {
		return nil, false
	}
	before, ok := s.sourceAs(ctx, st, now, base)
	return before.Content, ok
}

// PlanFiles reads both sides of the plan rec. ok is false where either is not
// known.
func (s *Service) PlanFiles(ctx context.Context, st *store.Stack, rec *hostdeploy.Record) (out PlanFiles, ok bool) {
	base, _ := s.comparedDeploy(st, rec.Host)
	// A deploy sent after the plan was made is not what the plan compared with.
	if base == nil || rec.FilesDigest == "" || !base.Sent().Before(rec.CreatedAt) {
		return PlanFiles{}, false
	}
	deployed, err := hostdeploy.PlanOf(base)
	if err != nil {
		return PlanFiles{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, readTime)
	defer cancel()
	now, _ := s.readSource(ctx, st, entrypointOf(rec))
	// One side too large to read says enough of the others, which are not tried.
	if now.TooLarge {
		return PlanFiles{}, false
	}
	before, ok := s.sourceAs(ctx, st, now, base)
	if !ok {
		return PlanFiles{}, false
	}
	after, ok := s.sourceAs(ctx, st, now, rec)
	if !ok {
		return PlanFiles{}, false
	}
	out = PlanFiles{Before: before.Content, After: after.Content, Shipped: map[string]bool{}}
	for _, c := range deployed.GetChanges() {
		if c.GetResource().GetKind() == "file" && c.GetVerb() != "remove" {
			out.Shipped[c.GetResource().GetName()] = true
		}
	}
	return out, true
}

func entrypointOf(rec *hostdeploy.Record) string {
	req := &agentapi.DeployRequest{}
	if protojson.Unmarshal(rec.Request, req) != nil {
		return ""
	}
	return req.GetRecipe().GetEntrypoint()
}

// readSource reads what a deploy of st would upload now.
func (s *Service) readSource(ctx context.Context, st *store.Stack, entrypoint string) (hostdeploy.Project, error) {
	src, err := s.Source(ctx, st, nil)
	if err != nil {
		return hostdeploy.Project{}, err
	}
	return hostdeploy.ReadProject(src, entrypoint)
}

// sourceAs is the source that rec's request was of. now is the source as it is,
// or empty where it cannot be read. A workspace stack's is otherwise a version of
// its history, a Git stack's what a commit of the checkout holds.
func (s *Service) sourceAs(ctx context.Context, st *store.Stack, now hostdeploy.Project, rec *hostdeploy.Record) (hostdeploy.Project, bool) {
	digest, entrypoint := rec.FilesDigest, entrypointOf(rec)
	if digest == "" || entrypoint == "" {
		return hostdeploy.Project{}, false
	}
	// The digest is of the entrypoint too, so this is the record's.
	if now.Digests.Files == digest {
		return now, true
	}
	if st.Git == nil {
		return s.versionAs(ctx, st, entrypoint, digest)
	}
	repo, err := s.stacks.RepoDir(st.ID)
	if err != nil {
		return hostdeploy.Project{}, false
	}
	// HEAD holds what was deployed before it was committed.
	head, _ := s.git.ShortRef(ctx, repo)
	for _, commit := range []string{rec.Revision, head} {
		if p, err := s.commitSource(ctx, st, repo, commit, entrypoint, now.Outside); err == nil && p.Digests.Files == digest {
			return p, true
		}
	}
	return hostdeploy.Project{}, false
}

func (s *Service) versionAs(ctx context.Context, st *store.Stack, entrypoint, digest string) (hostdeploy.Project, bool) {
	if s.versions == nil {
		return hostdeploy.Project{}, false
	}
	list, err := s.versions.List(ctx, st, 0, -1)
	if err != nil {
		return hostdeploy.Project{}, false
	}
	for _, v := range list {
		if v.Digest != digest {
			continue
		}
		_, files, err := s.versions.Read(ctx, st, v.Number)
		if err != nil {
			break
		}
		names := make([]string, 0, len(files))
		for name := range files {
			names = append(names, name)
		}
		p, err := hostdeploy.ReadProject(hostdeploy.Source{Archive: func() (io.ReadCloser, error) {
			return hostdeploy.ArchiveFiles(names, func(name string) (string, error) { return string(files[name].Content), nil })
		}}, entrypoint)
		return p, err == nil && p.Digests.Files == digest
	}
	return hostdeploy.Project{}, false
}

// commitSource packs what commit holds the way a deploy packs the checkout,
// with the modules from outside the stack's folder that a deploy packs now.
func (s *Service) commitSource(ctx context.Context, st *store.Stack, repo, commit, entrypoint string, outside []string) (none hostdeploy.Project, err error) {
	dir, err := os.MkdirTemp("", "brine-commit-*")
	if err != nil {
		return none, err
	}
	defer os.RemoveAll(dir)
	if err := s.git.WriteCommit(ctx, repo, commit, st.Git.Folder, outside, dir, hostdeploy.MaxProjectRead); err != nil {
		return none, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return none, err
	}
	defer root.Close()
	folder := path.Clean(filepath.ToSlash(st.Git.Folder))
	var files []string
	err = fs.WalkDir(root.FS(), folder, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if folder != "." {
				p = strings.TrimPrefix(p, folder+"/")
			}
			files = append(files, p)
		}
		return err
	})
	if err != nil {
		return none, err
	}
	modules := map[string][]byte{}
	for _, name := range outside {
		if modules[name], err = root.ReadFile(name); err != nil {
			return none, err
		}
	}
	return hostdeploy.ReadProject(hostdeploy.Source{Archive: func() (io.ReadCloser, error) {
		return hostdeploy.ArchiveDir(dir, st.Git.Folder, files, modules)
	}}, entrypoint)
}

// countCache keeps each stack's counts by the two sources they compare.
type countCache struct {
	mu sync.Mutex
	by map[store.StackID]countRead
}

type countRead struct {
	key    string
	at     time.Time
	counts map[string]LineCount // nil where they are not known
}

// ChangedSinceDeploy counts the changed lines of each file of st's source that
// differs from what was last deployed. It is nil where that is not known, and
// where Undeployed says nothing differs.
func (s *Service) ChangedSinceDeploy(ctx context.Context, st *store.Stack) map[string]LineCount {
	host, hosted := s.Host(st)
	if !hosted {
		return nil
	}
	base, read := s.comparedDeploy(st, host)
	if base == nil {
		return nil
	}
	digest := s.sourceDigests(st).Files
	if digest == "" || digest == base.FilesDigest || read.Same == (hostdeploy.SameSource{Deploy: base.RequestID, Files: digest}) {
		return nil
	}
	key := base.FilesDigest + " " + digest
	s.counts.mu.Lock()
	kept, ok := s.counts.by[st.ID]
	s.counts.mu.Unlock()
	// What could not be made is tried again after a while.
	if ok && kept.key == key && (kept.counts != nil || time.Since(kept.at) < sourceReread) {
		return kept.counts
	}
	ctx, cancel := context.WithTimeout(ctx, readTime)
	defer cancel()
	kept = countRead{key: key, at: time.Now()}
	now, err := s.readSource(ctx, st, st.EffectiveEntrypoint())
	// The source may have changed since its digest was read.
	if err == nil && now.Digests.Files == digest {
		if before, ok := s.sourceAs(ctx, st, now, base); ok {
			kept.counts = map[string]LineCount{}
			for name, file := range now.Content {
				if was, ok := before.Content[name]; !ok || was.Sum != file.Sum {
					if c := CompareFile(was, file); c.Why == "" {
						kept.counts[name] = c.LineCount
					}
				}
			}
		}
	}
	// A page that was left says nothing of the source.
	if ctx.Err() == nil {
		s.counts.mu.Lock()
		defer s.counts.mu.Unlock()
		if s.counts.by == nil {
			s.counts.by = map[store.StackID]countRead{}
		}
		s.counts.by[st.ID] = kept
	}
	return kept.counts
}
