package web

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
)

type fakePull struct {
	grpc.ClientStream
	lines []string
	end   error
}

func (p *fakePull) Header() (metadata.MD, error) { return metadata.MD{}, nil }
func (p *fakePull) Recv() (*agentapi.PullImageResponse, error) {
	if len(p.lines) == 0 {
		if p.end != nil {
			return nil, p.end
		}
		return nil, io.EOF
	}
	line := p.lines[0]
	p.lines = p.lines[1:]
	return &agentapi.PullImageResponse{Progress: []byte(line + "\n")}, nil
}

func (d *deployHost) PullImage(_ context.Context, in *agentapi.PullImageRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.PullImageResponse], error) {
	d.pulled = append(d.pulled, proto.Clone(in).(*agentapi.PullImageRequest))
	lines, end := []string{`{"status":"Pulling from synthetic"}`, `{"status":"Pull complete","id":"0123456789ab"}`}, error(nil)
	if d.pullLines != nil {
		lines, end = d.pullLines(in.GetReference())
	}
	return &fakePull{lines: lines, end: end}, nil
}

const (
	webImage = "registry.example.com/team/web:1"
	dbImage  = "postgres:17"
)

func pullChange(ref, service string) *agentapi.PlannedChange {
	return &agentapi.PlannedChange{Verb: "pull", Resource: &agentapi.DeployResource{Kind: "image", Name: ref}, Services: []string{service}}
}

func unchanged() *agentapi.PlannedChange {
	return &agentapi.PlannedChange{Verb: "none", Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}}
}

func newImage() *agentapi.PlannedChange {
	return &agentapi.PlannedChange{Verb: "recreate", Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"},
		Fields: []*agentapi.PlannedField{{Name: "image_id", Before: "111111111111", After: "222222222222"}}}
}

func planImage(ref, service string) *agentapi.PlannedImage {
	return &agentapi.PlannedImage{Reference: ref, Pull: "missing", Services: []string{service}}
}

// updateRig is a stack of two images whose plan after the pull is after.
func updateRig(t *testing.T, target string, after *agentapi.PlannedChange) (*deployRig, string) {
	t.Helper()
	var r *deployRig
	if target == "local" {
		r, _ = newLocalDeployRig(t)
	} else {
		r = newDeployRig(t)
		r.store.SetHost("web", "h1")
	}
	records := t.TempDir()
	r.svc.Store = hostdeploy.NewStore(records)
	r.host.images = []*agentapi.PlannedImage{planImage(webImage, "web"), planImage(dbImage, "db")}
	r.host.answer = func(req *agentapi.DeployRequest) []*agentapi.PlannedChange {
		if req.GetPull() == agentapi.PullPolicy_PULL_POLICY_ALWAYS {
			return []*agentapi.PlannedChange{unchanged(), pullChange(webImage, "web"), pullChange(dbImage, "db")}
		}
		return []*agentapi.PlannedChange{after}
	}
	return r, records
}

func pullForm(registry, user, password string) url.Values {
	return url.Values{"registry": {registry}, "registry_user": {user}, "registry_password": {password}}
}

// pullAnswer splits the answer to a pull into its progress and its page part.
func pullAnswer(w *httptest.ResponseRecorder) (lines, page string, found bool) {
	return strings.Cut(w.Body.String(), w.Header().Get(pagePartHeader)+"\n")
}

// reviewed reports whether a plan that can be applied was saved.
func reviewed(t *testing.T, r *deployRig) int {
	t.Helper()
	all, err := r.svc.Store.List("web")
	if err != nil {
		t.Fatal(err)
	}
	return len(all)
}

