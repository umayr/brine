package web

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
)

func TestUpgradingAHostNeedsTheOwnersBrowserSession(t *testing.T) {
	rig := newHostsRig(t, true)
	fake := &fakePairing{}
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(rig.lab.Manager(), fake)
	if _, err := rig.lab.Pair("nas", agentapi.Access_ACCESS_DEPLOY, &hosttest.Service{}); err != nil {
		t.Fatal(err)
	}
	path := "/hosts/" + rig.lab.Manager().List()[0].ID + "/upgrade"

	if w := rig.do("POST", path, nil, url.Values{}); w.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", w.Code)
	}
	session := rig.session()
	if w := rig.do("POST", path, map[string]string{"Cookie": session["Cookie"]}, url.Values{}); w.Code != http.StatusForbidden {
		t.Errorf("no CSRF: %d", w.Code)
	}
	if w := rig.do("POST", path, hostsBearer(), url.Values{}); w.Code != http.StatusForbidden {
		t.Errorf("API token: %d", w.Code)
	}
	if len(fake.upgrade) != 0 {
		t.Fatal("a refused request was passed on")
	}
	if w := rig.do("POST", path, session, url.Values{}); w.Code != http.StatusOK || len(fake.upgrade) != 1 {
		t.Errorf("owner: %d %s", w.Code, w.Body)
	}
	fake.err = hosts.ErrNoUpgrade
	if w := rig.do("POST", path, session, url.Values{}); w.Code != http.StatusConflict {
		t.Errorf("cannot: %d", w.Code)
	}
	if w := rig.do("POST", "/hosts/nope/upgrade", session, url.Values{}); w.Code != http.StatusNotFound {
		t.Errorf("no such host: %d", w.Code)
	}
}

func TestHowAnUpgradeShows(t *testing.T) {
	refused := hosts.Host{ID: "a", Name: "nas", Refused: "Its agent runs another version.", Upgrade: "docker run", Connected: false, LastSeen: time.Now()}
	upgrading := refused
	upgrading.Upgrading = "v1.1.0"
	if v := buildHostView(upgrading); v.Level != levelUnknown || v.Words != "upgrading" || v.Upgrade != "" || v.CanUpgrade {
		t.Errorf("upgrading: %+v", v)
	}
	failed := refused
	failed.UpgradeFailed, failed.CanUpgrade, failed.UpgradeRetry = "It did not work.", true, time.Now()
	if v := buildHostView(failed); v.Level != levelWrong || v.Words != "upgrade failed" || !v.CanUpgrade || !v.UpgradeRetries || v.Upgrade == "" {
		t.Errorf("failed: %+v", v)
	}
	if v := buildHostView(refused); v.Words != "refused" || v.CanUpgrade {
		t.Errorf("refused: %+v", v)
	}
	// Only a read-only host has the choice to prefill.
	d := &agentapi.DescribeResponse{Access: agentapi.Access_ACCESS_READ_ONLY, SelfUpgrade: &agentapi.SelfUpgrade{}}
	if !buildHostView(hosts.Host{Description: d}).EditSelfUpgrade {
		t.Error("the choice is lost")
	}
}
