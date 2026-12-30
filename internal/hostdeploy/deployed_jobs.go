package hostdeploy

import (
	"slices"

	"github.com/umayr/brine/internal/store"
)

// DeployedJobs are the names of the jobs of what Brine last deployed of the
// stack on host, from the plans in its records: the host is not asked. A deploy
// whose end is not known adds its jobs and takes none away.
func (s *Service) DeployedJobs(stack store.StackID, host string) ([]string, error) {
	records, err := s.sentTo(stack, host)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(records, func(a, b *Record) int { return a.SentAt.Compare(*b.SentAt) })
	var jobs []string
	// From the newest back to the last that settles it: an older record may be
	// of a release whose plans said less.
	for _, r := range slices.Backward(records) {
		action := r.ActionName()
		if (action == ActionDown || action == ActionTeardown) && r.Final() && r.Outcome == OutcomeSucceeded && len(r.peek().GetServices()) == 0 {
			break
		}
		if IsDeploy(action) && !r.LeftNoChange() {
			plan, err := PlanOf(r)
			// A deploy's plan always lists images, and each its jobs.
			if err != nil || plan.GetImages() == nil {
				return nil, ErrUnreadable
			}
			for _, image := range plan.GetImages().GetItems() {
				jobs = append(jobs, image.GetJobs()...)
			}
			if r.Succeeded() {
				break
			}
		}
	}
	slices.Sort(jobs)
	return slices.Compact(jobs), nil
}