// Update pulls on the stack's host, then shows the exact image change in a plan
// that pulls nothing, and applies that plan, for a paired host's stack and one
// on this machine alike.
func TestUpdatePullsThenReviewsTheExactChange(t *testing.T) {
	for _, target := range []string{"paired", "local"} {
		t.Run(target, func(t *testing.T) {
			r, _ := updateRig(t, target, newImage())
			r.host.existing = []*agentapi.Container{{Id: "c1", Name: "web-app", Stack: "web", State: "running"}}
			body := r.page("/stacks/web")
			r.host.existing = nil
			if b := button(t, body, "host-update-button"); !strings.Contains(b, `"action":"update"`) || !strings.Contains(b, "data-host-plan-button") {
				t.Fatalf("button: %s", b)
			}
			noToken := map[string]string{"Cookie": r.session["Cookie"]}
			for _, path := range []string{"/web/stacks/web/host/plan", "/web/stacks/web/host/update-pull"} {
				if w := r.do("POST", path, noToken, url.Values{"action": {"update"}}); w.Code != 403 || len(r.host.planReqs)+len(r.host.pulled) != 0 {
					t.Fatalf("%s without a CSRF token: %d", path, w.Code)
				}
			}
			first := r.post("/web/stacks/web/host/plan", url.Values{"action": {"update"}}).Body.String()
			for _, want := range []string{"data-host-update", webImage, dbImage, "data-host-pull-button", "Pulled images stay on the host", `value="registry.example.com"`} {
				if !strings.Contains(first, want) {
					t.Fatalf("pull step lacks %q: %s", want, first)
				}
			}
			if len(r.host.pulled) != 0 || reviewed(t, r) != 0 || strings.Contains(first, `value="docker.io"`) {
				t.Fatalf("before the pull is asked for: %d pulls, %d reviews", len(r.host.pulled), reviewed(t, r))
			}

			lines, review, found := pullAnswer(r.post("/web/stacks/web/host/update-pull", pullForm("registry.example.com", "", "")))
			if !found || !strings.Contains(lines, "Pulling 1 of 2: "+webImage) || !strings.Contains(lines, "Pull complete 0123456789ab") || !strings.Contains(lines, "Pulled 2 of 2: "+dbImage) {
				t.Fatalf("progress: %s", lines)
			}
			for _, want := range []string{">Update</h2>", "111111111111", "222222222222", "image_id", "Pulled images stay on the host", "data-host-apply-button"} {
				if !strings.Contains(review, want) {
					t.Fatalf("review lacks %q: %s", want, review)
				}
			}
			if strings.Contains(review, "may still be recreated") || len(r.host.pulled) != 2 || r.host.pulled[0].GetCredentials() != nil || r.host.applies != 0 {
				t.Fatalf("pulls %v, applies %d: %s", r.host.pulled, r.host.applies, review)
			}
			planned := r.host.planReqs[len(r.host.planReqs)-1].GetRequest()
			if planned.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_UP || planned.GetPull() != agentapi.PullPolicy_PULL_POLICY_NEVER {
				t.Fatalf("planned %v", planned)
			}
			id := requestID(t, review)
			if w := r.post("/web/stacks/web/host/apply", url.Values{"request": {id}, "take_over": {"on"}}); w.Code != 200 || r.host.applies != 1 {
				t.Fatalf("apply: %d %s", w.Code, w.Body.String())
			}
			if !proto.Equal(r.host.applied.GetRequest(), planned) || len(r.host.pulled) != 2 {
				t.Fatalf("applied %v", r.host.applied)
			}
			history := r.do("GET", "/web/stacks/web/host/history", r.session, nil).Body.String()
			if !strings.Contains(history, "Update") || !strings.Contains(history, "Succeeded") {
				t.Fatalf("history: %s", history)
			}
		})
	}
}

func TestUpdateWithNoChangeSaysUpToDate(t *testing.T) {
	// A paired stack Brine did not deploy would ask to be taken over, so this
	// one is Brine's own.
	r, _ := updateRig(t, "local", unchanged())
	out := r.post("/web/stacks/web/host/update-pull", url.Values{}).Body.String()
	if !strings.Contains(out, "The stack is already up to date.") || strings.Contains(out, "data-host-apply-button") || len(r.host.pulled) != 2 {
		t.Fatalf("%s", out)
	}
}

// A pull that fails or ends without an answer stops the update before the plan
// and names the image, even when an earlier image was pulled.
func TestUpdateStopsAtAFailedPull(t *testing.T) {
	for _, tc := range []struct {
		name, says string
		lines      []string
		end        error
	}{
		{"refused", "The pull of " + dbImage + " failed.", []string{`{"error":"the engine reported a pull error"}`}, errors.New("internal")},
		{"no login", "docker.io refused it, and no saved login was used.", []string{`{"error":"` + agentapi.PullLoginText + `"}`}, errors.New("internal")},
		{"lost", "The pull of " + dbImage + " could not be confirmed.", []string{`{"status":"Pulling"}`}, errors.New("connection lost")},
		{"silent", "The pull of " + dbImage + " could not be confirmed.", nil, nil},
	} {
		for _, target := range []string{"paired", "local"} {
			t.Run(tc.name+"/"+target, func(t *testing.T) {
				r, _ := updateRig(t, target, newImage())
				r.host.pullLines = func(ref string) ([]string, error) {
					if ref == dbImage {
						return tc.lines, tc.end
					}
					return []string{`{"status":"Done"}`}, nil
				}
				out := r.post("/web/stacks/web/host/update-pull", url.Values{}).Body.String()
				if !strings.Contains(out, tc.says) || !strings.Contains(out, "Update stopped") || strings.Contains(out, "data-host-apply-button") {
					t.Fatalf("%s", out)
				}
				if len(r.host.planReqs) != 1 || reviewed(t, r) != 0 || r.host.applies != 0 || len(r.host.pulled) != 2 {
					t.Fatalf("plans %d, reviews %d, pulls %d", len(r.host.planReqs), reviewed(t, r), len(r.host.pulled))
				}
			})
		}
	}
}

