package hostdeploy

import (
	"slices"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/store"
)

// DeployedJobs are the names of the jobs of what Brine last deployed of the
// stack on host, from the plans in its records: the host is not asked. A deploy
// whose end is not known adds its jobs and takes none away.
func (s *Service) DeployedJobs(stack store.StackID, host string) ([]string, error) {
	born, err := s.known(stack)
	if err != nil {
		return nil, err
	}
	return s.DeployedJobsSince(stack, born, host)
}

// DeployedJobsSince is DeployedJobs for a caller that has read the stack, which
// was made at born.
func (s *Service) DeployedJobsSince(stack store.StackID, born time.Time, host string) ([]string, error) {
	plans, err := s.deployedPlans(stack, born, host)
	if err != nil {
		return nil, err
	}
	var jobs []string
	for _, plan := range plans {
		// A deploy's plan always lists images, and each its jobs.
		if plan.GetImages() == nil {
			return nil, ErrUnreadable
		}
		for _, image := range plan.GetImages().GetItems() {
			jobs = append(jobs, image.GetJobs()...)
		}
	}
	slices.Sort(jobs)
	return slices.Compact(jobs), nil
}

// AsksFirst are the services of what Brine last deployed of the stack, which was
// made at born, that are asked before they are stopped. A deploy whose end is not
// known adds its services and takes none away.
func (s *Service) AsksFirst(stack store.StackID, born time.Time, host string) ([]string, error) {
	plans, err := s.deployedPlans(stack, born, host)
	var services []string
	for _, plan := range plans {
		services = append(services, plan.GetAsksFirst()...)
	}
	slices.Sort(services)
	return slices.Compact(services), err
}

// deployedPlans are the plans of the deploys that say what is on host now,
// newest first.
func (s *Service) deployedPlans(stack store.StackID, born time.Time, host string) ([]*agentapi.DeployPlan, error) {
	records, err := s.Store.ListSince(stack, born)
	if err != nil {
		return nil, err
	}
	records = slices.DeleteFunc(records, func(r *Record) bool { return r.Host != host || r.SentAt == nil })
	slices.SortStableFunc(records, func(a, b *Record) int { return a.SentAt.Compare(*b.SentAt) })
	var plans []*agentapi.DeployPlan
	// From the newest back to the last that settles it: an older record may be
	// of a release whose plans said less.
	for _, r := range slices.Backward(records) {
		action := r.ActionName()
		if (action == ActionDown || action == ActionTeardown) && r.Final() && r.Outcome == OutcomeSucceeded && len(r.peek().GetServices()) == 0 {
			break
		}
		if IsDeploy(action) && !r.LeftNoChange() {
			plan, err := PlanOf(r)
			if err != nil {
				return nil, ErrUnreadable
			}
			plans = append(plans, plan)
			if r.Succeeded() {
				break
			}
		}
	}
	return plans, nil
}
