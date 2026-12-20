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
	// HostsEnabled shows the Hosts entry in the navigation; HostsLabel and
	// HostsPath name it (see hosts.go).
	HostsEnabled bool
	HostsLabel   string
	HostsPath    string
}

type runtimePageData interface {
	setRuntimeEngine(string)
	setTarget(target.Identity)
	setRemoteEnabled(bool)
}

func (p *pageData) setRemoteEnabled(configured bool) { p.RemoteEnabled = configured }
func (p *pageData) setHosts(on bool) {
	p.HostsEnabled, p.HostsLabel, p.HostsPath = on, hostsLabel, hostsPath
}
func (p *pageData) setTarget(identity target.Identity) { p.Target = identity }

func (p *pageData) setRuntimeEngine(engine string) {
	p.RuntimeEngine = engine
}

type hostsPageData interface{ setHosts(bool) }

type authPageData interface {
	setAuth(csrf, user string, enabled bool)
}

func (p *pageData) setAuth(csrf, user string, enabled bool) {
	p.CSRF = csrf
	p.User = user
	p.AuthEnabled = enabled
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
	// LocalDeploys is set when local stacks deploy through Brine's own agent, so
	// Git auto-deploy runs for them.
	LocalDeploys bool
}

type stackDetailData struct {
	pageData
	StagingEnabled       bool
	LocalAttemptsEnabled bool
	CheckpointNotice     string
	Variables            stackVariablesData
	BrokerProtected      bool
	ManagedSecrets       bool
	BrokerMigration      bool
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
	Deployed    deployedRevision
	// HostName is the target host's name for a stack that deploys to one.
	// HostChoices are the paired hosts it can be given, empty without hosts.
	HostName    string
	HostChoices []targetChoice
	HostNote    string
	// HostActions are the actions the host offers beyond deploying, in the words
	// it uses. HostActionsUnknown is set when the host could not be asked.
	HostCanStart, HostCanStop, HostCanRestart, HostCanDown, HostCanTeardown bool
	HostActionsUnknown                                                      bool
	// BrokerLabelled names the stack's containers that carry Dill's secret
	// broker or secret-enabled labels, with those labels: "web-1 (dill.secret-enabled)".
	// Only with them is a stop, down or teardown that acknowledges the labels
	// offered. Empty when none, and when the host could not be asked.
	BrokerLabelled []string
	// HostDeploy is set when the stack deploys through hostdeploy, and
	// LocalDeploy when that is Brine's own agent on this machine.
	HostDeploy, LocalDeploy bool
	// LocalDataPath is the folder of a stack on this machine that Delete leaves in
	// place: its bind-mounted files and what its containers wrote there.
	LocalDataPath string
	// GitAutoDeploys is set when Git auto-deploy runs for the stack: it is on and
	// the stack deploys through an agent. GitAutoStatus is its last pass, nil
	// before the first one since Brine started.
	GitAutoDeploys bool
	GitAutoStatus  *GitAutoDeployStatus
	// LocalInventory is what Brine found at startup that its own agent refuses
	// or handles differently for this stack, checked at LocalInventoryChecked.
	LocalInventory        []LocalInventoryFinding
	LocalInventoryChecked time.Time
}

type targetChoice struct {
	ID, Name string
	Selected bool
}

type stackEditorData struct {
	NestedFile bool
	// PlainFile is a file that is not Pkl, such as a config a stack binds: it is
	// saved as it is, and Dill neither validates nor formats it.
	PlainFile         bool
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
	// Groups is empty unless hosts are paired; the page is then the plain list.
	Groups      []hostGroup
	HostChoices []hostChoice
}

type containerDetailData struct {
	pageData
	Crumbs           []Crumb
	Container        *engine.ContainerInfo
	ConsoleAvailable bool
	// ConsoleSwitchOff is Brine's own console switch being off, which no host can change.
	ConsoleSwitchOff bool
	MetricsAvailable bool
	// Remote is set for a container of a paired host.
	Remote *remoteContainer
}

type imageListData struct {
	pageData
	// RegistryCredentials is whether the engine can pull with them.
	RegistryCredentials bool
	// Groups is empty unless hosts are paired; the page is then the plain list.
	Groups      []hostGroup
	HostChoices []hostChoice
	// PullHosts is the Host select of the pull dialog, only when groups are on.
	PullHosts []pullHost
}

// pullHost is a host the pull dialog offers. A host that cannot pull is listed
// with the reason and is disabled.
type pullHost struct {
	ID, Name, Why string
	Selected      bool
}