// Credentials go to the pull of their registry's image, once, and nowhere else.
func TestUpdatePullCredentialsDoNotLeak(t *testing.T) {
	const password = "synthetic-token-7b1"
	for _, target := range []string{"paired", "local"} {
		t.Run(target, func(t *testing.T) {
			r, records := updateRig(t, target, newImage())
			var logged bytes.Buffer
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			out := r.post("/web/stacks/web/host/update-pull", pullForm("registry.example.com", "reader", password)).Body.String()
			if len(r.host.pulled) != 2 || r.host.pulled[0].GetCredentials().GetPassword() != password || r.host.pulled[0].GetCredentials().GetRegistry() != "registry.example.com" || r.host.pulled[1].GetCredentials() != nil {
				t.Fatalf("pulls %v: %s", r.host.pulled, out)
			}
			kept := out + logged.String()
			for _, req := range r.host.planReqs {
				kept += req.String()
			}
			if err := filepath.WalkDir(records, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				data, err := os.ReadFile(path)
				kept += string(data)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(kept, webImage) || strings.Contains(kept, password) {
				t.Fatal("the password was kept or shown")
			}

			// Credentials no image can take, or half of them, pull nothing.
			for _, form := range []url.Values{pullForm("other.example.com", "reader", password), pullForm("docker.io", "reader", password), pullForm("registry.example.com", "reader", "")} {
				r.host.pulled = nil
				w := r.post("/web/stacks/web/host/update-pull", form)
				if len(r.host.pulled) != 0 || strings.Contains(w.Body.String(), password) || strings.Contains(w.Body.String(), "data-host-apply-button") {
					t.Fatalf("%v: %d %s", form["registry"], w.Code, w.Body.String())
				}
			}
			noHeader := map[string]string{"Cookie": r.session["Cookie"]}
			form := pullForm("registry.example.com", "reader", password)
			form.Set("csrf_token", r.session["X-CSRF-Token"])
			if w := r.do("POST", "/web/stacks/web/host/update-pull", noHeader, form); w.Code != 403 || len(r.host.pulled) != 0 {
				t.Fatalf("without the CSRF header: %d", w.Code)
			}
		})
	}
}

// An agent that cannot pull for a platform is not asked to: nothing is pulled
// beforehand and the update pulls as it applies, saying so. That would override
// pull policy never, so a project with both is refused.
func TestUpdateWithAPlatformOrNeverPolicy(t *testing.T) {
	platformed := func() *agentapi.PlannedImage {
		image := planImage(webImage, "web")
		image.Platform = "linux/arm64"
		return image
	}
	r, _ := updateRig(t, "local", newImage())
	r.host.images[0] = platformed()
	review := r.post("/web/stacks/web/host/plan", url.Values{"action": {"update"}}).Body.String()
	for _, want := range []string{"cannot pull for the platform set by web", "may still be recreated", "data-host-apply-button"} {
		if !strings.Contains(review, want) {
			t.Fatalf("review lacks %q: %s", want, review)
		}
	}
	if len(r.host.pulled) != 0 || r.host.planReqs[len(r.host.planReqs)-1].GetRequest().GetPull() != agentapi.PullPolicy_PULL_POLICY_ALWAYS {
		t.Fatalf("pulled %v", r.host.pulled)
	}

	r, _ = updateRig(t, "local", newImage())
	r.host.images[0], r.host.images[1].Pull = platformed(), "never"
	for _, out := range []string{
		r.post("/web/stacks/web/host/plan", url.Values{"action": {"update"}}).Body.String(),
		r.post("/web/stacks/web/host/update-pull", url.Values{}).Body.String(),
	} {
		if !strings.Contains(out, "platform set by web") || !strings.Contains(out, "would also pull db") || strings.Contains(out, "data-host-apply-button") {
			t.Fatalf("mixed: %s", out)
		}
	}
	var mixed *PlatformNeverError
	if _, err := r.handler.UpdatePull(context.Background(), "web", "api: k", nil, false, false); !errors.As(err, &mixed) {
		t.Fatalf("mixed over the API: %v", err)
	}
	if len(r.host.pulled) != 0 || reviewed(t, r) != 0 {
		t.Fatalf("mixed: %d pulls, %d reviews", len(r.host.pulled), reviewed(t, r))
	}

	r, _ = updateRig(t, "local", newImage())
	r.host.images[1].Pull = "never"
	first := r.post("/web/stacks/web/host/plan", url.Values{"action": {"update"}}).Body.String()
	if !strings.Contains(first, "pull policy never: db") || strings.Contains(first, dbImage) {
		t.Fatalf("pull step: %s", first)
	}
	r.post("/web/stacks/web/host/update-pull", url.Values{})
	if len(r.host.pulled) != 1 || r.host.pulled[0].GetReference() != webImage {
		t.Fatalf("pulled %v", r.host.pulled)
	}
}

// An agent that pulls a platform is asked for the service's.
func TestUpdatePullsTheServicesPlatform(t *testing.T) {
	r, _ := updateRig(t, "paired", newImage())
	r.host.features = []agentapi.Feature{agentapi.Feature_FEATURE_PULL_PLATFORM}
	r.host.images[0].Platform = "linux/arm64"
	r.host.images[1].Pull = "never"
	out := r.post("/web/stacks/web/host/update-pull", url.Values{}).Body.String()
	if len(r.host.pulled) != 1 || r.host.pulled[0].GetPlatform() != "linux/arm64" || !strings.Contains(out, "data-host-apply-button") {
		t.Fatalf("pulled %v: %s", r.host.pulled, out)
	}
}

// An agent that reports no image list is not offered Update, and one asked for
// anyway pulls nothing.
func TestUpdateNeedsTheAgentsImageList(t *testing.T) {
	r, _ := updateRig(t, "paired", newImage())
	r.host.noImages = true
	body := r.do("GET", "/stacks/web", r.session, nil).Body.String()
	if b := button(t, body, "host-update-button"); !strings.Contains(b, `aria-disabled="true"`) || !strings.Contains(b, "data-off") || strings.Contains(b, "hx-") || !strings.Contains(b, `data-tip="Update is not offered`) {
		t.Fatalf("page: %s", body)
	}
	out := r.post("/web/stacks/web/host/update-pull", url.Values{}).Body.String()
	if len(r.host.pulled) != 0 || reviewed(t, r) != 0 || !strings.Contains(out, "update the agent") {
		t.Fatalf("%v: %s", r.host.pulled, out)
	}
}

// What the API's two calls run: the pull saves a plan, and only that update is
// applied by its ID.
func TestUpdateWithoutThePagePullsThenApplies(t *testing.T) {
	for _, target := range []string{"paired", "local"} {
		t.Run(target, func(t *testing.T) {
			r, _ := updateRig(t, target, newImage())
			ctx := context.Background()
			if target == "paired" { // a stack Brine did not deploy needs a person
				r.host.existing = []*agentapi.Container{{Stack: "web"}}
				if _, err := r.handler.UpdatePull(ctx, "web", "api: k", nil, false, false); !errors.Is(err, hostdeploy.ErrNeedsTakeOver) || reviewed(t, r) != 0 || len(r.host.pulled) != 0 {
					t.Fatalf("take-over: %v", err)
				}
				r.host.existing = nil
				r.host.answer = func(req *agentapi.DeployRequest) []*agentapi.PlannedChange {
					if req.GetPull() == agentapi.PullPolicy_PULL_POLICY_ALWAYS {
						return []*agentapi.PlannedChange{pullChange(webImage, "web")}
					}
					return []*agentapi.PlannedChange{{Verb: "create", Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}}}
				}
			}
			update, err := r.handler.UpdatePull(ctx, "web", "api: k", nil, false, false)
			if err != nil || !update.Record.PulledFirst() || r.host.applies != 0 || len(r.host.pulled) == 0 {
				t.Fatalf("pull: %+v %v", update, err)
			}
			out, err := r.handler.ApplyUpdate(ctx, "web", "api: k", update.Record.RequestID)
			if err != nil || !out.Sent || r.host.applies != 1 || r.host.applied.GetRequest().GetPull() != agentapi.PullPolicy_PULL_POLICY_NEVER {
				t.Fatalf("apply: %+v %v", out, err)
			}
			if _, err := r.handler.ApplyUpdate(ctx, "web", "api: k", update.Record.RequestID); !errors.Is(err, hostdeploy.ErrNotReviewed) || r.host.applies != 1 {
				t.Fatalf("applied twice: %v", err)
			}
			// A review of another action is not applied as an update.
			review := r.post("/web/stacks/web/host/plan", url.Values{}).Body.String()
			if _, err := r.handler.ApplyUpdate(ctx, "web", "api: k", requestID(t, review)); !errors.Is(err, hostdeploy.ErrNotReviewed) || r.host.applies != 1 {
				t.Fatalf("a deploy applied as an update: %v", err)
			}
		})
	}
}

