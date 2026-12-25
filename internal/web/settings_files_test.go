package web

import (
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
)

func TestWhichHostsCanOpenFiles(t *testing.T) {
	described := func(access agentapi.Access, deploy bool, features ...agentapi.Feature) *agentapi.DescribeResponse {
		d := &agentapi.DescribeResponse{Access: access, Features: features, Engine: &agentapi.EngineInfo{Id: "docker:x"}}
		if deploy {
			d.Deploy = &agentapi.DeployInfo{Api: hostdeploy.DeployAPI}
		}
		return d
	}
	const deploy, files = agentapi.Access_ACCESS_DEPLOY, agentapi.Feature_FEATURE_FILES
	dir := &hosttest.DeployDir{Listed: []hosts.Host{
		{ID: "new", Description: described(deploy, true, files)},
		{ID: "old", Description: described(deploy, true)},
		{ID: "reads", Description: described(agentapi.Access_ACCESS_READ_ONLY, false)},
		{ID: "starting", Description: described(deploy, false)},
		{ID: "unseen"},
		{ID: "refused", Refused: "it is Brine's own", Description: described(deploy, true, files)},
	}}
	h := newHandler(t, Deps{})
	h.fleet = h.hosts.newHostsAccess(dir, nil)
	enableDeploys(t, h, hosttest.Requests(nil, hostdeploy.NewStore(t.TempDir())), false)
	want := map[string]string{"new": "", "old": "Its agent cannot do this. Update it first.", "reads": "Its agent has no deploy access.", "starting": "Its agent or engine is not ready.",
		"unseen": "Not connected, so whether it can is not known.", "refused": "Not connected, so whether it can is not known."}
	got := h.files.fileHosts(t.Context(), hostdeploy.FileSettings{Hosts: []string{"old"}})
	if len(got) != len(want) {
		t.Fatal(got)
	}
	for _, host := range got {
		if host.Why != want[host.ID] || host.On != (host.ID == "old") {
			t.Errorf("%+v", host)
		}
	}
}

func TestShownNames(t *testing.T) {
	for raw, want := range map[string]string{
		"a file é.txt":     "a file é.txt",
		"two\nlines":       `"two\nlines"`,
		"gpj.\u202eexe":    `"gpj.\u202eexe"`,
		"bad\xff":          `"bad\xff"`,
		"tab\tand\x1b[31m": `"tab\tand\x1b[31m"`,
	} {
		if got := shownName(raw); got != want {
			t.Errorf("%q is shown as %s", raw, got)
		}
	}
}
