package deploys

import (
	"slices"
	"testing"
	"time"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/testutil"
)

// A plan keeps the files it reads, also for a caller that has the stack for its
// run, and does not wait for one that is being saved.
func TestAPlanKeepsWhatItReads(t *testing.T) {
	t.Parallel()
	locks := dill.New()
	r := newRig(t, func(d *Deps) { d.Dill = locks })
	plan := func() time.Duration {
		t.Helper()
		start := time.Now()
		_, err := r.Plan(t.Context(), "web", "admin", hostdeploy.ActionUp)
		testutil.OK(t, err)
		return time.Since(start)
	}
	running, err := locks.RunStackContext(t.Context(), "web")
	testutil.OK(t, err)
	plan()
	if got := r.saves(t); !slices.Equal(got, []string{"outside"}) {
		t.Fatal(got)
	}
	plan()
	running()
	testutil.OK(t, r.stacks.WriteFile("web", "compose.pkl", "amends \"y\"\n"))
	saving := locks.LockStack("web")
	defer saving()
	if took := plan(); took > 4*time.Second {
		t.Fatal("a plan waited", took)
	}
	if got := r.saves(t); len(got) != 1 {
		t.Fatal(got)
	}
}
