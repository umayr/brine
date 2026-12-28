package hostdeploy

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func diskImage(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// diskAgent answers the disk calls of a host; every unused image it names is
// free of what the host itself keeps.
type diskAgent struct {
	agentapi.HostServiceClient
	describe *agentapi.DescribeResponse
	images   []string
	removed  []string
	fail     error
	// during runs while an image is being removed.
	during  func()
	outcome agentapi.ImageRemoval
	reason  string
}

func (a *diskAgent) Client(string) (agentapi.HostServiceClient, error) { return a, nil }

func (a *diskAgent) Describe(context.Context, *agentapi.DescribeRequest, ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	return a.describe, nil
}

func (a *diskAgent) GetDiskUsage(context.Context, *agentapi.GetDiskUsageRequest, ...grpc.CallOption) (*agentapi.GetDiskUsageResponse, error) {
	out := &agentapi.GetDiskUsageResponse{ObservedAt: timestamppb.Now(), EngineId: "e1"}
	for _, c := range a.images {
		out.DiskImages = append(out.DiskImages, &agentapi.DiskImage{Id: diskImage(c), SizeBytes: 10})
	}
	return out, nil
}

func (a *diskAgent) RemoveUnusedImage(_ context.Context, r *agentapi.RemoveUnusedImageRequest, _ ...grpc.CallOption) (*agentapi.RemoveUnusedImageResponse, error) {
	if a.fail != nil {
		return nil, a.fail
	}
	a.removed = append(a.removed, r.GetId())
	if a.during != nil {
		a.during()
	}
	return &agentapi.RemoveUnusedImageResponse{Outcome: cmp.Or(a.outcome, agentapi.ImageRemoval_IMAGE_REMOVAL_REMOVED), Reason: a.reason}, nil
}

// diskRecords saves one record per image letter: a success, one without an
// answer, a fresh and an old review, a failure, one of a deleted stack and one
// of another engine.
func diskRecords(t *testing.T, s *Service) {
	t.Helper()
	save := func(n int, stack, engine string, state State, outcome Outcome, image string, age time.Duration) {
		t.Helper()
		plan, err := protojson.Marshal(&agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{{Id: diskImage(image), Services: []string{"web"}}}}})
		if err != nil {
			t.Fatal(err)
		}
		result, err := protojson.Marshal(&agentapi.DeployResult{Resources: []*agentapi.ResourceResult{
			{Resource: &agentapi.DeployResource{Kind: "container", Service: "web"}, State: "done", ImageId: diskImage(image)},
		}})
		if err != nil {
			t.Fatal(err)
		}
		r := &Record{RequestID: strings.Repeat("0", 31) + string(rune('0'+n)), Stack: stack, StackID: store.StackID(stack), Host: "h", EngineID: engine,
			CreatedAt: time.Now().Add(-age), State: state, Outcome: outcome, Plan: plan, Result: result}
		if state == StateReviewed {
			r.Result = nil
		}
		testutil.OK(t, s.Store.Save(r))
	}
	save(1, "app", "e1", StateRecorded, OutcomeSucceeded, "1", time.Hour)
	save(2, "app", "e1", StateSending, "", "2", time.Hour)
	save(3, "app", "e1", StateReviewed, "", "3", time.Hour)
	save(4, "app", "e1", StateReviewed, "", "4", 48*time.Hour)
	save(5, "app", "e1", StateRecorded, OutcomeFailed, "5", time.Hour)
	save(6, "gone", "e1", StateRecorded, OutcomeSucceeded, "6", time.Hour)
	save(7, "app", "e2", StateRecorded, OutcomeSucceeded, "7", time.Hour)
}

func diskRig(t *testing.T) (*Service, *diskAgent, string) {
	t.Helper()
	agent := &diskAgent{
		describe: &agentapi.DescribeResponse{Access: agentapi.Access_ACCESS_DEPLOY, Engine: &agentapi.EngineInfo{Id: "e1"}},
		images:   []string{"1", "2", "3", "4", "5", "6", "7"},
	}
	dir := filepath.Join(t.TempDir(), "records")
	s := Bare(t, agent, NewStore(dir), nil)
	s.Known = func(stack store.StackID) (*store.Stack, error) {
		if stack == "gone" {
			return nil, store.ErrStackNotFound
		}
		return testStack(stack, time.Time{}), nil
	}
	diskRecords(t, s)
	testutil.OK(t, s.StackDeleted("gone"))
	return s, agent, dir
}

func ids(images []UnusedImage) (out []string) {
	for _, i := range images {
		out = append(out, i.ID[7:8])
	}
	slices.Sort(out)
	return out
}

