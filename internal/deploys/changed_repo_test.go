package deploys

import (
	"strings"
	"testing"

	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
)

// A stack added from a connected repository, whose recipe imports a module from
// outside its folder: what was deployed is read from the commit, both modules
// and plain files.
func TestChangedLinesOfARepositoryStackWithSharedModules(t *testing.T) {
	r := newRepoRig(t, map[string]string{
		"alone/compose.pkl": alone, "blog/compose.pkl": blog, "blog/notes.yml": "a\nb\n",
		"wiki/compose.pkl": strings.Replace(alone, "alone", "wiki", 1), "shared/web.pkl": sharedWeb,
	})
	r.ships("create", "notes.yml")
	out, err := r.Run(t.Context(), "blog", "admin", hostdeploy.ActionUp, "", nil)
	if err != nil || !out.Record.Succeeded() {
		t.Fatal(out.Record, err)
	}
	// Both change, so that neither is as deployed in the checkout.
	r.commit(map[string]string{"blog/notes.yml": "a\nB\n", "shared/web.pkl": strings.Replace(sharedWeb, "Toronto", "Halifax", 1)})
	r.sync(t)
	st, err := r.stacks.Get("blog")
	if err != nil {
		t.Fatal(err)
	}
	repo, err := r.stacks.RepoDir("blog")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := git.PullAndRecord(t.Context(), r.git, r.stacks, "blog", repo, st.Git); err != nil {
		t.Fatal(err)
	}
	r.ships("update", "notes.yml")
	st, plan := r.planned(t, "blog")
	sides, ok := r.PlanFiles(t.Context(), st, plan)
	if !ok {
		t.Fatal("the deployed commit cannot be read after a pull")
	}
	if c := CompareFile(sides.Before["notes.yml"], sides.After["notes.yml"]); c.LineCount != (LineCount{1, 1}) {
		t.Fatal(c.LineCount)
	}
}
