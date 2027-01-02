package hostdeploy

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// evaluating are the calls that evaluate a stack's source, or lead to one that
// does: in Brine, on the stack's host, and by the service's own operations. Seen
// is the field that says a person pressed Plan or Apply, listed where it is set.
//
// They are found by the type they are of, called or only named. Not seen are a
// call by reflection, and another function of its own package that evaluates under
// a name not among these: what it uses itself is listed instead.
var evaluating = strings.Fields(`Validate ValidateContent ValidateFiles CheckFiles Copy copy Jobs CheckLive CheckDraft ConfinedSecrets evaluate
	Plan Apply PlanDraft SecretRequirements SurveyMove CheckMoveTarget upload
	Automate ApplyReviewed AskUnknown Requirements TypeSecret RewriteSecrets DriftPlan Confined
	Seen`)

// evaluators is every function that calls one of them, and what it does while an
// agent's source is held. The rule is above ErrAgentSource. A new caller has to
// be written here, so that whoever adds it chooses.
var evaluators = map[string]string{
	// A person's own Plan and Apply, the only ones that set Seen.
	"deploys.Service.Review": "evaluates it; a stop or down of all of the stack goes by its labels",
	"deploys.Service.Apply":  "evaluates it",
	// A wait is a person's choice for a plan they saw, held to what their Apply
	// is, when it is made and when it is sent.
	"deploys.Service.WaitForJobs":  "evaluates nothing new: it marks a review, after the checks of Apply",
	"deploys.Service.applyWaiting": "calls Apply, as the person who chose to wait",
	"deploys.Service.dueRuns":      "asks the host for jobs, and evaluates nothing",
	// The clock of the job schedules, which reads what was last deployed.
	"deploys.Service.readSchedules": "asks the host for jobs, and evaluates nothing",
	"deploys.Service.tryDue":        "asks the host for jobs, and evaluates nothing",
	"deploys.Service.trySaves":      "asks the host for jobs, and evaluates nothing",
	"web.deployPages.hostApply":     "calls it",

	// Automation, tokens and the buttons without a review.
	"hostdeploy.Service.Automate":          refused + ", but for a recover and a deletion by typed name, which take nothing of the source",
	"hostdeploy.Service.AskUnknown":        refused,
	"deploys.Service.Plan":                 refused + ": a trigger or a token",
	"deploys.Service.automate":             refused + ": a trigger, a schedule, a token, one container's button, and what Brine starts by itself; a recover takes nothing of the source",
	"deploys.Service.unattended":           refused,
	"server.webhookDispatcher.executeHost": refused,
	"deploys.Service.GoBack":               refused,
	"deploys.Service.Restore":              refused,
	"deploys.Service.Accept":               refused,
	"deploys.Service.Discover":             refused + ", for a person too: it pulls before its plan is seen",
	"deploys.Service.PlanUpdate":           refused,
	"deploys.Service.ApplyUpdate":          refused,
	"api.stackHandler.hostPlan":            refused,

	// Routines, for a person too: nobody sees the plan on the stack's page. A
	// scheduled item is queued as a trigger of the stack.
	"routines.worker.plan":         refused,
	"routines.worker.attended":     refused,
	"web.routineAPI.routinePlan":   refused,
	"web.routinePages.plan":        refused,
	"deploys.Service.planSeen":     refused + ", for an update too",
	"deploys.Service.PlanStart":    refused + ", for Bring back of a stack that ran in part",
	"deploys.Service.applyPlanned": refused + ", for a routine's step and the API",

	// Brine's own checks, some of which a page starts by itself.
	"api.stackHandler.validate":      unevaluated,
	"web.editorPages.validateCopy":   unevaluated,
	"web.repositoryPages.draftCopy":  unevaluated + "; it holds the stack's pending change too, which a person typed",
	"web.editorPages.stackLiveCheck": unevaluated,
	"web.Handler.recipeJobs":         unevaluated,
	"web.stackPages.fileUses":        "evaluates nothing: Runner.Copy refuses it, and the Compose tab leaves the line out",
	"deploys.Service.checkSource":    "evaluates nothing; Service.upload refuses it if an agent writes just then",

	// A push, which saves only where a save is not refused.
	"web.clonePages.takePush":   refused + ": it asks before it evaluates the pushed files",
	"web.clonePages.planPushed": refused + ": the plan of a token",
	"dill.Runner.ValidateFiles": "evaluates the files of a push, which takePush lets through",
	// A diff, which plans the files sent with it and saves none.
	"web.diffPages.diff":     refused + ": it asks before it evaluates the sent files",
	"dill.Runner.CheckFiles": "evaluates the files of a push or a diff, which each lets through",

	// A person's proposal editor, which asks only which names may be written.
	"web.accountPages.proposeView": "evaluates nothing: drafts.CheckFiles reads names",

	// Secret files, which a stack needs before a person can plan it.
	"web.secretPages.typedSecret":         confined,
	"web.catalogPages.writeSecret":        confined + "; it is for a catalog app's new stack, or its newer recipe, which is refused while an agent's source is held",
	"deploys.Service.DeclaredSecrets":     confined,
	"deploys.Service.TypeSecret":          confined,
	"hostdeploy.Service.requirements":     confined,
	"hostdeploy.Service.heldRequirements": confined,
	"deploys.Service.confined":            confined,
	"deploys.New":                         "gives the service confined",
	"hostdeploy.Service.RewriteSecrets":   lastDeploy,
	"deploys.Service.RewriteSecrets":      lastDeploy,
	"server.Server.rewriteSecrets":        lastDeploy,

	// A stack whose source is held is not moved.
	"hostdeploy.Service.SurveyMove":      refused + ": planUpload asks",
	"hostdeploy.Service.CheckMoveTarget": refused + ": planUpload asks",
	"deploys.MoveWork.Survey":            refused + ": planUpload asks",
	"deploys.MoveWork.Check":             refused + ": planUpload asks",
	"deploys.MoveWork.Down":              "evaluates it; a person typed the stack's name, and the down goes by its labels while the source is held",

	// What runs, by the files it was deployed from.
	"deploys.Service.checkDrift": "plans the files of the last deploy that succeeded",

	// A draft, before it is anybody's source.
	"agents.(declarations)":       draft,
	"agents.Server.Mount":         draft,
	"agents.Service.check":        draft,
	"agents.Service.plan":         draft,
	"hostdeploy.sendDraft":        draft,
	"dill.Runner.CheckDraft":      draft,
	"agenthost.Service.PlanDraft": draft,

	// What the above go through. Runner.Copy and Service.upload ask whether the
	// source is held, so a caller that forgot to is refused.
	"dill.Runner.Copy":                        "refuses it",
	"dill.Runner.Jobs":                        "goes through Runner.Copy",
	"dill.Runner.validate":                    "goes through Runner.Copy",
	"dill.Copy.Validate":                      "evaluates a copy that Runner.Copy gave",
	"dill.Copy.CheckLive":                     "evaluates a copy that Runner.Copy gave",
	"dill.Copy.Uses":                          "evaluates a copy that Runner.Copy gave",
	"dill.Copy.evaluate":                      "evaluates a copy that Runner.Copy gave, or confined",
	"dill.Runner.ConfinedSecrets":             confined,
	"dill.Runner.Shared":                      "lists what it imports and evaluates nothing",
	"hostdeploy.Service.planUpload":           "goes through Service.upload",
	"hostdeploy.Service.plan":                 "names a project that Service.upload sent, or none",
	"hostdeploy.secretRequirements":           "names a project that Service.upload sent",
	"hostdeploy.Service.send":                 "sends what Service.Apply let through",
	"hostdeploy.Service.drive":                "sends what Service.Apply let through",
	"hostdeploy.Service.askUnknown":           "asks after an apply, of the project it was of",
	"agenthost.Service.Plan":                  "the host's side of a request that Brine let through",
	"agenthost.Service.Apply":                 "the host's side of a request that Brine let through",
	"agenthost.Service.unseenRefusal":         "the host's side of a request that Brine let through",
	"agenthost.Service.SecretRequirements":    "the host's side of a request that Brine let through",
	"agenthost.Service.SurveyMove":            "the host's side of a request that Brine let through",
	"agenthost.Service.CheckMoveTarget":       "the host's side of a request that Brine let through",
	"agenthost.Service.ListJobs":              lastDeploy,
	"api.stackHandler.jobs":                   "asks the host, which takes the list of the last deploy that succeeded and evaluates nothing",
	"web.deployedJobs.Jobs":                   lastDeploy,
	"web.backupPages.jobResult":               lastDeploy,
	"web.jobPages.find":                       lastDeploy,
	"web.jobPages.tab":                        lastDeploy,
	"cmd/brine-fixture.fixtureAgent.Apply":    "the browser tests' host",
	"cmd/brine-fixture-hosts.fixtureRoutines": "the browser tests' routines, whose work is synthetic",

	"cmd/brine-fixture-hosts.fakeDoes.Maintain": "the browser tests' Stop all, whose work is synthetic",
}