func images(letters ...string) (out []string) {
	for _, c := range letters {
		out = append(out, diskImage(c))
	}
	return out
}

func look(t *testing.T, s *Service) *DiskUsage {
	t.Helper()
	usage, err := s.DiskUsage(t.Context(), "h")
	if err != nil {
		t.Fatal(err)
	}
	return usage
}

func TestDiskKeepsWhatRecordsStillNeed(t *testing.T) {
	t.Parallel()
	s, agent, _ := diskRig(t)
	usage := look(t, s)
	ours, others := usage.Removable()
	// 5's deploy failed after the last success. 6 is of a stack deleted here, and
	// 7 ran only on another engine: here it is nobody's.
	if !slices.Equal(ids(ours), []string{"4", "6"}) || !slices.Equal(ids(others), []string{"7"}) || !slices.Equal(ids(usage.Kept()), []string{"1", "2", "3", "5"}) {
		t.Fatal(ids(ours), ids(others), ids(usage.Kept()))
	}

	// One the list did not offer is refused, with everything chosen beside it.
	if _, err := s.RemoveImages(t.Context(), "h", usage.Review, images("4", "1")); !errors.Is(err, ErrReviewGone) || len(agent.removed) != 0 {
		t.Fatal(err, agent.removed)
	}
	removal, err := s.RemoveImages(t.Context(), "h", look(t, s).Review, images("4", "6"))
	if err != nil {
		t.Fatal(err)
	}
	if n, size := removal.Totals(); n != 2 || size != 20 || !slices.Equal(agent.removed, images("4", "6")) {
		t.Fatal(n, size, agent.removed)
	}
	last, err := s.Store.LastRemoval("h")
	if err != nil || len(last.Images) != 2 || last.Images[0].Outcome != ImageRemoved {
		t.Fatal(last, err)
	}
	if _, err := s.Store.Summary(); err != nil {
		t.Fatal("the removal record broke the store", err)
	}
}

// Records whose stack Brine cannot find say nothing about what may go.
func TestDiskOffersNothingWithoutARecordsStack(t *testing.T) {
	t.Parallel()
	s, _, _ := diskRig(t)
	s.Known = func(store.StackID) (*store.Stack, error) { return nil, store.ErrStackNotFound }
	usage := look(t, s)
	if ours, others := usage.Removable(); ours != nil || others != nil || usage.Review != "" || !strings.Contains(usage.NothingRemovable, "stack app") {
		t.Fatal("offered without the stacks", usage)
	}
}

// What must be kept is read again before each image.
func TestDiskRemovalStops(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		set func(*Service, *diskAgent)
		why string
	}{
		"a plan made meanwhile": {func(s *Service, a *diskAgent) {
			a.during = func() {
				a.during = nil
				diskRecords(t, s)
			}
		}, "look again"},
		"a stack changed meanwhile": {func(s *Service, a *diskAgent) {
			state := "before"
			s.StackState = func() (string, error) { return state, nil }
			a.during = func() { state = "after" }
		}, "look again"},
		"a deploy started": {func(_ *Service, a *diskAgent) {
			a.outcome, a.reason = agentapi.ImageRemoval_IMAGE_REMOVAL_STOPPED, "a deploy started"
		}, "a deploy started"},
	} {
		t.Run(name, func(t *testing.T) {
			s, agent, _ := diskRig(t)
			test.set(s, agent)
			usage := look(t, s)
			removal, err := s.RemoveImages(t.Context(), "h", usage.Review, images("4", "6", "7"))
			if err != nil || len(agent.removed) != 1 {
				t.Fatal(err, agent.removed)
			}
			for _, i := range removal.Images[1:] {
				if i.Outcome != ImageKept || !strings.Contains(i.Reason, test.why) {
					t.Fatal(i)
				}
			}
		})
	}
}

// A review is of one host, serves once and ends.
func TestDiskReview(t *testing.T) {
	t.Parallel()
	s, agent, _ := diskRig(t)
	gone := func(host, review string) {
		t.Helper()
		if _, err := s.RemoveImages(t.Context(), host, review, images("4")); !errors.Is(err, ErrReviewGone) {
			t.Fatal(err)
		}
	}
	review := look(t, s).Review
	gone("h", "")
	gone("h", "made-up")
	gone("other", review)
	if _, err := s.RemoveImages(t.Context(), "h", review, images("4")); err != nil {
		t.Fatal(err)
	}
	gone("h", review)
	review = look(t, s).Review
	now := s.Store.now
	s.Store.now = func() time.Time { return now().Add(reviewLasts + time.Second) }
	gone("h", review)
	if len(agent.removed) != 1 {
		t.Fatal(agent.removed)
	}
}

