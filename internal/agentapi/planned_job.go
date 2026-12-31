package agentapi

// Verb is what deploying the plan does with the job, said as the verbs of its
// other changes are.
func (j *PlannedJob) Verb() string { return verbOf(j.GetChange()) }

// Verb is what deploying the plan does with the schedule, as of a job.
func (s *PlannedSaveSchedule) Verb() string { return verbOf(s.GetChange()) }

func verbOf(change string) string {
	switch change {
	case "added":
		return "add"
	case "removed":
		return "remove"
	}
	return "change"
}
