package web

import (
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/recipes"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/target"
)

type pageData struct {
	Page          string
	ParentHref    string // list page Esc returns to; rendered as <main data-parent-href>
	RuntimeEngine string
	EngineState   engineState
	Target        target.Identity
	CSRF          string
	User          string
	AuthEnabled   bool
	// HostsEnabled shows the Hosts entry in the navigation; HostsLabel and
	// HostsPath name it (see hosts.go).
	HostsEnabled bool
	HostsLabel   string
	HostsPath    string
}

type runtimePageData interface {
	setRuntimeEngine(string)
	setTarget(target.Identity)
	setEngineState(engineState)
}

// engineState is this machine's engine as the header shows it.
type engineState struct{ Tone, Label string }

func (p *pageData) setEngineState(state engineState) { p.EngineState = state }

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
	Stacks []*store.Stack
}

type stackNewData struct {
	pageData
	DefaultPkl         string
	Source             string
	Snippets           map[string][]*store.Recipe
	SnippetCompletions []map[string]string
	Recipes            []recipes.Recipe
	// LocalDeploys is set when local stacks deploy through Brine's own agent, so
	// Git auto-deploy runs for them.
	LocalDeploys bool
}

type stackDetailData struct {
	pageData
	StagingEnabled   bool
	CheckpointNotice string
	Variables        stackVariablesData
	BrokerProtected  bool
	ManagedSecrets   bool
	BrokerMigration  bool
	// RetiredBinding reviews the stack's binding to an old HTTPS target; nil
	// when it has none.
	RetiredBinding  *retiredBinding
	GitRevision     string
	GitState        string
	GitStateDetail  string
	Stack           *store.Stack
	Files           []string
	ActiveFile      string
	FileContents    map[string]string
	EngineAlignment engineAlignment
	// State is what Brine observed about this stack's containers when the page was
	// built; the Containers tab refreshes it. LastAttempt is the newest deploy
	// record of a stack on this machine that did not end cleanly, or nil.
	State       StackSummary
	LastAttempt *lastAttempt
	Deployed    deployedRevision
	// HostName is the target host's name for a stack that deploys to one.
	// HostChoices are the paired hosts it can be given, empty without hosts.
	HostName    string
	HostChoices []targetChoice
	HostNote    string
	// ForgetOffered replaces Delete when the stack's host cannot answer it:
	// HostGone means it is no longer paired, and ForgetUnresolved that a request
	// sent to it has no final answer.
	ForgetOffered, HostGone, ForgetUnresolved bool
	// HostActions are the actions the host offers beyond deploying, in the words
	// it uses. HostActionsUnknown is set when the host could not be asked.
	HostCanUpdate, HostCanStart, HostCanStop, HostCanRestart, HostCanDown, HostCanTeardown bool
	// HostCanRunJob is set when the host runs jobs; KnownJobs are the names Brine
	// has seen, never necessarily all of them.
	HostCanRunJob      bool
	KnownJobs          []string
	HostActionsUnknown bool
	// HostNoUpdate says why Update is not offered by a host that lists it.
	HostNoUpdate string
	// Earlier is set while the host runs a version the operator went back to.
	Earlier *earlierVersion
	// SetAside names the containers an interrupted update left set aside, which
	// HostCanRecover says the host can settle. RecoverBlocked is set while an
	// unresolved request has to be acknowledged first.
	SetAside []string
	// DataUnknown are the services a restore left with unknown data.
	DataUnknown                    []unknownView
	HostCanRecover, RecoverBlocked bool
	// BrokerLabelled names the stack's containers that carry Dill's secret
	// broker or secret-enabled labels, with those labels: "web-1 (dill.secret-enabled)".
	// Only with them is a stop, down or teardown that acknowledges the labels
	// offered. Empty when none, and when the host could not be asked.
	BrokerLabelled []string
	// HostDeploy is set when the stack deploys through hostdeploy, and
	// LocalDeploy when that is Brine's own agent on this machine. A stack on
	// this machine always has LocalDeploy; LocalDeploysOff then says why it
	// cannot deploy, when it cannot.
	HostDeploy, LocalDeploy bool
	// Drift shows whether the stack still runs what Brine last deployed.
	Drift bool
	// LocalDataPath is the folder of a stack on this machine that Delete leaves in
	// place: its bind-mounted files and what its containers wrote there.
	LocalDataPath   string
	LocalDeploysOff string
	// GitAutoDeploys is set when Git auto-deploy runs for the stack: it is on and
	// the stack deploys through an agent. GitAutoStatus is its last pass, nil
	// before the first one since Brine started.
	GitAutoDeploys bool
	GitAutoStatus  *GitAutoDeployStatus
	// AutoRollbackSetting offers the owner the stack's rollback setting for
	// automatic deploys.
	AutoRollbackSetting bool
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
	// ActiveFileURL is ActiveFile as one path segment.
	ActiveFileURL string
	// PlainFile is a file that is not Pkl, such as a config a stack binds: it is
	// saved as it is, and Dill neither validates nor formats it.
	PlainFile bool
	// BinaryFile is a plain file that is not text: it is listed, downloaded,
	// replaced and deleted, never edited here. FileSize is its size in bytes.
	BinaryFile bool
	// ReadOnlyFile is a tracked file of a Git stack: shown and downloaded, never
	// replaced or deleted here.
	ReadOnlyFile      bool
	FileSize          int
	DownloadURL       string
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
	// NeededSecrets names the secrets of a stack just made from a recipe, and
	// ManagedSecrets says whether Brine can bind them.
	NeededSecrets  []string
	ManagedSecrets bool
}

type recipeListData struct {
	pageData
	Recipes    []recipes.Recipe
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
