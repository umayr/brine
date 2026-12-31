package hostdeploy

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/store"
)

// sameMark is the SameSource of a stack, among its records.
const sameMark = ".same"

// SameSource is source other than what a deploy ran, of which a plan found that
// deploying it would change nothing.
type SameSource struct {
	Deploy string `json:"deploy"` // the deploy's request ID
	Files  string `json:"files"`  // Digests.Files of the source
}

// SameSource reads the stack's, empty when there is none or it cannot be read.
func (s *Store) SameSource(stack store.StackID) (same SameSource) {
	dir, err := s.stackDir(stack)
	if err != nil {
		return SameSource{}
	}
	data, err := os.ReadFile(filepath.Join(dir, sameMark))
	if err != nil || json.Unmarshal(data, &same) != nil {
		return SameSource{}
	}
	return same
}

func (s *Store) saveSameSource(stack store.StackID, same SameSource) error {
	dir, err := s.stackDir(stack)
	if err != nil {
		return err
	}
	data, err := json.Marshal(same)
	return errors.Join(err, ownerfile.Replace(filepath.Join(dir, sameMark), data))
}

// noteSame keeps that the saved source is as good as deployed, if rec is a plan
// to deploy all of it and finds nothing to change after a deploy that succeeded.
// Source an agent wrote is not: a person has still to see its plan. What cannot
// be noted is said to be not deployed, as it was before.
func (p *planning) noteSame(rec *Record) {
	if !IsDeploy(p.in.Action) || len(p.in.Services) > 0 || p.upload == nil || p.earlier != nil || p.files == "" ||
		rec.TakeOver || rec.AgentSource || len(p.plan.GetHooks()) > 0 || len(p.plan.GetJobs()) > 0 || len(p.plan.GetSaveSchedules()) > 0 {
		return
	}
	// The container of a service that left the recipe is kept, and the source is
	// then not what runs.
	if slices.ContainsFunc(p.plan.GetChanges(), func(c *agentapi.PlannedChange) bool {
		return c.GetVerb() != "none" && (c.GetVerb() != "keep" || c.GetResource().GetKind() == "container")
	}) {
		return
	}
	records, err := p.Store.List(p.in.Stack)
	if err != nil {
		return
	}
	last := RunningNow(records)
	if last == nil || last.Host != p.in.Host || !IsDeploy(last.ActionName()) || !last.Succeeded() || last.FilesDigest == p.files {
		return
	}
	if same := (SameSource{Deploy: last.RequestID, Files: p.files}); same != p.Store.SameSource(p.in.Stack) {
		_ = p.Store.saveSameSource(p.in.Stack, same)
	}
}
