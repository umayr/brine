//go:build linux || darwin

package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/testutil"
)

func TestAHeldPersonClonesOnlyWhatTheyMayDeploy(t *testing.T) {
	t.Parallel()
	sso := ssoServerOf(t, auth.OIDCConfig{})
	testutil.OK(t, sso.authn.EnableLimitedTokens(sso.s.Config.DataDir))
	testutil.OK(t, sso.s.switches.Turn(switches.GitAccess, true))
	server := httptest.NewServer(sso.s.router)
	t.Cleanup(server.Close)
	git := &cloneFixture{classFixture: sso.classFixture, t: t, url: server.URL}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	f := &heldFixture{ssoServer: sso}
	f.mine = git.stack(heldMine, "// mine\n")
	f.other = git.stack(heldOther, "// theirs\n")

	// Dora deploys one stack. Mira only views it, and deploys the other.
	dora := f.held(t, "dora", stackLine(f.mine, auth.LevelDeploy))
	mira := f.held(t, "mira", stackLine(f.mine, auth.LevelView), stackLine(f.other, auth.LevelDeploy))
	tokens := func(p principal, name string) map[string]string {
		t.Helper()
		out := map[string]string{}
		f.asPerson(p, "/settings/tokens", url.Values{}, func(r *http.Request) {
			secret, err := f.authn.CreateToken(r, "", name+"-role", auth.RoleDeployer, time.Hour)
			testutil.OK(t, err)
			out["role"] = secret
		})
		f.asPerson(p, "/settings/tokens", url.Values{}, func(r *http.Request) {
			secret, err := f.authn.CreateLimitedToken(r, "", name+"-limited", auth.Limit{Right: auth.RightDeploy, All: true}, 24*time.Hour)
			testutil.OK(t, err)
			out["limited"] = secret
		})
		return out
	}
	pack := map[string]string{"Content-Type": uploadPackType, "Git-Protocol": "version=2"}
	both := func(at, token string) (said [2]string, codes [2]int) {
		codes[0], _, said[0] = git.ask(http.MethodGet, refs(at), token, nil, nil)
		codes[1], _, said[1] = git.ask(http.MethodPost, "/git/"+at+".git/git-upload-pack", token, pack, []byte(pkt("command=ls-refs\n")+"0000"))
		return said, codes
	}
	clones := func(who, token, stack string) {
		t.Helper()
		into := filepath.Join(t.TempDir(), "clone")
		git.gitOK(t.TempDir(), token, "clone", "-q", git.url+"/git/local/"+stack+".git", into)
		if read(t, filepath.Join(into, "compose.pkl")) == "" {
			t.Error(who, "cloned nothing")
		}
	}
	notThere := func(who, token, stack string) {
		t.Helper()
		said, codes := both("local/"+stack, token)
		missing, missingCodes := both("local/nosuchstack", token)
		if codes != [2]int{404, 404} || codes != missingCodes || said != missing || said[0] != auth.NoSuchStack+"\n" {
			t.Errorf("%s of %s: %v %q, a missing one: %v %q", who, stack, codes, said, missingCodes, missing)
		}
	}
	doras, miras := tokens(dora, "dora"), tokens(mira, "mira")
	for kind, token := range doras {
		clones("dora's "+kind+" token", token, heldMine)
		notThere("dora's "+kind+" token", token, heldOther)
	}
	for kind, token := range miras {
		clones("mira's "+kind+" token", token, heldOther)
		if said, codes := both("local/"+heldMine, token); codes != [2]int{403, 403} {
			t.Errorf("mira's %s token on the stack they view: %v %q", kind, codes, said)
		}
	}

	// A fetch that was admitted ends with the lines, and the next is judged by
	// the new ones.
	for kind, token := range doras {
		for method, path := range map[string]string{
			http.MethodGet:  refs("local/" + heldMine),
			http.MethodPost: "/git/local/" + heldMine + ".git/git-upload-pack",
		} {
			f.give(t, "dora", stackLine(f.mine, auth.LevelDeploy))
			r := fixtureRequest(method, path, "")
			r.SetBasicAuth("anyone", token)
			reached, ended := false, false
			f.authn.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				reached = true
				f.give(t, "dora", stackLine(f.other, auth.LevelDeploy))
				select {
				case <-r.Context().Done():
					ended = true
				case <-time.After(5 * time.Second):
				}
			})).ServeHTTP(discard{}, r)
			if !reached || !ended {
				t.Errorf("%s %s with the %s token: reached %v, ended %v", method, path, kind, reached, ended)
			}
			notThere("after the lines changed, the "+kind+" token", token, heldMine)
		}
	}
}

