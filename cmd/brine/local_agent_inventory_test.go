package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/legacybroker"
	"github.com/umayr/brine/internal/secretbroker"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
)

func inventoryOf(stacks ...*store.Stack) localInventory {
	return localInventory{
		stacks:     func() ([]*store.Stack, []string, error) { return stacks, nil, nil },
		protected:  func(string) (bool, error) { return false, nil },
		containers: func(context.Context) ([]engine.ContainerInfo, error) { return nil, nil },
		confined:   func(context.Context, *store.Stack) (bool, error) { return false, nil },
	}
}

func TestInventoryNamesEachReasonAndNothingElse(t *testing.T) {
	in := inventoryOf(&store.Stack{Name: "plain"}, &store.Stack{Name: "brokered"}, &store.Stack{Name: "labelled", PklPath: "/data/stacks/labelled/compose.pkl"}, &store.Stack{Name: "reads-out"}, &store.Stack{Name: "remote", Host: "h1"})
	in.protected = func(s string) (bool, error) { return s == "brokered" || s == "remote", nil }
	in.containers = func(context.Context) ([]engine.ContainerInfo, error) {
		return []engine.ContainerInfo{
			{ID: "1", Name: "/labelled_web", Stack: "labelled", Labels: map[string]string{"dill.secret-enabled": "SECRET-VALUE", "dill.broker.scope": "SECRET-VALUE", "dill.stack": "labelled"}},
			{ID: "2", Name: "/plain_web", Stack: "plain", Labels: map[string]string{"dill.managed": "true", "dill.stack": "plain", "dill.service": "web"}},
		}, nil
	}
	in.confined = func(_ context.Context, s *store.Stack) (bool, error) { return s.Name == "reads-out", nil }
	var out bytes.Buffer
	if status := in.report(context.Background(), &out); status != inventoryFindings {
		t.Fatalf("status %d: %s", status, out.String())
	}
	got := out.String()
	for _, want := range []string{
		"brokered: refused: it uses the retired secret broker",
		"labelled: refused: container labelled_web carries dill.broker.scope, dill.secret-enabled",
		"reads-out: differs: its recipe reads outside its folder",
		"Fix: Migrate it off the broker, or remove it, from its Variables tab.",
		"Fix: Take it down from the stack page: Stop, Down and Teardown each offer a review that acknowledges those labels, and ask for the stack's name.",
		"Brine does not clean up the broker's registrations or any secret store, and a down is refused if the project has down hooks.",
		"Fix: Move the file it reads into the stack's folder",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	for _, not := range []string{"plain:", "remote:", "SECRET-VALUE", "nothing would change"} {
		if strings.Contains(got, not) {
			t.Errorf("unexpected %q in\n%s", not, got)
		}
	}
}

// The legacy secret gate's refusals that leave no label to see are listed too,
// each with its own reason and fix: a surviving strict-secret record, with no
// containers at all, and a container whose secret history is unknown.
func TestInventoryNamesTheLegacyGatesOtherRefusals(t *testing.T) {
	in := inventoryOf(&store.Stack{Name: "hd-sstate"}, &store.Stack{Name: "stray"}, &store.Stack{Name: "plain"})
	in.secretRecord = func(s string) (bool, error) { return s == "hd-sstate", nil }
	in.containers = func(context.Context) ([]engine.ContainerInfo, error) {
		return []engine.ContainerInfo{
			{ID: "1", Name: "/stray_web", Stack: "stray", Labels: map[string]string{"dill.stack": "stray"}},
			{ID: "2", Name: "/plain_web", Stack: "plain", Labels: map[string]string{"dill.managed": "true", "dill.stack": "plain", "dill.service": "web"}},
		}, nil
	}
	var out bytes.Buffer
	if status := in.report(context.Background(), &out); status != inventoryFindings {
		t.Fatalf("status %d: %s", status, out.String())
	}
	got := out.String()
	for _, want := range []string{
		"hd-sstate: refused: Brine's retired strict-secret state still records it as secret-enabled",
		"even with no containers. Fix: Brine offers no way to clear that record yet. Stop and Down still work.",
		"stray: refused: container stray_web is not labelled as one of its Dill services",
		"Fix: Find out what made container stray_web.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "plain:") {
		t.Errorf("a managed container was listed:\n%s", got)
	}
}

// A labelled stack that also has the retired record stays refused after its
// removal, so its fix is the record's.
func TestInventoryPointsALabelledStackWithARecordAtTheRecord(t *testing.T) {
	in := inventoryOf(&store.Stack{Name: "both"}, &store.Stack{Name: "labels-only"})
	in.secretRecord = func(s string) (bool, error) { return s == "both", nil }
	in.containers = func(context.Context) ([]engine.ContainerInfo, error) {
		return []engine.ContainerInfo{
			{ID: "1", Name: "/both_web", Stack: "both", Labels: map[string]string{"dill.secret-enabled": "1", "dill.stack": "both"}},
			{ID: "2", Name: "/labels-only_web", Stack: "labels-only", Labels: map[string]string{"dill.secret-enabled": "1", "dill.stack": "labels-only"}},
		}, nil
	}
	var out bytes.Buffer
	in.report(context.Background(), &out)
	lines := strings.Split(out.String(), "\n")
	var both, only string
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "both: refused: container both_web"):
			both = l
		case strings.HasPrefix(l, "labels-only: refused: container"):
			only = l
		}
	}
	if !strings.Contains(both, "stays after the removal") || strings.Contains(only, "stays after the removal") || !strings.Contains(only, "Take it down from the stack page") {
		t.Errorf("both: %q\nonly: %q\nall:\n%s", both, only, out.String())
	}
}

