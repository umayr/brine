package hostdeploy

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// evaluating are the calls that evaluate a stack's source, or lead to one that
// does: in Brine, on the stack's host, and by the service's own operations. Seen
// is the field that says a person pressed Plan or Apply, listed where it is set.
var evaluating = strings.Fields(`Validate ValidateContent Copy copy Jobs CheckLive CheckDraft ConfinedSecrets evaluate
	Plan Apply PlanDraft SecretRequirements upload
	Automate ApplyReviewedUpdate AskUnknown Requirements TypeSecret RewriteSecrets DriftPlan Confined
	Seen`)

// evaluators is every function that calls one of them, and what it does while an
// agent's source is held. The rule is above ErrAgentSource. A new caller has to
// be written here, so that whoever adds it chooses.
var evaluators = map[string]string{
	// A person's own Plan and Apply, the only ones that set Seen.
	"web.Handler.hostPlan":  "evaluates it; a stop or down of all of the stack goes by its labels",
	"web.Handler.hostApply": "evaluates it",

	// Automation, tokens and the buttons without a review.
	"hostdeploy.Service.Automate":          refused + ", but for a recover and a deletion by typed name, which take nothing of the source",
	"hostdeploy.Service.AskUnknown":        refused,
	"web.Handler.automate":                 refused + ": trigger, schedule, token, plan of either, and one container's button",
	"web.Handler.AutomateUnattendedDeploy": refused,
	"web.Handler.AutomateUnattendedUpdate": refused,
	"web.Handler.AutomateHostUp":           refused,
	"web.Handler.AutomateHostJob":          refused,
	"web.Handler.AutomateHostBackup":       refused,
	"web.Handler.AutomateHostGoBack":       refused,
	"web.Handler.AutomateHostRestore":      refused,
	"web.Handler.AutomateHostAccept":       refused,
	"web.Handler.AutomateHostRecover":      "takes nothing of the source",
	"web.Handler.updateDiscover":           refused + ", for a person too: it pulls before its plan is seen",
	"web.Handler.updatePlan":               refused,
	"web.Handler.hostUpdatePlan":           refused,
	"web.Handler.ApplyUpdate":              refused,
	"api.stackHandler.hostPlan":            refused,

	// Brine's own checks, some of which a page starts by itself.
	"api.stackHandler.validate":  unevaluated,
	"web.Handler.validateCopy":   unevaluated,
	"web.Handler.stackLiveCheck": unevaluated,
	"web.Handler.stackJobs":      unevaluated,

	// Secret files, which a stack needs before a person can plan it.
	"web.Handler.typedSecret":             confined,
	"web.Handler.declaredSecrets":         confined,
	"web.Handler.confinedSecrets":         confined,
	"hostdeploy.Service.requirements":     confined,
	"hostdeploy.Service.heldRequirements": confined,
	"hostdeploy.Service.RewriteSecrets":   lastDeploy,
	"web.Handler.RewriteSecrets":          lastDeploy,
	"server.Server.rewriteSecrets":        lastDeploy,

	// What runs, by the files it was deployed from.
	"web.Handler.checkDrift": "plans the files of the last deploy that succeeded",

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
	"dill.Runner.Copy":                     "refuses it",
	"dill.Runner.Jobs":                     "goes through Runner.Copy",
	"dill.Runner.validate":                 "goes through Runner.Copy",
	"dill.Copy.Validate":                   "evaluates a copy that Runner.Copy gave",
	"dill.Copy.CheckLive":                  "evaluates a copy that Runner.Copy gave",
	"dill.Copy.evaluate":                   "evaluates a copy that Runner.Copy gave, or confined",
	"dill.Runner.ConfinedSecrets":          confined,
	"hostdeploy.Service.planUpload":        "goes through Service.upload",
	"hostdeploy.Service.plan":              "names a project that Service.upload sent, or none",
	"hostdeploy.secretRequirements":        "names a project that Service.upload sent",
	"hostdeploy.Service.send":              "sends what Service.Apply let through",
	"hostdeploy.Service.drive":             "sends what Service.Apply let through",
	"hostdeploy.Service.askUnknown":        "asks after an apply, of the project it was of",
	"agenthost.Service.Plan":               "the host's side of a request that Brine let through",
	"agenthost.Service.Apply":              "the host's side of a request that Brine let through",
	"agenthost.Service.unseenRefusal":      "the host's side of a request that Brine let through",
	"agenthost.Service.SecretRequirements": "the host's side of a request that Brine let through",
	"cmd/brine-fixture.fixtureAgent.Apply": "the browser tests' host",
}

const (
	refused     = "is refused"
	unevaluated = "says that it is held and evaluates nothing"
	confined    = "evaluates it in Brine without the network and with stand-ins for its variables"
	lastDeploy  = "takes the list of the last deploy that succeeded and evaluates nothing"
	draft       = "evaluates the draft without the network, whether its stack is held or not"
)

func TestEveryEvaluatorSaysWhatItDoesWhileHeld(t *testing.T) {
	const root = "../.."
	found := map[string][]string{}
	for _, dir := range []string{"internal", "cmd"} {
		if err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, ".pb.go") {
				return err
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			pkg, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				if calls := evaluatingCalls(file, decl); len(calls) > 0 {
					name := strings.TrimPrefix(filepath.ToSlash(pkg), "internal/") + "." + declName(decl)
					found[name] = append(found[name], calls...)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if evaluators[name] == "" {
			t.Errorf("%s calls %s: say in evaluators what it does while an agent's source is held", name, strings.Join(found[name], ", "))
		}
	}
	for name := range evaluators {
		if found[name] == nil {
			t.Errorf("%s evaluates nothing any more", name)
		}
	}
}

// evaluatingCalls are the calls of evaluating in decl, function values included.
func evaluatingCalls(file *ast.File, decl ast.Decl) (calls []string) {
	// A function of another package is none, but for Dill's.
	packages := map[string]bool{}
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		name := path[strings.LastIndex(path, "/")+1:]
		if spec.Name != nil {
			name = spec.Name.Name
		}
		packages[name] = !strings.HasSuffix(path, "/dill/host")
	}
	add := func(name string) {
		if !slices.Contains(calls, name) {
			calls = append(calls, name)
		}
	}
	ofService := file.Name.Name == "hostdeploy"
	_, imported := packages["hostdeploy"]
	ast.Inspect(decl, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			f, ok := n.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			on := ""
			switch x := f.X.(type) {
			case *ast.Ident:
				on = x.Name
			case *ast.SelectorExpr:
				on = x.Sel.Name
			}
			// The settings and a trigger are validated too.
			if !slices.Contains(evaluating, f.Sel.Name) || packages[on] || f.Sel.Name == "Validate" && slices.Contains([]string{"cfg", "d", "dispatcher", "webhookDispatcher"}, on) {
				return true
			}
			add(f.Sel.Name)
		case *ast.KeyValueExpr:
			if key, ok := n.Key.(*ast.Ident); ok && key.Name == "Seen" && (ofService || imported) {
				add("Seen")
			}
		case *ast.AssignStmt:
			for _, to := range n.Lhs {
				if to, ok := to.(*ast.SelectorExpr); ok && to.Sel.Name == "Seen" && (ofService || imported) {
					add("Seen")
				}
			}
		}
		return true
	})
	return calls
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