// A stop for Brine's own reasons is not reported as a failed call to the host.
func TestUpdateFailureNamesWhatBrineRefused(t *testing.T) {
	h := &Handler{}
	for _, err := range []error{deploys.ErrVariables, deploys.ErrEngine} {
		if n := h.updateFailure(&store.Stack{Name: "web"}, err); strings.Contains(n.Text, "call to the host") || !strings.Contains(n.Text, "Nothing was sent.") {
			t.Errorf("%v: %q", err, n.Text)
		}
	}
}

// A failed deploy leaves its containers, so the next plan can find nothing to
// change while they are not ready. That is not up to date, and can be applied.
func TestNoChangeAfterAFailedDeployCanBeApplied(t *testing.T) {
	for _, target := range bothTargets {
		for _, action := range []string{"up", "update"} {
			t.Run(target+"/"+action, func(t *testing.T) {
				r, _ := updateRig(t, target, unchanged())
				host := "h1"
				if target == "local" {
					host = hostdeploy.LocalHost
				}
				review := func() string {
					if action == "update" {
						return r.post("/web/stacks/web/host/update-pull", url.Values{}).Body.String()
					}
					r.host.answer = func(*agentapi.DeployRequest) []*agentapi.PlannedChange {
						return []*agentapi.PlannedChange{unchanged()}
					}
					return r.plan(nil)
				}
				ran := func(outcome hostdeploy.Outcome, state string, ago time.Duration) {
					rec := hosttest.Record(host, "up", outcome, "workspace", "", ago, `{"resources":[{"state":"`+state+`"}]}`)
					rec.Stack = "web"
					if err := r.svc.Store.Save(rec); err != nil {
						t.Fatal(err)
					}
				}
				// Later than the stack was made.
				ran("succeeded", "done", -2*time.Minute)
				if out := review(); !strings.Contains(out, "data-host-nothing") || strings.Contains(out, "data-host-apply-button") {
					t.Fatalf("after a success: %s", out)
				}
				ran("failed", "not_attempted", -3*time.Minute)
				if out := review(); !strings.Contains(out, "data-host-nothing") {
					t.Fatalf("after a failure that changed nothing: %s", out)
				}
				ran("failed", "failed", -4*time.Minute)
				out := review()
				if strings.Contains(out, "data-host-nothing") || strings.Contains(out, "up to date") || !strings.Contains(out, "data-host-unsettled") || !strings.Contains(out, "data-host-apply-button") {
					t.Fatalf("after a failure: %s", out)
				}
				applies := r.host.applies
				if r.apply(t, out); r.host.applies != applies+1 {
					t.Fatal("not sent")
				}
				if update, err := r.handler.UpdatePull(context.Background(), "web", "api: k", nil, false, false); err != nil || !update.Unsettled {
					t.Fatal(update.Unsettled, err)
				}
			})
		}
	}
}