const (
	refused     = "is refused"
	unevaluated = "says that it is held and evaluates nothing"
	confined    = "evaluates it in Brine with stand-ins for its variables"
	lastDeploy  = "takes the list of the last deploy that succeeded and evaluates nothing"
	draft       = "evaluates the draft, whether its stack is held or not"
)

func TestEveryEvaluatorSaysWhatItDoesWhileHeld(t *testing.T) {
	t.Parallel()
	brine := &brineTypes{root: "../..", fset: token.NewFileSet(), done: map[string]*typedPackage{}}
	found := map[string][]string{}
	for _, dir := range []string{"internal", "cmd"} {
		if err := filepath.WalkDir(filepath.Join(brine.root, dir), func(folder string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.IsDir() || entry.Name() == "agentapi" { // generated
				return err
			}
			name, err := filepath.Rel(brine.root, folder)
			if err != nil {
				return err
			}
			p, err := brine.load(module + filepath.ToSlash(name))
			if err != nil {
				return err
			}
			for _, file := range p.files {
				for _, decl := range file.Decls {
					if uses := p.evaluating(decl); len(uses) > 0 {
						of := strings.TrimPrefix(filepath.ToSlash(name), "internal/") + "." + declName(decl)
						found[of] = append(found[of], uses...)
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if evaluators[name] == "" {
			t.Errorf("%s uses %s: say in evaluators what it does while an agent's source is held", name, strings.Join(found[name], ", "))
		}
	}
	for name := range evaluators {
		if found[name] == nil {
			t.Errorf("%s evaluates nothing any more", name)
		}
	}
	all := slices.Concat(slices.Collect(maps.Values(found))...)
	for _, name := range evaluating {
		if !slices.Contains(all, name) && name != "ValidateContent" { // only tests call that
			t.Errorf("nothing uses %s: if it has another name now, write that in evaluating", name)
		}
	}
}

// However a caller names its receiver, and whether it calls or passes on, it is
// found; a field of the same name is not one.
func TestEvaluatorsAreFoundByType(t *testing.T) {
	t.Parallel()
	brine := &brineTypes{root: "../..", fset: token.NewFileSet(), done: map[string]*typedPackage{}}
	file, err := parser.ParseFile(brine.fset, "x.go", `package x
import (
	"io"
	"maps"
	"example.test/other"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/webhooks"
)
func call(d *dill.Copy) { d.Validate(nil, nil) }
func value(r *dill.Runner) any { return r.Jobs }
func expression() any { return (*hostdeploy.Service).Plan }
func inferred(s *hostdeploy.Service) { d := s; for range 1 { f := d.Automate; _ = f } }
func unknown(x other.Thing) { x.Plan() }
func seen() any { return hostdeploy.PlanInput{Seen: true} }
func field(d *hostdeploy.Record) any { return d.Plan }
func trigger(d webhooks.TriggerDispatcher) { d.Validate(nil, webhooks.Trigger{}) }
func library() { io.Copy(nil, nil); maps.Copy(map[int]int{}, nil) }
`, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	p := &typedPackage{files: []*ast.File{file}, info: types.Info{Uses: map[*ast.Ident]types.Object{}}}
	brine.check("x", p)
	got := map[string]string{}
	for _, decl := range file.Decls {
		if uses := p.evaluating(decl); len(uses) > 0 {
			got[declName(decl)] = strings.Join(uses, " ")
		}
	}
	want := map[string]string{"call": "Validate", "value": "Jobs", "expression": "Plan", "inferred": "Automate", "unknown": "Plan", "seen": "Seen"}
	if !maps.Equal(got, want) {
		t.Errorf("found %v, want %v", got, want)
	}
}

const module = "github.com/umayr/brine/"

// brineTypes finds the types of Brine's own packages from their files, those for
// every system at once. Anybody else's package is empty to it, and the errors that
// gives are ignored: what they leave without a type counts as evaluating.
type brineTypes struct {
	root string
	fset *token.FileSet
	done map[string]*typedPackage
}

type typedPackage struct {
	files []*ast.File
	types *types.Package
	info  types.Info
}

func (b *brineTypes) Import(name string) (*types.Package, error) {
	if strings.HasPrefix(name, module+"internal/") || name == module+"dill/host" {
		p, err := b.load(name)
		if err != nil {
			return nil, err
		}
		return p.types, nil
	}
	empty := types.NewPackage(name, path.Base(name))
	empty.MarkComplete()
	return empty, nil
}

func (b *brineTypes) load(name string) (*typedPackage, error) {
	if p := b.done[name]; p != nil {
		return p, nil
	}
	folder := filepath.Join(b.root, strings.TrimPrefix(name, module))
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, err
	}
	p := &typedPackage{info: types.Info{Uses: map[*ast.Ident]types.Object{}}}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".go" || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(b.fset, filepath.Join(folder, e.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		p.files = append(p.files, file)
	}
	b.check(name, p)
	b.done[name] = p
	return p, nil
}

func (b *brineTypes) check(name string, p *typedPackage) {
	config := types.Config{Importer: b, Error: func(error) {}}
	p.types, _ = config.Check(name, b.fset, p.files, &p.info)
}

// evaluating is what decl uses of the names in evaluating: called, or only
// named, to be called by somebody else.
func (p *typedPackage) evaluating(decl ast.Decl) (uses []string) {
	add := func(name string) {
		if !slices.Contains(uses, name) {
			uses = append(uses, name)
		}
	}
	setsSeen := func(id *ast.Ident) {
		if of := p.info.Uses[id]; id.Name == "Seen" && (of == nil || of.Pkg() != nil && of.Pkg().Path() == module+"internal/hostdeploy") {
			add("Seen")
		}
	}
	ast.Inspect(decl, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if n.Sel.Name != "Seen" && slices.Contains(evaluating, n.Sel.Name) && p.runs(n) {
				add(n.Sel.Name)
			}
		case *ast.KeyValueExpr:
			if key, ok := n.Key.(*ast.Ident); ok {
				setsSeen(key)
			}
		case *ast.AssignStmt:
			for _, to := range n.Lhs {
				if to, ok := to.(*ast.SelectorExpr); ok {
					setsSeen(to.Sel)
				}
			}
		}
		return true
	})
	return uses
}

// runs reports whether n is a function of Brine or of Dill, or may be one, and
// not a field that holds a plan, say, or what validates settings and triggers.
func (p *typedPackage) runs(n *ast.SelectorExpr) bool {
	if x, ok := n.X.(*ast.Ident); ok {
		if of, ok := p.info.Uses[x].(*types.PkgName); ok && !strings.HasPrefix(of.Imported().Path(), module) {
			return false
		}
	}
	of := p.info.Uses[n.Sel]
	if of == nil || of.Pkg() == nil {
		return true
	}
	if n.Sel.Name == "Validate" && slices.Contains([]string{module + "internal/config", module + "internal/webhooks", module + "internal/server"}, of.Pkg().Path()) {
		return false
	}
	_, function := of.Type().Underlying().(*types.Signature)
	return function
}

func declName(decl ast.Decl) string {
	f, ok := decl.(*ast.FuncDecl)
	if !ok {
		return "(declarations)"
	}
	if f.Recv == nil {
		return f.Name.Name
	}
	of := f.Recv.List[0].Type
	if star, ok := of.(*ast.StarExpr); ok {
		of = star.X
	}
	if name, ok := of.(*ast.Ident); ok {
		return name.Name + "." + f.Name.Name
	}
	return f.Name.Name
}