// A person with lines never pushes, whatever their lines give. A stack they have
// no line for is answered as one that is not there, and the first request of a
// push, at the address of a fetch's, is not answered as a fetch.
func TestAPersonWithLinesNeverPushes(t *testing.T) {
	t.Parallel()
	sso := ssoServerOf(t, auth.OIDCConfig{})
	testutil.OK(t, sso.authn.EnableLimitedTokens(sso.s.Config.DataDir))
	testutil.OK(t, sso.s.switches.Turn(switches.GitAccess, true))
	server := httptest.NewServer(sso.s.router)
	t.Cleanup(server.Close)
	git := &cloneFixture{classFixture: sso.classFixture, t: t, url: server.URL}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	f := &heldFixture{ssoServer: sso}
	f.mine = git.stack(heldMine, "// mine\n")
	f.other = git.stack(heldOther, "// theirs\n")

	// Dora deploys one stack. Alma deploys every stack, and has a line for one
	// besides. Mira has lines for both, and a token for one.
	dora := f.held(t, "dora", stackLine(f.mine, auth.LevelDeploy))
	alma := f.held(t, "alma", auth.Line{All: true, Level: auth.LevelDeploy}, stackLine(f.mine, auth.LevelDeploy))
	mira := f.held(t, "mira", stackLine(f.mine, auth.LevelDeploy), stackLine(f.other, auth.LevelDeploy))
	roleToken := func(p principal, name string) (secret string) {
		t.Helper()
		f.asPerson(p, "/settings/tokens", url.Values{}, func(r *http.Request) {
			var err error
			secret, err = f.authn.CreateToken(r, "", name, auth.RoleDeployer, time.Hour)
			testutil.OK(t, err)
		})
		return secret
	}
	limitedToken := func(p principal, name string, limit auth.Limit) (secret string) {
		t.Helper()
		f.asPerson(p, "/settings/tokens", url.Values{}, func(r *http.Request) {
			var err error
			secret, err = f.authn.CreateLimitedToken(r, "", name, limit, 24*time.Hour)
			testutil.OK(t, err)
		})
		return secret
	}
	all := auth.Limit{Right: auth.RightDeploy, All: true}

	// pushes asks both requests of a push of stack.
	pushes := func(stack, token string) (codes [2]int, said [2]string) {
		t.Helper()
		codes[0], _, said[0] = git.ask(http.MethodGet, "/git/local/"+stack+".git/info/refs?service=git-receive-pack", token, nil, nil)
		codes[1], _, said[1] = git.ask(http.MethodPost, "/git/local/"+stack+".git/git-receive-pack", token,
			map[string]string{"Content-Type": receivePackType}, []byte("0000"))
		return codes, said
	}
	// diffs asks for a diff, which takes what a push takes.
	diffs := func(stack, token string) (int, string) {
		t.Helper()
		code, _, said := git.ask(http.MethodPost, "/api/stacks/local/"+stack+"/diff", "",
			map[string]string{"Authorization": "Bearer " + token}, []byte(`{"files":{}}`))
		return code, said
	}
	mayNot := func(who, token, stack string) {
		t.Helper()
		codes, said := pushes(stack, token)
		if codes != [2]int{403, 403} || said != [2]string{auth.GitNotWriter + "\n", auth.GitNotWriter + "\n"} {
			t.Errorf("%s pushing %s: %v %q", who, stack, codes, said)
		}
		if code, said := diffs(stack, token); code != 403 || !strings.Contains(said, auth.NotComparer) {
			t.Errorf("%s comparing %s: %d %q", who, stack, code, said)
		}
	}
	notThere := func(who, token, stack string) {
		t.Helper()
		code, said404 := diffs(stack, token)
		if gone, goneSaid := diffs("nosuchstack", token); code != 404 || gone != code || goneSaid != said404 || !strings.Contains(said404, auth.NoSuchStack) {
			t.Errorf("%s comparing %s: %d %q, a missing one: %d %q", who, stack, code, said404, gone, goneSaid)
		}
		codes, said := pushes(stack, token)
		missing, missingSaid := pushes("nosuchstack", token)
		if codes != [2]int{404, 404} || codes != missing || said != missingSaid || said[0] != auth.NoSuchStack+"\n" {
			t.Errorf("%s pushing %s: %v %q, a missing one: %v %q", who, stack, codes, said, missing, missingSaid)
		}
	}

	doras := map[string]string{"role": roleToken(dora, "dora-role"), "limited": limitedToken(dora, "dora-limited", all)}
	for kind, token := range doras {
		mayNot("dora's "+kind+" token", token, heldMine)
		notThere("dora's "+kind+" token", token, heldOther)

		// What it clones with is not answered for a push, however the address
		// names the services.
		for query, want := range map[string]int{
			"service=git-upload-pack":                          200,
			"service=git-receive-pack":                         403,
			"service=git-receive-pack&service=git-upload-pack": 403,
			"service=git-upload-pack&service=git-receive-pack": 200,
		} {
			code, _, said := git.ask(http.MethodGet, "/git/local/"+heldMine+".git/info/refs?"+query, token, nil, nil)
			if code != want || strings.Contains(said, "service=git-receive-pack") {
				t.Errorf("%s token with %s: %d %q", kind, query, code, said)
			}
		}
		into := filepath.Join(t.TempDir(), "clone")
		git.gitOK(t.TempDir(), token, "clone", "-q", git.url+"/git/local/"+heldMine+".git", into)
		git.gitOK(into, "", "-c", "user.name=a", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "Mine")
		if out, err := git.git(into, token, "push"); err == nil || !strings.Contains(out, auth.GitNotWriter) {
			t.Error(kind, "token:", err, out)
		}
	}
	mayNot("alma's role token", roleToken(alma, "alma-role"), heldMine)
	mayNot("alma's limited token", limitedToken(alma, "alma-limited", all), heldOther)
	miras := limitedToken(mira, "mira-limited", auth.Limit{Right: auth.RightDeploy, Stacks: []auth.BoundStack{*stackLine(f.mine, auth.LevelDeploy).Stack}})
	mayNot("mira's token for one stack", miras, heldMine)
	notThere("mira's token for one stack", miras, heldOther)
}
