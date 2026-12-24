package agents

import (
	"cmp"
	"context"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// lane lets one check, with the plan after it, run at a time. The owner's pages
// have one and the agents another, so that no agent keeps a person waiting.
type lane struct {
	once sync.Once
	turn chan struct{}
}

func (l *lane) enter(ctx context.Context) (leave func(), err error) {
	l.once.Do(func() { l.turn = make(chan struct{}, 1) })
	ctx, cancel := context.WithTimeout(ctx, checkTime)
	defer cancel()
	select {
	case l.turn <- struct{}{}:
		return func() { <-l.turn }, nil
	case <-ctx.Done():
		return nil, errBusy
	}
}

// checked is what evaluating a draft found.
type checked struct {
	host.Validation
	// notGiven are the names of variables the draft reads and the saved source
	// does not, so the draft was evaluated without them; notSet are those both
	// read and nobody has set.
	notGiven, notSet []string
	// given are the variables the draft was evaluated with. standIns says that
	// their values are not the real ones.
	given    map[string]string
	standIns bool
}

// variables are what a draft may read: those the saved source already reads by
// a plain name, with their values. A new stack has none.
func (s *Service) variables(p proposal) (given map[string]string, notGiven, notSet []string, err error) {
	given = map[string]string{}
	var may []string
	if p.stack != nil {
		may = drafts.Reads(p.source)
		values, err := s.Variables(p.stack.Name)
		if err != nil {
			return nil, nil, nil, errUnavailable
		}
		for _, name := range may {
			if value, ok := values[name]; ok {
				given[name] = value
			}
		}
	}
	for _, name := range drafts.Reads(p.files()) {
		switch _, ok := given[name]; {
		case ok:
		case slices.Contains(may, name):
			notSet = append(notSet, name)
		default:
			notGiven = append(notGiven, name)
		}
	}
	return given, shortNames(notGiven), shortNames(notSet), nil
}

// shortNames are variables' names as the Variables page has them.
func shortNames(names []string) []string {
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = strings.TrimPrefix(name, configvars.Prefix)
	}
	return out
}

var (
	number = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
	digit  = regexp.MustCompile(`[0-9]`)
)

// standIn takes a variable's place in a check for a token that may not read
// values: it has the same form, so that a recipe that converts it still
// evaluates. A recipe can say whatever it reads, in any form, so what it is not
// to say it must not be given.
func standIn(name, value string) string {
	switch {
	case number.MatchString(value):
		return digit.ReplaceAllString(value, "1")
	case strings.EqualFold(value, "true"), strings.EqualFold(value, "false"):
		return "true"
	}
	return "<" + strings.TrimPrefix(name, configvars.Prefix) + ">"
}

// check evaluates a draft: with the variables' values, or with stand-ins for
// whoever may not know them.
func (s *Service) check(ctx context.Context, p proposal, values bool) (checked, error) {
	given, notGiven, notSet, err := s.variables(p)
	if err != nil {
		return checked{}, err
	}
	if s.Dill == nil {
		return checked{}, errUnavailable
	}
	standIns := !values && len(given) > 0
	if standIns {
		for name, value := range given {
			given[name] = standIn(name, value)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, checkTime)
	defer cancel()
	found, err := s.Dill.CheckDraft(ctx, p.Stack, p.entrypoint, p.files(), given)
	switch {
	case ctx.Err() != nil:
		return checked{}, &Problem{504, "the check took too long"}
	case err != nil:
		return checked{}, &Problem{422, err.Error()}
	}
	return checked{Validation: found, notGiven: notGiven, notSet: notSet, given: given, standIns: standIns}, nil
}

// plan asks the draft's host what deploying it would do.
func (s *Service) plan(ctx context.Context, p proposal, given map[string]string) (*agentapi.DeployPlan, error) {
	st := cmp.Or(p.stack, &store.Stack{Name: p.Stack})
	hosts, where, err := s.deploy(st)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, planTime)
	defer cancel()
	files := p.files()
	return hosts.PlanDraft(ctx, hostdeploy.DraftInput{Stack: p.Stack, Host: where, Entrypoint: p.entrypoint, New: p.New, Variables: given,
		Source: hostdeploy.Source{Kind: "draft", Archive: func() (io.ReadCloser, error) {
			return hostdeploy.ArchiveFiles(slices.Collect(maps.Keys(files)), func(name string) (string, error) { return files[name], nil })
		}}})
}
