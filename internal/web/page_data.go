package web

import (
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/engine"
	gitpkg "github.com/umayr/brine/internal/git"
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
	// SSO is set where people can sign in through a provider, and Person where
	// one did to see this page.
	SSO, Person bool
	// HostsLabel and HostsPath name the Hosts navigation entry (see hosts.go).
	HostsLabel string
	HostsPath  string
	// Scope is the host filter of the filtered pages (see host_scope.go).
	Scope hostScope
	may
}

type runtimePageData interface {
	setRuntimeEngine(string)
	setTarget(target.Identity)
	setEngineState(engineState)
}

// engineState is this machine's engine as the header shows it.
type engineState struct{ Tone, Label string }

func (p *pageData) setEngineState(state engineState) { p.EngineState = state }

func (p *pageData) setHosts()                          { p.HostsLabel, p.HostsPath = hostsLabel, hostsPath }
func (p *pageData) setTarget(identity target.Identity) { p.Target = identity }

func (p *pageData) setRuntimeEngine(engine string) {
	p.RuntimeEngine = engine
}

type hostsPageData interface{ setHosts() }

type authPageData interface {
	setAuth(csrf, user string, enabled bool)
}

func (p *pageData) setAuth(csrf, user string, enabled bool) {
	p.CSRF = csrf
	p.User = user
	p.AuthEnabled = enabled
}

func (p *pageData) setProvider(on, person bool) { p.SSO, p.Person = on, person }

type unreadableStackData struct {
	pageData
	Name      string
	Removable bool
}

type stackListData struct {
	pageData
	// View is "list" or "table", as the browser chose.
	View   string
	Groups listGroups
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
	Defaults     gitDefaults
}

// submodulesView is the submodules at a checkout's commit. With Err they are not
// known.
type submodulesView struct {
	List []gitpkg.Submodule
	Err  error
}

type stackDetailData struct {
	// Owner is set for the signed-in owner, who alone is given deploy history.
	Owner bool
	// NewerRecipe is set for an owner when the catalog's app has a newer recipe
	// than the stack took.
	NewerRecipe bool
	// SourceHistory is whether retained revisions are on, so that Restore has
	// something to do.
	SourceHistory bool
	// DataFiles is whether the stack has a Files tab, for its containers' data.
	DataFiles bool
	pageData
	CheckpointNotice string
	Variables        stackVariablesData
	ManagedSecrets   bool
	// NeededSecrets names the secrets a stack just made from Git still lacks.
	NeededSecrets []string
	// Updates is nil for a stack never deployed.
	Updates         *updateView
	UpdateRule      updateRuleView
	Reliability     *stackReliability
	GitRevision     string
	GitModules      submodulesView
	GitState        string
	GitStateDetail  string
	GitUnpushed     string
	GitCanCommit    bool
	ReadOnly        bool // nothing of the stack's files is edited here
	Stack           *store.Stack
	Files           []string
	ActiveFile      string
	FileContents    map[string]string
	EngineAlignment engineAlignment
	// Overview is the head and the services as read when the page was built;
	// the Overview tab reads them again.
	Overview stackOverview
	// News is what the stack's records and host have to say.
	News     []stackAlert
	Deployed deployedRevision
	// LastAttempt is the newest request that did not end cleanly, or nil.
	LastAttempt *lastAttempt
	// LastDeploy is who deployed last, and Sent is set once any request has
	// been sent.
	Sent       bool
	LastDeploy *lastDeploy
	Address    stackAddress
	Version    string
	// Silent says why the stack's host cannot be asked to do anything now.
	Silent string
	// ShowTarget is set when there are several hosts, and the head names which.
	ShowTarget bool
	// DefaultTab is the tab a page opens on without one in its address.
	DefaultTab string
	// LocalName is the name of Brine's own machine.
	LocalName string
	// HostName is the target host's name for a stack that deploys to one.
	// HostChoices are the paired hosts it can be given, empty without hosts.
	HostName    string
	HostChoices []targetChoice
	// Movable says that it can move to another host with its data.
	Movable  bool
	HostNote string
	// HostPending is that HostNote speaks of a request with no final answer.
	HostPending bool
	// ForgetOffered replaces Delete when the stack's host cannot answer it:
	// HostGone means it is no longer paired, and ForgetUnresolved that a request
	// sent to it has no final answer.
	ForgetOffered, HostGone, ForgetUnresolved bool
	// HostActions are the actions the host offers beyond deploying, in the words
	// it uses. HostActionsUnknown is set when the host could not be asked.
	HostCanUpdate, HostCanStart, HostCanStop, HostCanRestart, HostCanDown, HostCanTeardown bool
	// HostCanRunJob is set when the host runs jobs.
	HostCanRunJob      bool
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
	// Waiting is set while a plan waits for a second person. ApprovalPassword
	// asks for one before that setting is turned off, and OnePerson says that
	// only the local owner can sign in.
	Waiting          *waitingView
	Drafts           []drafts.Ref // what agents proposed for it, for the owner
	ApprovalPassword bool
	OnePerson        bool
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
	ReadOnlyFile bool
	// ReadOnlyStack is a stack of a read-only repository: nothing is edited,
	// added or removed.
	ReadOnlyStack bool
	// Pending is a stack whose edits are kept as a change of its repository, and
	// Changed whether it has one.
	Pending, Changed  bool
	FileSize          int
	DownloadURL       string
	NestedListWarning bool
	CheckpointNotice  string
	pageData
	Stack      *store.Stack
	ActiveFile string
	PklContent string
	// OpenedHash is the hash of PklContent, which a save sends back.
	OpenedHash         string
	Files              []string
	Snippets           map[string][]*store.Recipe
	SnippetCompletions []map[string]string
	EngineAlignment    engineAlignment
	// NeededSecrets names the secrets of a stack just made that still lack a
	// file, and ManagedSecrets says whether Brine can bind them.
	NeededSecrets  []string
	ManagedSecrets bool
	// ComposeProject and ComposeVariables are set for a stack just made from
	// a Compose file: the project it still runs under, and what it reads.
	ComposeProject   string
	ComposeVariables []string
	// BroughtProject is set for a stack just made from a running project, and
	// BroughtServices names the services when it was a part of it.
	BroughtProject, BroughtServices string
	// VariableNames are the stack's configuration variables, offered inside
	// read("env:…"). Names only.
	VariableNames []string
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
	Groups []hostGroup
}

type containerDetailData struct {
	pageData
	Crumbs           []Crumb
	Container        *engine.ContainerInfo
	ConsoleAvailable bool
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
	HostChoices []scopeChoice
	// PullHosts is the Host select of the pull dialog, only when groups are on.
	PullHosts []pullHost
}

// pullHost is a host the pull dialog offers. A host that cannot pull is listed
// with the reason and is disabled.
type pullHost struct {
	ID, Name, Why string
	Selected      bool
}
