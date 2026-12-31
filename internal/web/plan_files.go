package web

import (
	"cmp"
	"context"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// planFile is what a plan says of a file it changes: the count of its lines, and
// for who may read the stack's files the lines themselves. Why stands where they
// would.
type planFile struct {
	deploys.LineCount
	// ID names the part that holds the lines, and Open says that it is shown.
	ID, Name string
	Lines    []sourceLine
	Why      string
	Open     bool
	Hidden   bool // a line holds characters that do not show
}

const (
	// planOpenLines is the most changed lines of a file that are not folded.
	planOpenLines = 20
	whySecret     = "Not shown: it may hold a secret"
	whyHost       = "The host's file differs"
	whyNoBase     = "Lines not known"
	whyMany       = "Too large to show"
)

// addPlanFiles gives each file that the plan changes its lines since the last
// deploy. Where the two sides are not known, the plan stays without them.
func (h *Handler) addPlanFiles(ctx context.Context, d *hostReviewData, rec *hostdeploy.Record) {
	var files []int
	for i, c := range d.Changes {
		if c.Kind == "file" {
			files = append(files, i)
		}
	}
	if len(files) == 0 {
		return
	}
	stack, err := h.Stacks.Get(rec.StackID)
	if err != nil {
		return
	}
	sides, ok := h.Deploys.PlanFiles(ctx, stack, rec)
	if !ok {
		return
	}
	read := mayOfContext(ctx).CanRun()
	lines, size := 0, 0
	for _, i := range files {
		name, verb := d.Changes[i].Name, d.Changes[i].Verb
		f := planFileOf(sides, name, verb)
		if f == nil {
			continue
		}
		f.ID, f.Name = partID(d.ID, "file", i), name
		if store.LooksSecret(name) {
			// A viewer is not told why: they are shown no lines of any file.
			f.Lines, f.Why, f.Hidden = nil, whySecret, false
		}
		for _, l := range f.Lines {
			lines++
			size += len(l.Text)
		}
		if lines > maxReviewLines || size > maxReviewBytes {
			f.Lines, f.Why = nil, whyMany
		}
		if !read {
			f.Lines, f.Why, f.Hidden = nil, "", false
		}
		d.Changes[i].File = f
	}
}

// lineSlot is the ID of the place for the count beside a file's name. Names
// that differ have different ones.
func lineSlot(name string) string { return "lines-" + hex.EncodeToString([]byte(name)) }

// LineSlot is lineSlot for the stack's page.
func (stackDetailData) LineSlot(name string) string { return lineSlot(name) }

type fileCount struct {
	Slot string
	deploys.LineCount
}

// stackLineCounts fills in the counts of the Compose tab's files. The page asks
// once it is shown, so that reading what was deployed never holds it back. It is
// for who is given the files.
func (h *stackPages) stackLineCounts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	stack, err := h.stackNamed(r)
	if !stackFound(w, err) {
		return
	}
	if !mayOf(r).CanRun() {
		http.Error(w, "Your role does not allow reading stack files", http.StatusForbidden)
		return
	}
	var counts []fileCount
	for name, n := range h.Deploys.ChangedSinceDeploy(r.Context(), stack) {
		counts = append(counts, fileCount{lineSlot(name), n})
	}
	slices.SortFunc(counts, func(a, b fileCount) int { return cmp.Compare(a.Slot, b.Slot) })
	h.render(w, "line-counts", counts)
}

// planFileOf compares the file that the plan changes with what was last
// deployed, or nil where the plan leaves its content alone.
func planFileOf(sides deploys.PlanFiles, name, verb string) *planFile {
	before, was := sides.Before[name]
	after, is := sides.After[name]
	switch verb {
	case "create":
		// One that the last deploy did not have on the host is new there,
		// whatever the source held then.
		if !sides.Shipped[name] {
			before, was = hostdeploy.ProjectFile{}, false
		}
		if !is {
			return &planFile{Why: whyNoBase}
		}
	case "update":
		if !was || !is {
			return &planFile{Why: whyNoBase}
		}
	case "remove":
		if !was || is {
			return &planFile{Why: whyNoBase}
		}
	default:
		return nil
	}
	// The source is as deployed, so the difference is the host's.
	if was && is && before.Sum == after.Sum {
		return &planFile{Why: whyHost}
	}
	c := deploys.CompareFile(before, after)
	f := &planFile{LineCount: c.LineCount, Why: c.Why, Open: c.Added+c.Removed <= planOpenLines}
	if c.Why == "" && c.Added+c.Removed > 0 {
		f.Lines = foldSame(sourceLinesOf(c.Lines))
		text := strings.Builder{}
		for _, l := range c.Lines {
			text.WriteString(l.Text)
		}
		f.Hidden = hidesText(text.String())
	}
	return f
}
