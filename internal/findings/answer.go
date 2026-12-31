package findings

import "time"

// Answer is Needs attention as programs get it: the API and the agents' tool.
// Whoever fills it in decides what is in it for whom, and in what order.
type Answer struct {
	// AllClear is set only when nothing is found and nothing is left unjudged.
	// An empty Findings without it does not say that all is well.
	AllClear bool `json:"all_clear"`
	// Findings are what needs a person, the worst first.
	Findings []Told `json:"findings"`
	// Others are the containers with a problem that are in none of Brine's
	// stacks. Pages list them apart and do not count them, and so does AllClear.
	Others    []Told     `json:"others"`
	NotJudged []Unjudged `json:"not_judged"`
	// Off are the kinds that are turned off, so that nothing is found of them
	// and AllClear says nothing of them.
	Off []Kind `json:"off"`
}

// Told is a finding in an Answer.
type Told struct {
	Kind     Kind     `json:"kind"`
	Severity Severity `json:"severity"`
	Word     string   `json:"word"`
	Reason   string   `json:"reason"`
	About    About    `json:"about"`
	// Since is absent where since when is not known. SinceIs says what the time
	// is of.
	Since   *time.Time `json:"since,omitempty"`
	SinceIs When       `json:"since_is,omitempty"`
	// Ended is the engine's own "12 minutes ago" for a container that ended.
	Ended string `json:"ended,omitempty"`
	// Hidden is set for one that a person has hidden from the pages, until
	// HiddenUntil where it comes back by itself. It is listed all the same.
	Hidden      bool       `json:"hidden"`
	HiddenUntil *time.Time `json:"hidden_until,omitempty"`
}

// About is what a finding is about, as Subject, as far as each applies.
type About struct {
	Name     string `json:"name"`
	Host     string `json:"host,omitempty"`
	HostName string `json:"host_name,omitempty"`
	// Stack is its "host/name", as the API's addresses end in it.
	Stack     string `json:"stack,omitempty"`
	StackID   string `json:"stack_id,omitempty"`
	Project   string `json:"project,omitempty"`
	Service   string `json:"service,omitempty"`
	Container string `json:"container,omitempty"`
	Job       string `json:"job,omitempty"`
}

// Why something was not judged.
const (
	WhyFailed       = "could not be read"
	WhyNotRead      = "not read"
	WhyNotToAccount = "not visible to this account"
	WhyNotToToken   = "not visible to this token"
)

// Unjudged is something an Answer says nothing of.
type Unjudged struct {
	Source Source `json:"source"`
	// Host and HostName are set for a source that each host has of its own.
	Host     string `json:"host,omitempty"`
	HostName string `json:"host_name,omitempty"`
	Why      string `json:"why"`
}

// What a page adds to the findings is of who is signed in, so Judge makes none
// of these.
const (
	SourceDrafts   Source = "drafts"
	SourcePeople   Source = "people"
	SourceSwitches Source = "switches"
	// SourceOtherStacks is the stacks a token is not for.
	SourceOtherStacks Source = "other_stacks"

	DraftWaiting         Kind = "draft_waiting"
	DraftUnreadable      Kind = "draft_unreadable"
	DraftsUnavailable    Kind = "drafts_unavailable"
	PeopleWaiting        Kind = "people_waiting"
	PeopleListNearlyFull Kind = "people_list_nearly_full"
	SwitchesUnreadable   Kind = "switches_unreadable"
	SchedulesNotRunning  Kind = "schedules_not_running"
	HiddenUnreadable     Kind = "hidden_unreadable"
)
