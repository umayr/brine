package agentcmd

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/umayr/brine/dill/internal/prepared"
	"github.com/umayr/brine/dill/internal/projectsnapshot"
	"golang.org/x/sys/unix"
)

const (
	stagingUsage = "usage: dill agent staging-report|staging-reclaim --staging-root DIR [--staging-catalog DIR] [--state-dir DIR ...] [--no-journal] [--prepared-store DIR] [--min-age 24h]\n" +
		"       dill agent staging-reclaim --staging-root DIR --forget-journal DIR"
	// Longer than any prepared candidate or broker review, so a stage is not
	// collected between its upload and first use.
	stagingMinAgeFloor = time.Hour
	stagingMinAge      = 24 * time.Hour
)

// Reference kinds. A prepared candidate is named by its own record; the rest
// come from journal rows that still retain their stage.
const (
	refLive       = "live-deployment"
	refUnresolved = "unresolved-operation"
	refRecovery   = "recovery"
	refCandidate  = "prepared-candidate"
)

type stagingSources struct {
	states        []string // named in addition to the root's registry
	noJournal     bool
	preparedStore string
}

type stagingTotals struct {
	Trees  int   `json:"trees"`
	Bytes  int64 `json:"bytes"`
	Inodes int   `json:"inodes"`
}

func (t *stagingTotals) add(tree projectsnapshot.Tree) {
	t.Trees++
	t.Bytes += tree.Bytes
	t.Inodes += tree.Inodes
}

type stagingSummary struct {
	Version     string        `json:"version"`
	Total       stagingTotals `json:"total"`
	Referenced  stagingTotals `json:"referenced"`
	Reclaimable stagingTotals `json:"reclaimable"`
	Reclaimed   stagingTotals `json:"reclaimed"`
	projectsnapshot.Usage
}

func runStaging(command string, args []string, out, diagnostics io.Writer) error {
	var sources stagingSources
	m := projectsnapshot.Maintenance{Reclaim: command == "staging-reclaim"}
	forget := ""
	fs := flag.NewFlagSet("dill agent "+command, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // Never echo arbitrary options or values.
	fs.StringVar(&m.Root, "staging-root", "", "")
	fs.StringVar(&m.Catalog, "staging-catalog", "", "")
	fs.Func("state-dir", "", func(v string) error { sources.states = append(sources.states, v); return nil })
	fs.BoolVar(&sources.noJournal, "no-journal", false, "")
	fs.StringVar(&forget, "forget-journal", "", "")
	fs.StringVar(&sources.preparedStore, "prepared-store", "", "")
	fs.DurationVar(&m.MinAge, "min-age", stagingMinAge, "")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err := fmt.Fprintln(diagnostics, stagingUsage)
		return err
	} else if err != nil || fs.NArg() != 0 || m.Root == "" || sources.noJournal && (len(sources.states) != 0 || sources.preparedStore != "") {
		return errors.New(stagingUsage)
	}
	if m.MinAge < stagingMinAgeFloor {
		return errors.New("--min-age must be at least 1h")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if forget != "" {
		// A separate action: it never reclaims in the same run.
		if !m.Reclaim || fs.NFlag() != 2 {
			return errors.New(stagingUsage)
		}
		return projectsnapshot.ForgetJournal(ctx, m.Root, forget, func() error { return forgettableJournal(forget) })
	}
	m.References = sources.collect
	usage, failure := projectsnapshot.Maintain(ctx, m)
	summary := stagingSummary{Version: "dill.agent-staging/1", Usage: usage}
	for _, tree := range usage.Trees {
		summary.Total.add(tree)
		if len(tree.References) != 0 {
			summary.Referenced.add(tree)
		}
		if tree.Reclaimable {
			summary.Reclaimable.add(tree)
		}
		if tree.Reclaimed {
			summary.Reclaimed.add(tree)
		}
	}
	// A root that could not be inventoried has no meaningful summary.
	if failure == nil || len(usage.Trees) != 0 || errors.Is(failure, projectsnapshot.ErrReclaimBlocked) {
		if err := json.NewEncoder(out).Encode(summary); err != nil {
			return errors.Join(failure, errors.New("cannot write staging output"))
		}
	}
	return failure
}

// forgettableJournal refuses a journal that another process holds or whose
// file can still be read, whatever it contains.
func forgettableJournal(path string) error {
	refused := errors.New("journal still exists; it was not forgotten")
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	defer unix.Close(fd)
	if err := unix.Flock(fd, unix.LOCK_SH|unix.LOCK_NB); err != nil {
		return refused
	}
	if _, err := readOfflineDeploymentJournalFile(fd); err == nil {
		return refused
	}
	return nil
}

// collect reads every reference source and keeps each locked until Release.
// A source that cannot be read blocks.
func (s stagingSources) collect(_ context.Context, registered []string) projectsnapshot.References {
	refs := projectsnapshot.References{Stages: map[string][]string{}}
	var releases []func()
	refs.Release = func() {
		for _, release := range releases {
			release()
		}
	}
	paths := slices.Concat(registered, s.states)
	slices.Sort(paths)
	paths = slices.Compact(paths)
	switch {
	case s.noJournal && len(registered) != 0:
		refs.Blocked = append(refs.Blocked, "--no-journal is wrong: journals are registered for this root")
	case !s.noJournal && len(paths) == 0:
		refs.Blocked = append(refs.Blocked, "no journal is registered or named; pass --no-journal only if none uses this root")
	}
	add := func(stage, kind string) {
		if !slices.Contains(refs.Stages[stage], kind) {
			refs.Stages[stage] = append(refs.Stages[stage], kind)
		}
	}
	journals := map[string]bool{}
	for _, path := range paths {
		file, _, release, err := holdOfflineDeploymentJournal(path)
		if err != nil {
			message := err.Error()
			if slices.Contains(registered, path) {
				message = fmt.Sprintf("registered journal %s: %s; if it is gone for good, remove it with staging-reclaim --forget-journal", path, message)
			}
			refs.Blocked = append(refs.Blocked, message)
			continue
		}
		releases = append(releases, release)
		journals[file.Journal] = true
		for _, r := range file.Rows {
			// Compaction has already cleared stages that can no longer matter.
			// An unresolved row always names its stage, or the journal is
			// invalid and was refused above.
			switch {
			case r.StageID == "":
			case r.State == "pending" || r.State == "unknown":
				add(r.StageID, refUnresolved)
			case r.State == "succeeded" && r.Mode != "remove":
				add(r.StageID, refLive)
			default:
				add(r.StageID, refRecovery)
			}
		}
	}
	if s.preparedStore == "" {
		return refs
	}
	store, err := prepared.OpenStore(s.preparedStore)
	if err != nil {
		refs.Blocked = append(refs.Blocked, err.Error())
		return refs
	}
	releases = append(releases, func() { _ = store.Close() })
	records, err := store.Unexpired(time.Now())
	if err != nil {
		refs.Blocked = append(refs.Blocked, err.Error())
		return refs
	}
	for _, r := range records {
		add(r.StageID, refCandidate)
		if !journals[r.JournalID] {
			refs.Blocked = append(refs.Blocked, "a prepared candidate belongs to a journal that was not named")
		}
	}
	return refs
}
