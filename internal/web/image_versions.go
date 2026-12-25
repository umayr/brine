package web

import (
	"log"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
)

// Later versions of a tag, and writing one into the recipe. The offer is what
// internal/updates last found; the change is an ordinary save, which deploys
// nothing.

// releaseNotes is where an image's source label says its releases are told of,
// or "" when it is no plain https address. Brine never fetches it.
func releaseNotes(source string) string {
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := range parts {
		parts[i] = strings.TrimSuffix(parts[i], ".git")
	}
	page := func(p []string, suffix string) string {
		return (&url.URL{Scheme: "https", Host: u.Host, Path: "/" + strings.Join(p, "/") + suffix}).String()
	}
	if len(parts) >= 2 && !slices.Contains(parts, "..") {
		switch strings.ToLower(u.Host) {
		case "github.com", "codeberg.org", "code.forgejo.org":
			return page(parts[:2], "/releases")
		case "gitlab.com":
			if at := slices.Index(parts, "-"); at >= 2 {
				parts = parts[:at]
			}
			return page(parts, "/-/releases")
		}
	}
	return u.String()
}

// place is a line of one of the stack's files.
type place struct {
	File string
	Line int
}

// versionChange is what came of asking for a version that was not saved.
type versionChange struct {
	// Why says why nothing was written.
	Why string
	// Old and New are the image strings, when there is a change to make by hand.
	Old, New string
	Places   []place
}

// assigns matches what stands before a string that is assigned to something,
// such as `image = ` or `local db: String = `, and not in a line comment.
var assigns = regexp.MustCompile(`(^|[\s{;])[A-Za-z_]\w*(\s*:\s*String\??)?\s*=\s*$`)

// imageString finds where the files write the image as a whole string. one is
// set when that is a single place where it is assigned.
func imageString(files map[string]string, ref string) (places []place, one bool) {
	quoted, assigned := `"`+ref+`"`, 0
	for name, content := range files {
		for i, line := range strings.Split(content, "\n") {
			for from := 0; ; {
				at := strings.Index(line[from:], quoted)
				if at < 0 {
					break
				}
				at += from
				places = append(places, place{name, i + 1})
				if before := line[:at]; assigns.MatchString(before) && !strings.Contains(before, "//") {
					assigned++
				}
				from = at + len(quoted)
			}
		}
	}
	return places, len(places) == 1 && assigned == 1
}

// retag is ref with another tag, and the digest of that tag when ref pins one.
func retag(ref, tag, digest string) (string, bool) {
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

// offered is the image the service was deployed with and the digest of the
// offered tag.
func (v *updateView) offered(service, tag string) (ref, digest string, ok bool) {
	for _, s := range v.Services {
		if s.Service != service || s.Versions == nil {
			continue
		}
		for _, n := range s.Versions.Newer {
			if n.Tag == tag {
				return s.Image, n.Digest, true
			}
		}
	}
	return "", "", false
}

// stackVersion writes an offered tag into the recipe. It writes only when the
// image is one string of the stack's own files, and never for a stack from Git.
func (h *Handler) stackVersion(w http.ResponseWriter, r *http.Request) {
	checkpoint, release := h.BeginSourceSave(r)
	defer release()
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitStack(w, r, name)
	if !admitted {
		return
	}
	// Held from the read to the write, so no other change comes between.
	defer unlock()
	st, ok := h.updateRequest(w, r)
	if !ok {
		return
	}
	say := func(c versionChange) { h.renderPartial(w, r, "stack-version-result", c) }
	view, service := h.updateViewOf(st), r.PostFormValue("service")
	ref, digest, ok := view.offered(service, r.PostFormValue("tag"))
	if !ok {
		say(versionChange{Why: "That version is no longer offered. Check again."})
		return
	}
	next, ok := retag(ref, r.PostFormValue("tag"), digest)
	if !ok {
		say(versionChange{Why: "The new digest is not known. Check again."})
		return
	}
	files, err := h.pklFiles(st)
	if err != nil {
		log.Printf("change version of %s: %v", name, err)
		say(versionChange{Why: "The stack's files could not be read, so nothing was changed."})
		return
	}
	places, one := imageString(files, ref)
	// One string shared by two services is not this service's alone.
	shared := slices.ContainsFunc(view.Services, func(s updates.Service) bool { return s.Service != service && s.Image == ref })
	switch {
	case !one || shared:
		why := "The stack file does not write this image as one string, so change it by hand."
		if shared {
			why = "Other services run this image too, so change it by hand."
		}
		if len(places) == 0 {
			// Where the repository is named is the next best thing.
			_, tag, _ := updates.Tagged(ref)
			repository, _, _ := strings.Cut(ref, ":"+tag)
			for file, content := range files {
				for i, line := range strings.Split(content, "\n") {
					if strings.Contains(line, repository) {
						places = append(places, place{file, i + 1})
					}
				}
			}
		}
		say(versionChange{Why: why, Old: ref, New: next, Places: inRepository(st, places)})
	case h.repos.AllowsChanges(st):
		file := places[0].File
		if err := h.repos.WriteFile(r.Context(), st, file, strings.Replace(files[file], `"`+ref+`"`, `"`+next+`"`, 1), auth.By(r.Context())); err != nil {
			say(versionChange{Why: "The change could not be saved: " + err.Error()})
			return
		}
		w.Header().Set("HX-Redirect", "/stacks/"+name+"/change")
	case st.Git != nil:
		say(versionChange{Why: "This stack is from Git, so nothing was written. Commit the change in the repository.", Old: ref, New: next, Places: inRepository(st, places)})
	default:
		made, ok := h.changing(w, r, name)
		if !ok {
			return
		}
		defer made()
		file := places[0].File
		if err := h.editorWriteFile(name, file, strings.Replace(files[file], `"`+ref+`"`, `"`+next+`"`, 1)); err != nil {
			say(versionChange{Why: "The change could not be saved: " + err.Error()})
			return
		}
		w.Header().Set("HX-Redirect", checkpointNotice(w, checkpoint(name), "/stacks/"+name))
	}
}

// pklFiles are the contents of the stack's own modules.
func (h *Handler) pklFiles(st *store.Stack) (map[string]string, error) {
	names, err := h.store.SourceFiles(st.Name)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, name := range names {
		if !store.IsPklFile(path.Base(name)) {
			continue
		}
		if out[name], err = h.editorReadFile(st.Name, name); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// inRepository names the places as the repository has them, in order.
func inRepository(st *store.Stack, places []place) []place {
	for i := range places {
		if st.Git != nil {
			places[i].File = path.Join(st.Git.Folder, places[i].File)
		}
	}
	slices.SortFunc(places, func(a, b place) int {
		if c := strings.Compare(a.File, b.File); c != 0 {
			return c
		}
		return a.Line - b.Line
	})
	return places[:min(len(places), 8)]
}