// When the stack's secret state cannot be read, that is what refuses the
// acknowledging review, so the labelled stack's fix says so, and a readable one's
// does not.
func TestInventoryNamesAnUnreadableSecretStateOnALabelledStack(t *testing.T) {
	for name, edit := range map[string]func(*localInventory){
		"record": func(in *localInventory) {
			in.secretRecord = func(string) (bool, error) { return false, errors.New("unreadable") }
		},
		"protected": func(in *localInventory) {
			in.protected = func(string) (bool, error) { return false, errors.New("unreadable") }
		},
	} {
		in := inventoryOf(&store.Stack{Name: "web"})
		edit(&in)
		in.containers = func(context.Context) ([]engine.ContainerInfo, error) {
			return []engine.ContainerInfo{{ID: "1", Name: "/web_web", Stack: "web", Labels: map[string]string{"dill.secret-enabled": "1", "dill.stack": "web"}}}, nil
		}
		var out bytes.Buffer
		if status := in.report(context.Background(), &out); status != inventoryIncomplete || !strings.Contains(out.String(), "cannot read this stack's secret state") {
			t.Errorf("%s: %d %s", name, status, out.String())
		}
	}
	in := inventoryOf(&store.Stack{Name: "web"})
	in.containers = func(context.Context) ([]engine.ContainerInfo, error) {
		return []engine.ContainerInfo{{ID: "1", Name: "/web_web", Stack: "web", Labels: map[string]string{"dill.secret-enabled": "1", "dill.stack": "web"}}}, nil
	}
	var out bytes.Buffer
	in.report(context.Background(), &out)
	if strings.Contains(out.String(), "cannot read this stack's secret state") {
		t.Errorf("readable: %s", out.String())
	}
}

func TestInventoryEmptyListSaysNothingWouldChange(t *testing.T) {
	var out bytes.Buffer
	if status := inventoryOf(&store.Stack{Name: "plain"}).report(context.Background(), &out); status != inventoryClear || strings.TrimSpace(out.String()) != "nothing would change" {
		t.Fatalf("got %q", out.String())
	}
}

func TestInventoryIsIncompleteWhenACheckCannotRun(t *testing.T) {
	for name, edit := range map[string]func(*localInventory){
		"engine": func(in *localInventory) {
			in.containers = func(context.Context) ([]engine.ContainerInfo, error) { return nil, errors.New("x") }
		},
		"broker": func(in *localInventory) { in.protected = func(string) (bool, error) { return false, errors.New("x") } },
		"secret record": func(in *localInventory) {
			in.secretRecord = func(string) (bool, error) { return false, errors.New("x") }
		},
		"recipe": func(in *localInventory) {
			in.confined = func(context.Context, *store.Stack) (bool, error) { return false, errors.New("x") }
		},
		"unreadable stack": func(in *localInventory) {
			in.stacks = func() ([]*store.Stack, []string, error) { return nil, []string{"broken"}, nil }
		},
		"stacks": func(in *localInventory) {
			in.stacks = func() ([]*store.Stack, []string, error) { return nil, nil, errors.New("x") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			in := inventoryOf(&store.Stack{Name: "plain"})
			edit(&in)
			var out bytes.Buffer
			if status := in.report(context.Background(), &out); status != inventoryIncomplete || strings.Contains(out.String(), "nothing would change") {
				t.Fatalf("status %d: %q", status, out.String())
			}
			// Incomplete wins over a finding.
			in.protected = func(string) (bool, error) { return true, nil }
			if name != "broker" {
				if status := in.report(context.Background(), &out); status != inventoryIncomplete {
					t.Fatalf("with a finding, status %d", status)
				}
			}
		})
	}
}

