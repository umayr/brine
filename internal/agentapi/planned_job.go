package agentapi

// Verb is what deploying the plan does with the job, said as the verbs of its
// other changes are.
func (j *PlannedJob) Verb() string {
	switch j.GetChange() {
	case "added":
		return "add"
	case "removed":
		return "remove"
	}
	return "change"
}
