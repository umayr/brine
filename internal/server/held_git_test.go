//go:build linux || darwin

package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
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
	testutil.OK(t, sso.s.switches.Turn(switches.CloneWithGit, true))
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
