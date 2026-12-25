package core

import (
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/plan"
)

func TestCheckRollback(t *testing.T) {
	jobs := func(phase, change string) *config.LifecycleHooks {
		h := &config.LifecycleHooks{}
		step := []config.Hook{{Job: "migrate", OnChange: change}}
		if phase == "beforeUp" {
			h.BeforeUp = step
		} else {
			h.AfterUp = step
		}
		return h
	}
	shared := map[string]*config.Service{"vpn": {}, "app": {NetworkOwner: "vpn"}}
	for name, tc := range map[string]struct {
		services map[string]*config.Service
		changes  []plan.Change
		want     string // "" is allowed
	}{
		"plain":           {map[string]*config.Service{"web": {}}, []plan.Change{{Service: "web", Kind: plan.KindRecreate}}, ""},
		"removal":         {map[string]*config.Service{"web": {}}, []plan.Change{{Service: "old", Kind: plan.KindRemove}}, "removes old"},
		"network owner":   {shared, []plan.Change{{Service: "vpn", Kind: plan.KindRecreate}}, "shares its network"},
		"owner's user":    {shared, []plan.Change{{Service: "app", Kind: plan.KindRecreate}}, "uses the network"},
		"owner untouched": {shared, []plan.Change{{Service: "vpn", Kind: plan.KindNoop}}, ""},
		"job before":      {map[string]*config.Service{"web": {Hooks: jobs("beforeUp", "replace")}}, []plan.Change{{Service: "web", Kind: plan.KindRecreate}}, `job "migrate"`},
		"job after":       {map[string]*config.Service{"web": {Hooks: jobs("afterUp", "replace")}}, []plan.Change{{Service: "web", Kind: plan.KindRecreate}}, `job "migrate"`},
		"job not run":     {map[string]*config.Service{"web": {Hooks: jobs("beforeUp", "create")}}, []plan.Change{{Service: "web", Kind: plan.KindRecreate}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkRollback(&Config{Services: tc.services}, &plan.Plan{Changes: tc.changes})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrRollbackUnsupported) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}