// What a host says is progress, whatever it says: it neither starts the page's
// part of the answer nor ends its own line, and an image name that is none is
// not pulled.
func TestAHostsWordsStayProgress(t *testing.T) {
	const said = "\n[brine] html\n<img src=x>"
	r, _ := updateRig(t, "paired", newImage())
	r.host.images = []*agentapi.PlannedImage{planImage("registry.example.com/web:1"+said, "web")}
	if out := r.post("/web/stacks/web/host/update-pull", url.Values{}).Body.String(); strings.Contains(out, "<img") || !strings.Contains(out, "no valid image name") || len(r.host.pulled) != 0 {
		t.Fatalf("%d pulls: %s", len(r.host.pulled), out)
	}
	r.host.features = []agentapi.Feature{agentapi.Feature_FEATURE_PULL_PLATFORM}
	r.host.images = []*agentapi.PlannedImage{{Reference: webImage, Platform: "linux/amd64\r\x1b[2K" + said, Pull: "missing", Services: []string{"web"}}}
	w := r.post("/web/stacks/web/host/update-pull", url.Values{})
	lines, page, found := pullAnswer(w)
	if !found || !strings.Contains(lines, "Pulling 1 of 1: "+webImage+" (linux/amd64") || strings.Contains(page, "<img") || strings.ContainsAny(lines, "\r\x1b") || strings.Contains(lines, "\n<img") {
		t.Fatalf("progress %q page %q", lines, page)
	}
}