func TestDiskRemovalRefuses(t *testing.T) {
	t.Parallel()
	broken := func(dir string) {
		testutil.Write(t, filepath.Join(dir, "app", strings.Repeat("f", 32)+".json"), "{")
	}
	for name, test := range map[string]struct {
		set  func(*diskAgent)
		want error
	}{
		"a read-only agent": {func(a *diskAgent) { a.describe.Access = agentapi.Access_ACCESS_READ_ONLY }, ErrReadOnlyHost},
	} {
		t.Run(name, func(t *testing.T) {
			s, agent, _ := diskRig(t)
			review := look(t, s).Review
			test.set(agent)
			removal, err := s.RemoveImages(t.Context(), "h", review, images("4"))
			if !errors.Is(err, test.want) || removal != nil || len(agent.removed) != 0 {
				t.Fatal(removal, err, agent.removed)
			}
		})
	}
	s, agent, dir := diskRig(t)
	for _, bad := range [][]string{nil, make([]string, maxRemoval+1)} {
		if _, err := s.RemoveImages(t.Context(), "h", "r", bad); !errors.Is(err, ErrImageSelection) {
			t.Fatal(err)
		}
	}
	agent.fail = errors.New("synthetic-host-text")
	removal, err := s.RemoveImages(t.Context(), "h", look(t, s).Review, images("4"))
	if err != nil || removal.Images[0].Outcome != ImageUnknown || strings.Contains(removal.Images[0].Reason, "synthetic") {
		t.Fatal(removal, err)
	}
	agent.fail = nil
	// A record that stops being readable keeps everything.
	review := look(t, s).Review
	broken(dir)
	removal, err = s.RemoveImages(t.Context(), "h", review, images("4"))
	if err != nil || removal.Images[0].Outcome != ImageKept || len(agent.removed) != 0 {
		t.Fatal(removal, err, agent.removed)
	}
	usage := look(t, s)
	if ours, others := usage.Removable(); usage.NothingRemovable == "" || ours != nil || others != nil {
		t.Fatal("offered without knowing what is kept", usage)
	}
}

// Deleting a stack whose data cannot be read ends its records only where nothing
// of them is open. Else no image is removed, and the reason says what to do.
func TestRecordsOfADeletedUnreadableStack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		record  func(t *testing.T, s *Service, one Record)
		dropped bool
	}{
		"nothing open": {func(*testing.T, *Service, Record) {}, true},
		"one open": {func(t *testing.T, s *Service, one Record) {
			one.RequestID, one.State, one.Outcome = "0000000000000000000000000000000a", StateSending, ""
			testutil.OK(t, s.Store.Save(&one))
		}, false},
		"one that cannot be read": {func(t *testing.T, s *Service, one Record) {
			testutil.OK(t, os.WriteFile(filepath.Join(s.Store.dir, "web", "0000000000000000000000000000000a.json"), []byte("{"), 0o600))
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, _ := diskRig(t)
			data := t.TempDir()
			stacks, err := testutil.NewFSStore(data)
			testutil.OK(t, err)
			testutil.Create(t, stacks, "app", "// app\n")
			testutil.Create(t, stacks, "web", "// web\n")
			s.Known = stacks.Get
			records, err := s.Store.List("app")
			testutil.OK(t, err)
			one := *records[slices.IndexFunc(records, func(r *Record) bool { return r.Outcome == OutcomeSucceeded })]
			one.RequestID, one.Stack, one.StackID = "00000000000000000000000000000009", "web", "web"
			testutil.OK(t, s.Store.Save(&one))
			tc.record(t, s, one)

			testutil.OK(t, os.WriteFile(filepath.Join(data, "stacks", "web", "meta.json"), []byte("{"), 0o600))
			testutil.OK(t, stacks.DeleteUnreadable("web"))
			if err := s.UnreadableStackDeleted("web"); (err == nil) != tc.dropped {
				t.Fatal(err)
			}
			stacks.SetNewID(func(string) store.StackID { return "_0123456789abcdef0123456789abcdef" })
			testutil.Create(t, stacks, "web", "// web\n")
			why := look(t, s).NothingRemovable
			if tc.dropped != (why == "") || !tc.dropped && !strings.Contains(why, "delete host-deploys/web in Brine's data folder") {
				t.Errorf("why no image can be removed: %q", why)
			}
		})
	}
}