// Reading the data directory creates, changes and removes nothing, and a
// directory that does not exist stays missing.
func TestInventoryReadsTheDataDirectoryWithoutWriting(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	if _, err := store.OpenReadOnly(missing); err == nil {
		t.Fatal("a missing data directory opened")
	}
	if _, err := os.Lstat(missing); !os.IsNotExist(err) {
		t.Fatal("opening created the data directory")
	}
	data, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Create("demo", "config {}"); err != nil {
		t.Fatal(err)
	}
	// A provisioned broker state with a registration, as an upgraded Brine has.
	statePath := legacybroker.StatePath(data)
	if err = os.Mkdir(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = secretbroker.Provision(statePath); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(data, "broker-protected"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rw, err := secretbroker.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err = rw.Register(secretbroker.Scope{RegistrationID: "0123456789abcdef0123456789abcdef", StackName: "demo", TargetRegistration: "target"}, "operator"); err != nil {
		t.Fatal(err)
	}
	if err = rw.Close(); err != nil {
		t.Fatal(err)
	}
	// A directory that Brine left wider than private stays as it is.
	if err = os.Chmod(filepath.Join(data, "stacks"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := snapshotTree(t, data)
	ro, err := store.OpenReadOnly(data)
	if err != nil {
		t.Fatal(err)
	}
	if list, err := ro.List(); err != nil || len(list) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	state, err := legacybroker.OpenStateReadOnly(data, legacybroker.Open(data))
	if err != nil || state == nil {
		t.Fatalf("broker state: %v %v", state, err)
	}
	if protected, err := state.Protected("demo"); err != nil || !protected {
		t.Fatalf("protected %v, %v", protected, err)
	}
	state.Close()
	if after := snapshotTree(t, data); after != before {
		t.Fatalf("the data directory changed:\n%s\n%s", before, after)
	}
}

func snapshotTree(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		b.WriteString(rel + " " + info.Mode().String() + " " + info.ModTime().String() + "\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// The check is Pkl's own: a recipe that imports a file beside its folder is
// reported, one that stays inside is not, and neither leaves anything behind.
func TestInventoryConfinedCheckWithPkl(t *testing.T) {
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl is not installed")
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/umayr/dill").Output()
	if err != nil {
		t.Skipf("the Dill module is unavailable: %v", err)
	}
	schema, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), "dill.pkl"))
	if err != nil {
		t.Skip(err)
	}
	data := t.TempDir()
	st, err := store.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	recipe := func(image string) string {
		return "amends \"dill.pkl\"\nconfig {\n  name = \"demo\"\n  engine = \"docker\"\n  services { [\"web\"] { image = " + image + " } }\n}\n"
	}
	inside, err := st.Create("inside", recipe(`"nginx:alpine"`))
	if err != nil {
		t.Fatal(err)
	}
	reads, err := st.Create("reads", recipe(`import("../inside/compose.pkl").config.services["web"].image`))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*store.Stack{inside, reads} {
		if err := os.WriteFile(filepath.Join(filepath.Dir(s.PklPath), "dill.pkl"), schema, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cache := t.TempDir()
	check := confinedCheck(data, st, cache)
	ctx := context.Background()
	if outside, err := check(ctx, inside); err != nil || outside {
		t.Fatalf("a recipe inside its folder: %v %v", outside, err)
	}
	if outside, err := check(ctx, reads); err != nil || !outside {
		t.Fatalf("a recipe reading its neighbour: %v %v", outside, err)
	}
	if _, err := os.Lstat(filepath.Join(data, "config-variables")); !os.IsNotExist(err) {
		t.Fatal("the check made the variables folder")
	}
}

// A stack whose metadata cannot be read is named, not passed over, and the
// run is not an all-clear.
func TestInventoryNamesAStackItCannotRead(t *testing.T) {
	data := t.TempDir()
	st, err := store.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fine", "broken"} {
		if _, err = st.Create(name, "config {}"); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Remove(filepath.Join(data, "stacks", "broken", "meta.json")); err != nil {
		t.Fatal(err)
	}
	ro, err := store.OpenReadOnly(data)
	if err != nil {
		t.Fatal(err)
	}
	in := inventoryOf()
	in.stacks = ro.ListReadable
	var out bytes.Buffer
	status := in.report(context.Background(), &out)
	if status != inventoryIncomplete || !strings.Contains(out.String(), "could not check: stack broken, which cannot be read") || strings.Contains(out.String(), "nothing would change") {
		t.Fatalf("status %d: %q", status, out.String())
	}
}

// Variables that cannot be opened leave every recipe unchecked, not clear.
func TestInventoryConfinedCheckIsIncompleteWhenVariablesAreUnreadable(t *testing.T) {
	data := t.TempDir()
	st, err := store.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	stack, err := st.Create("demo", "config {}")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(data, "config-variables"), 0o755); err != nil { // wider than private
		t.Fatal(err)
	}
	if _, err = confinedCheck(data, st, t.TempDir())(context.Background(), stack); err == nil || !strings.Contains(err.Error(), "variables are unreadable") {
		t.Fatalf("got %v", err)
	}
}

// At startup the inventory is logged, a line a finding with its fix, and handed
// to the pages with when it was checked.
func TestStartupInventoryIsLoggedAndShown(t *testing.T) {
	in := inventoryOf(&store.Stack{Name: "reads-out"}, &store.Stack{Name: "plain"})
	in.confined = func(_ context.Context, s *store.Stack) (bool, error) { return s.Name == "reads-out", nil }
	in.containers = func(context.Context) ([]engine.ContainerInfo, error) { return nil, errors.New("SECRET-ENGINE-DETAIL") }
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	var noted *web.LocalInventory
	var logs []string
	finished := make(chan struct{})
	stop := startLocalInventory(context.Background(), in, nil, func(inv web.LocalInventory) { noted = &inv; close(finished) },
		func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }, func() time.Time { return at })
	<-finished
	stop()
	if noted == nil || !noted.Checked.Equal(at) || len(noted.Findings) != 1 || noted.Findings[0].Stack != "reads-out" || noted.Findings[0].Fix == "" || len(noted.Unchecked) != 1 {
		t.Fatalf("noted %+v", noted)
	}
	got := strings.Join(logs, "\n")
	for _, want := range []string{`stack "reads-out" differs: its recipe reads outside its folder`, "Fix: Move the file it reads", "could not check containers labelled for the broker"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "SECRET-ENGINE-DETAIL") || strings.Contains(got, "plain") {
		t.Errorf("unexpected in\n%s", got)
	}
}

// A clean inventory says so once in the log; one cut short by Brine stopping
// notes nothing.
func TestStartupInventoryCleanOrStopped(t *testing.T) {
	var logs []string
	logf := func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	noted := 0
	finished := make(chan struct{})
	stop := startLocalInventory(context.Background(), inventoryOf(&store.Stack{Name: "plain"}), nil, func(web.LocalInventory) { noted++; close(finished) }, logf, time.Now)
	<-finished
	stop()
	if noted != 1 || len(logs) != 1 || !strings.Contains(logs[0], "nothing is refused or handled differently") {
		t.Fatalf("noted %d, logs %q", noted, logs)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	logs, noted = nil, 0
	startLocalInventory(ctx, inventoryOf(&store.Stack{Name: "plain"}), nil, func(web.LocalInventory) { noted++ }, logf, time.Now)()
	if noted != 0 || len(logs) != 0 {
		t.Fatalf("stopped: noted %d, logs %q", noted, logs)
	}
}

// Leaving run on an error, with Brine's context still live, stops a slow look at
// once instead of waiting for it, notes nothing and still closes its sources.
func TestStartupInventoryStopsWhenBrineLeavesOnAnError(t *testing.T) {
	in := inventoryOf(&store.Stack{Name: "slow"})
	started := make(chan struct{})
	in.confined = func(ctx context.Context, _ *store.Stack) (bool, error) {
		close(started)
		<-ctx.Done() // a Pkl evaluation that takes minutes
		return false, ctx.Err()
	}
	closed, noted := 0, 0
	stop := startLocalInventory(context.Background(), in, func() { closed++ }, func(web.LocalInventory) { noted++ }, t.Logf, time.Now)
	<-started
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("leaving waited on the look")
	}
	if closed != 1 || noted != 0 {
		t.Fatalf("closed %d, noted %d", closed, noted)
	}
}

// The sources close once the look is over, not when Brine leaves.
func TestStartupInventoryClosesItsSourcesWhenDone(t *testing.T) {
	closed := make(chan struct{})
	stop := startLocalInventory(context.Background(), inventoryOf(&store.Stack{Name: "plain"}), func() { close(closed) }, func(web.LocalInventory) {}, t.Logf, time.Now)
	defer stop()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("sources still open after the look")
	}
}

// A container that keeps data in its stack's own folder is named, with the move
// that puts it where Brine's own agent now binds it; a bound project file, an
// empty folder and a mount outside the folder are not.
func TestInventoryNamesDataKeptInTheStacksOwnFolder(t *testing.T) {
	data := t.TempDir()
	root := filepath.Join(data, "stacks", "app")
	for _, dir := range []string{"pgdata", "empty"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "pgdata", "PG_VERSION"), []byte("16"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "acme.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "lib.pkl"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	stack := &store.Stack{Name: "app", PklPath: filepath.Join(root, "compose.pkl")}
	in := inventoryOf(stack)
	in.dataDir = data
	in.containers = func(context.Context) ([]engine.ContainerInfo, error) {
		return []engine.ContainerInfo{{ID: "1", Name: "/app_db", Stack: "app", Labels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "db"}}}, nil
	}
	in.bindSources = func(context.Context, string) ([]string, error) {
		return []string{filepath.Join(root, "pgdata"), filepath.Join(root, "empty"), filepath.Join(root, "acme.json"), filepath.Join(root, "lib.pkl"), "/etc/localtime"}, nil
	}
	var out bytes.Buffer
	if status := in.report(context.Background(), &out); status != inventoryFindings {
		t.Fatalf("status %d: %s", status, out.String())
	}
	got := out.String()
	home := filepath.Join(data, "local-agent", "stacks", "app")
	for _, want := range []string{
		"app: differs: container app_db keeps pgdata in the stack's own folder",
		"mkdir -p '" + home + "' && mv '" + filepath.Join(root, "pgdata") + "' '" + filepath.Join(home, "pgdata") + "'",
		"keeps acme.json in the stack's own folder",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	for _, not := range []string{"keeps empty", "keeps lib.pkl", "localtime"} {
		if strings.Contains(got, not) {
			t.Errorf("unexpected %q in\n%s", not, got)
		}
	}
}

// What the workspace keeps as source is not named: the container wrote the
// project's own copy, which is shipped as it is. A Git stack's folder is copied,
// not moved, and a file Git tracks is not named. A path that cannot be looked at
// leaves the inventory incomplete.
func TestInventoryDataInAStacksFolderIsCopiedWhenTheProjectHoldsIt(t *testing.T) {
	data := t.TempDir()
	run := func(dir string, args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	repo := filepath.Join(data, "stacks", "repo")
	if err := os.MkdirAll(filepath.Join(repo, "seed"), 0o700); err != nil {
		t.Fatal(err)
	}
	run(repo, "init", "-q")
	for p, c := range map[string]string{"tracked.conf": "t", "seed/.gitkeep": "", "untracked.json": "u"} {
		if err := os.WriteFile(filepath.Join(repo, p), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run(repo, "add", "tracked.conf", "seed/.gitkeep")
	if err := os.WriteFile(filepath.Join(repo, "seed", "rows"), []byte("r"), 0o600); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(data, "stacks", "ws")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "nginx.conf"), []byte("n"), 0o600); err != nil {
		t.Fatal(err)
	}
	in := inventoryOf(
		&store.Stack{Name: "repo", PklPath: filepath.Join(repo, "compose.pkl"), Git: &store.GitSource{URL: "https://example.invalid/r.git"}},
		&store.Stack{Name: "ws", PklPath: filepath.Join(work, "compose.pkl"), SourceFiles: []string{"nginx.conf"}},
	)
	in.dataDir = data
	in.containers = func(context.Context) ([]engine.ContainerInfo, error) {
		label := func(stack string) map[string]string {
			return map[string]string{"dill.managed": "true", "dill.stack": stack, "dill.service": "web"}
		}
		return []engine.ContainerInfo{{ID: "r", Name: "/repo_web", Stack: "repo", Labels: label("repo")}, {ID: "w", Name: "/ws_web", Stack: "ws", Labels: label("ws")}}, nil
	}
	in.bindSources = func(_ context.Context, id string) ([]string, error) {
		if id == "r" {
			return []string{filepath.Join(repo, "tracked.conf"), filepath.Join(repo, "untracked.json"), filepath.Join(repo, "seed")}, nil
		}
		return []string{filepath.Join(work, "nginx.conf")}, nil
	}
	var out bytes.Buffer
	if status := in.report(context.Background(), &out); status != inventoryFindings {
		t.Fatalf("status %d: %s", status, out.String())
	}
	got := out.String()
	home := filepath.Join(data, "local-agent", "stacks", "repo")
	for _, want := range []string{
		"&& cp -a '" + filepath.Join(repo, "seed") + "' '" + filepath.Join(home, "seed") + "'",
		"git -C '" + repo + "' clean -ndx -- 'seed'",
		"&& mv '" + filepath.Join(repo, "untracked.json") + "' '" + filepath.Join(home, "untracked.json") + "'",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	for _, not := range []string{"keeps tracked.conf", "keeps nginx.conf", "ws:"} {
		if strings.Contains(got, not) {
			t.Errorf("unexpected %q in\n%s", not, got)
		}
	}

	// A path that cannot be looked at is an unchecked part, not a clean result.
	if os.Getuid() == 0 {
		return
	}
	locked := filepath.Join(work, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0o700)
	in.bindSources = func(context.Context, string) ([]string, error) { return []string{filepath.Join(locked, "d")}, nil }
	out.Reset()
	if status := in.report(context.Background(), &out); status != inventoryIncomplete || !strings.Contains(out.String(), "could not check: whether locked/d of") {
		t.Fatalf("status %d: %s", status, out.String())
	}
}

// A folder a stack binds as a directory that holds files of the project and
// what a container wrote is not moved whole, which would take the project's
// files out of the source: only what the container keeps is named, with a move
// of each entry. A folder with only the project's files is not named at all.
func TestInventoryMovesOnlyWhatAContainerKeptInAFolderWithProjectFiles(t *testing.T) {
	data := t.TempDir()
	root := filepath.Join(data, "stacks", "app")
	for _, file := range []string{"conf/default.conf", "conf/written.txt", "conf/sites/a.conf", "conf/sites/cache/x.db", "only/p.conf"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, file)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, file), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stack := &store.Stack{Name: "app", PklPath: filepath.Join(root, "compose.pkl"), SourceFiles: []string{"conf/default.conf", "conf/sites/a.conf", "only/p.conf"}}
	in := inventoryOf(stack)
	in.dataDir = data
	in.containers = func(context.Context) ([]engine.ContainerInfo, error) {
		return []engine.ContainerInfo{{ID: "1", Name: "/app_web", Stack: "app", Labels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "web"}}}, nil
	}
	in.bindSources = func(context.Context, string) ([]string, error) {
		return []string{filepath.Join(root, "conf"), filepath.Join(root, "only")}, nil
	}
	var out bytes.Buffer
	if status := in.report(context.Background(), &out); status != inventoryFindings {
		t.Fatalf("status %d: %s", status, out.String())
	}
	got := out.String()
	home := filepath.Join(data, "local-agent", "stacks", "app")
	for _, want := range []string{
		"keeps conf in the stack's own folder",
		"mv '" + root + "/conf/written.txt' '" + home + "/conf/written.txt'",
		"mv '" + root + "/conf/sites/cache' '" + home + "/conf/sites/cache'",
		"stay where they are",
		"mkdir -p '" + home + "/conf' '" + home + "/conf/sites' && ",
		"cp -p '" + root + "/conf/default.conf' '" + home + "/conf/default.conf'",
		"cp -p '" + root + "/conf/sites/a.conf' '" + home + "/conf/sites/a.conf'",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Count(got, "mkdir -p") != 1 {
		t.Errorf("mkdir -p is printed more than once:\n%s", got)
	}
	for _, not := range []string{"mv '" + root + "/conf' ", "mv '" + root + "/conf/default.conf'", "mv '" + root + "/conf/sites/a.conf'", "keeps only"} {
		if strings.Contains(got, not) {
			t.Errorf("unexpected %q in\n%s", not, got)
		}
	}

	// Past the limit the move is explained, not listed.
	for i := range maxListedMoves + 1 {
		if err := os.WriteFile(filepath.Join(root, "conf", "c"+strings.Repeat("x", i)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	in.report(context.Background(), &out)
	if !strings.Contains(out.String(), "list them with ls -la") || strings.Contains(out.String(), "mv '"+root+"/conf/cxx") {
		t.Errorf("many entries:\n%s", out.String())
	}
}

// A folder that holds Pkl modules, with no recorded plain file, is the
// project's too: only what a container wrote is moved, and PklProject counts.
func TestInventoryKeepsPklModulesOfABoundFolder(t *testing.T) {
	data := t.TempDir()
	root := filepath.Join(data, "stacks", "app")
	for _, file := range []string{"lib/m.pkl", "lib/sub/PklProject", "lib/cache.db"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, file)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, file), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	in := inventoryOf(&store.Stack{Name: "app", PklPath: filepath.Join(root, "compose.pkl")})
	in.dataDir = data
	in.containers = func(context.Context) ([]engine.ContainerInfo, error) {
		return []engine.ContainerInfo{{ID: "1", Name: "/app_web", Stack: "app", Labels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "web"}}}, nil
	}
	in.bindSources = func(context.Context, string) ([]string, error) { return []string{filepath.Join(root, "lib")}, nil }
	var out bytes.Buffer
	in.report(context.Background(), &out)
	got := out.String()
	if !strings.Contains(got, "mv '"+root+"/lib/cache.db'") || strings.Contains(got, "mv '"+root+"/lib' ") || strings.Contains(got, "mv '"+root+"/lib/m.pkl'") || strings.Contains(got, "mv '"+root+"/lib/sub/PklProject'") || !strings.Contains(got, "cp -p '"+root+"/lib/m.pkl'") {
		t.Fatalf("\n%s", got)
	}
}

// The printed commands are run, not only read: after them the new folder holds
// what the container kept and the project's files, and the old folder keeps the
// project's files and loses only what the container kept.
func TestInventoryMixedFolderCommandsLeaveTheLayoutDillAccepts(t *testing.T) {
	data := t.TempDir()
	root := filepath.Join(data, "stacks", "app")
	for file, body := range map[string]string{"conf/default.conf": "listen 80;\n", "conf/written.txt": "kept", "conf/sites/a.conf": "a", "conf/sites/cache/x.db": "d"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, file)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, file), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stack := &store.Stack{Name: "app", PklPath: filepath.Join(root, "compose.pkl"), SourceFiles: []string{"conf/default.conf", "conf/sites/a.conf"}}
	in := inventoryOf(stack)
	in.dataDir = data
	in.containers = func(context.Context) ([]engine.ContainerInfo, error) {
		return []engine.ContainerInfo{{ID: "1", Name: "/app_web", Stack: "app", Labels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": "web"}}}, nil
	}
	in.bindSources = func(context.Context, string) ([]string, error) { return []string{filepath.Join(root, "conf")}, nil }
	var out bytes.Buffer
	in.report(context.Background(), &out)
	line := out.String()
	i := strings.Index(line, "mkdir -p")
	if i < 0 {
		t.Fatal(line)
	}
	command, _, _ := strings.Cut(line[i:], " (run it once")
	if out2, err := exec.Command("sh", "-c", command).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v %s", command, err, out2)
	}
	home := filepath.Join(data, "local-agent", "stacks", "app")
	for file, body := range map[string]string{"conf/default.conf": "listen 80;\n", "conf/written.txt": "kept", "conf/sites/a.conf": "a", "conf/sites/cache/x.db": "d"} {
		if got, err := os.ReadFile(filepath.Join(home, file)); err != nil || string(got) != body {
			t.Errorf("new %s: %q %v", file, got, err)
		}
	}
	for _, file := range []string{"conf/default.conf", "conf/sites/a.conf"} {
		if _, err := os.Stat(filepath.Join(root, file)); err != nil {
			t.Errorf("the project's %s was moved: %v", file, err)
		}
	}
	for _, file := range []string{"conf/written.txt", "conf/sites/cache"} {
		if _, err := os.Stat(filepath.Join(root, file)); !os.IsNotExist(err) {
			t.Errorf("%s was not moved", file)
		}
	}
}
