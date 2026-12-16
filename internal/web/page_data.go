package web

import (
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/target"
)

type pageData struct {
	Page          string
	ParentHref    string // list page Esc returns to; rendered as <main data-parent-href>
	RuntimeEngine string
	Target        target.Identity
	CSRF          string
	User          string
	AuthEnabled   bool
	RemoteEnabled bool
}

type runtimePageData interface {
	setRuntimeEngine(string)
	setTarget(target.Identity)
	setRemoteEnabled(bool)
}

func (p *pageData) setRemoteEnabled(configured bool)   { p.RemoteEnabled = configured }
func (p *pageData) setTarget(identity target.Identity) { p.Target = identity }

func (p *pageData) setRuntimeEngine(engine string) {
	p.RuntimeEngine = engine
}

type authPageData interface {
	setAuth(csrf, user string, enabled bool)
}

func (p *pageData) setAuth(csrf, user string, enabled bool) {
	p.CSRF = csrf
	p.User = user
	p.AuthEnabled = enabled
}

type dashboardData struct {
	pageData
	Stats                 dashboardStats
	Attention             []dashboardAlert
	Observations          []dashboardObservation
	StacksUnavailable     bool
	ContainersUnavailable bool
	ImagesUnavailable     bool
}

type dashboardAlert struct {
	Label, Subject, Detail, URL, Action string
}

type dashboardObservation struct {
	Name string
	At   time.Time
}

type dashboardStats struct {
	Stacks     int
	Containers int
	Running    int
	Images     int
}

type stackListData struct {
	pageData
	Stacks               []*store.Stack
	LocalAttemptsEnabled bool // the Last operation column and Attempts links need local attempt history
}

type stackNewData struct {
	pageData
	DefaultPkl         string
	Source             string
	Snippets           map[string][]*store.Recipe
	SnippetCompletions []map[string]string
}

type stackDetailData struct {
	pageData
	StagingEnabled       bool
	LocalAttemptsEnabled bool
	CheckpointNotice     string
	Variables            stackVariablesData
	Secrets              brokerBindingsData
	GitRevision          string
	GitState             string
	GitStateDetail       string
	Stack                *store.Stack
	Files                []string
	ActiveFile           string
	FileContents         map[string]string
	EngineAlignment      engineAlignment
	// State is what Brine observed about this stack's containers when the page was
	// built; the Containers tab refreshes it. LastAttempt is the newest recorded local
	// lifecycle attempt that did not return cleanly, and is nil when attempt history is
	// unavailable or has none.
	State       StackSummary
	LastAttempt *localAttemptHistoryRow
}

type stackEditorData struct {
	NestedFile        bool
	NestedListWarning bool
	CheckpointNotice  string
	pageData
	Stack              *store.Stack
	ActiveFile         string
	PklContent         string
	Files              []string
	Snippets           map[string][]*store.Recipe
	SnippetCompletions []map[string]string
	EngineAlignment    engineAlignment
}

type recipeListData struct {
	pageData
	ByCategory map[string][]*store.Recipe
}

type recipeEditorData struct {
	pageData
	Recipe *store.Recipe
}

type containerListData struct {
	pageData
}

type containerDetailData struct {
	pageData
	Container        *engine.ContainerInfo
	ConsoleAvailable bool
	MetricsAvailable bool
}

type imageListData struct {
	pageData
}
