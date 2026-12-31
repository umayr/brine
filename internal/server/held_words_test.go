package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// foreign is a name of another stack's, as a host's words may hold it.
const foreign = "gannetforeign"

var reviewIDs = regexp.MustCompile(`data-request="([^"]+)"`)

// Whatever a host says in words, and however it fails, a held person is told
// none of it: every route of their stack is asked, and every answer searched.
func TestAHeldPersonIsToldNoWordsOfAHost(t *testing.T) {
	f := newHeldFixture(t)
	host, st := f.deployHost(t)
	levels := map[string]auth.Level{"view": auth.LevelView, "deploy": auth.LevelDeploy}
	people := map[string]principal{}
	for level, of := range levels {
		people[level] = f.held(t, level, stackLine(st, of))
	}
	asked := 0
	role := f.session(t, "role-deployer", auth.RoleDeployer)
	said := "port 80 is used by " + foreign
	resource := &agentapi.DeployResource{Kind: "container", Name: "web-app", Service: "web"}
	gone := status.Error(codes.Internal, said)
	refusal := func(reason string) *agentapi.Refusal {
		return &agentapi.Refusal{Reason: reason, Detail: said,
			Diagnostics: []*agentapi.Diagnostic{{File: "stack.pkl", Line: 1, Message: said}},
			Held:        []*agentapi.HeldContainer{{Id: "abcdefabcdef", Name: foreign, Project: foreign, Image: foreign, Service: "web", Data: []string{foreign}, Refused: said}}}
	}
	run := &agentapi.JobRun{Id: "run1", Job: "migrate", Detail: said, About: resource}

	// Each case sets the host and says what the route asked of it answers.
	cases := map[string]func(){
		"words": func() {
			*host = hosttest.DeployHost{
				Checks:  &agentapi.PlanChecks{Items: []*agentapi.PlanCheck{{Id: "port.available", Status: "warn", Detail: said, Remedy: said, Resource: resource}}},
				Outcome: hostdeploy.OutcomeFailed, Reason: "check_failed", Detail: said,
				ResultChecks: []*agentapi.PlanCheck{{Id: "port.available", Status: "fail", Detail: said, Remedy: said, Resource: resource}},
				Resources:    []*agentapi.ResourceResult{{Resource: resource, State: "failed", Detail: said, Verb: "create"}},
				Did:          []*agentapi.DeployStep{hosttest.FailedStep("health", "container", "web-app", 1)},
				Failed:       []*agentapi.FailedOutput{{Resource: resource, Unavailable: true}},
				Steps:        []*agentapi.PlannedSnapshot{{Service: "web", Action: "save", Detail: said}},
				Removals:     []*agentapi.PlannedRemoval{{Service: "web", Why: said}},
				Held:         refusal("x").Held,
				Jobs:         &agentapi.Jobs{Items: []*agentapi.JobStatus{{Name: "migrate", Manual: true, Current: run, Last: run}}},
				Runs:         []*agentapi.JobRun{run},
				Answer: func(*agentapi.DeployRequest) []*agentapi.PlannedChange {
					return []*agentapi.PlannedChange{{Verb: "recreate", Resource: resource, Detail: said}, hosttest.PullChange("registry.test/app:1", "web")}
				},
				PullLines: func(string) ([]string, error) { return []string{`{"error":"` + said + `"}`}, nil },
			}
		},
		"refusals": func() {
			*host = hosttest.DeployHost{Refusal: refusal("ownership_conflict"), JobsRefusal: refusal("engine_error")}
		},
		"refusals of an image": func() {
			*host = hosttest.DeployHost{Refusal: refusal("image_unavailable"), JobsRefusal: refusal("image_unavailable")}
		},
		"a refused apply": func() { *host = hosttest.DeployHost{ApplyRefusal: refusal("engine_error")} },
		"errors": func() {
			*host = hosttest.DeployHost{PlanErr: gone, JobsErr: gone, StatusErr: gone, VolumesErr: gone, SavedErr: gone, KeptErr: gone, OutputErr: gone, CheckErr: gone}
		},
		"a failed apply":  func() { *host = hosttest.DeployHost{ApplyErr: gone} },
		"a failed upload": func() { *host = hosttest.DeployHost{UploadRefusal: gone} },
		"lost part way":   func() { *host = hosttest.DeployHost{NoResult: true, StatusErr: gone} },
	}

	const at = "/web/stacks/edge/farapp/host/"
	routes := walkRoutes(t, f.s)
	record := "x"
	ask := func(p principal, method, pattern string) (int, string) {
		path := strings.ReplaceAll(pattern, "{host}/{name}", "edge/farapp")
		path = routeParam.ReplaceAllStringFunc(path, func(param string) string {
			switch {
			case strings.Contains(param, "job"):
				return "migrate"
			case strings.Contains(param, "service"):
				return "web"
			case strings.Contains(param, "run"):
				return "run1"
			}
			return record
		})
		r := f.as(p, true, method, path)
		if method != http.MethodGet {
			body, kind := url.Values{"request": {record}, "service": {"web"}, "job": {"migrate"}}.Encode(), "application/x-www-form-urlencoded"
			if strings.HasPrefix(path, "/api/") {
				body, kind = `{}`, "application/json"
				if strings.HasSuffix(path, "/apply") {
					body = fmt.Sprintf(`{"request_id":%q}`, record)
				}
			}
			r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
			r.Header.Set("Content-Type", kind)
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		w := f.do(r.WithContext(ctx), nil)
		var headers strings.Builder
		_ = w.Header().Write(&headers)
		return w.Code, headers.String() + w.Body.String()
	}
	names := []string{"words", "refusals", "refusals of an image", "a refused apply", "errors", "a failed apply", "a failed upload", "lost part way"}
	for _, name := range names {
		cases[name]()
		// A role's request of the case, so that the records hold what it says.
		heard := false
		hear := func(body string) { heard = heard || strings.Contains(body, foreign) }
		w := f.postAs(role, at+"plan", url.Values{})
		hear(w.Body.String())
		if id := reviewIDs.FindStringSubmatch(w.Body.String()); id != nil {
			record = id[1]
			hear(f.postAs(role, at+"apply", url.Values{"request": {record}}).Body.String())
		}
		for level, p := range people {
			for _, route := range routes {
				method, pattern, _ := strings.Cut(route, " ")
				if route == "POST /logout" { // ends the session
					continue
				}
				if !f.admits(f.as(p, true, method, strings.ReplaceAll(pattern, "{host}/{name}", "edge/farapp"))) {
					continue
				}
				code, got := ask(p, method, pattern)
				if code == http.StatusTooManyRequests {
					// One account's failed requests are limited, so another goes on.
					asked++
					p = f.held(t, fmt.Sprintf("%s%d", level, asked), stackLine(st, levels[level]))
					people[level] = p
					if code, got = ask(p, method, pattern); code == http.StatusTooManyRequests {
						t.Fatal(name, route, "was not asked")
					}
				}
				if i := strings.Index(got, foreign); i >= 0 {
					t.Errorf("%s: %s at %s: %d …%s", name, route, level, code, got[max(0, i-200):min(len(got), i+60)])
				}
				if id := reviewIDs.FindStringSubmatch(got); id != nil {
					record = id[1]
				}
			}
		}
		for _, route := range routes {
			method, pattern, _ := strings.Cut(route, " ")
			if method == http.MethodGet && strings.Contains(pattern, "{host}/{name}") {
				_, got := ask(role, method, pattern)
				hear(got)
			}
		}
		// The owner of a role is told, so the silence above says something.
		if !heard && name != "a failed upload" {
			t.Errorf("%s: a role is not told the words either", name)
		}
	}
}
