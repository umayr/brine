package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// ErrReadOnly indicates that a Git-backed stack cannot be edited.
var ErrReadOnly = errors.New("stack is read-only")

// ErrStackNotFound indicates no registration was found for the requested stack.
var ErrStackNotFound = errors.New("not found")

// ExistsError refuses a new stack whose name another stack has.
type ExistsError struct{ Name string }

func (e *ExistsError) Error() string { return fmt.Sprintf("stack %q already exists", e.Name) }

// GitSource describes a remote Git repository that backs a stack.
type GitSource struct {
	URL          string     `json:"url"`                      // remote clone URL
	Branch       string     `json:"branch"`                   // branch to track, default "main"
	Folder       string     `json:"folder"`                   // subfolder within repo, e.g. "stacks/web"
	ReadOnly     bool       `json:"read_only"`                // disables editor and push; brine is deploy-only
	AutoDeploy   bool       `json:"auto_deploy"`              // pull + dill up automatically on new commits
	PollInterval string     `json:"poll_interval"`            // e.g. "5m"; only used when AutoDeploy=true
	AutoDeployOn *time.Time `json:"auto_deploy_on,omitempty"` // when AutoDeploy was last turned on again
	LastSyncAt   *time.Time `json:"last_sync_at,omitempty"`   // set after each pull
	LastCommit   string     `json:"last_commit,omitempty"`    // short SHA of last synced commit
	SyncError    string     `json:"sync_error,omitempty"`     // last sync error message, if any
	// Repository names the connected repository the stack was added from. Its
	// checkout is then a local copy of Folder, which only Brine writes.
	Repository string `json:"repository,omitempty"`
	// Submodules has a pull fetch the submodules in Folder too.
	Submodules bool `json:"submodules,omitempty"`
}

// Stack represents a dill stack managed by brine.
type Stack struct {
	ID         StackID    `json:"-"` // the folder's name
	Name       string     `json:"name"`
	EventHead  string     `json:"event_head,omitempty"` // opaque durable metadata-event commit marker; not source/authorization
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	PklPath    string     `json:"pkl_path"`      // absolute path to entrypoint file
	Entrypoint string     `json:"entrypoint"`    // filename within files dir, default "compose.pkl"
	Git        *GitSource `json:"git,omitempty"` // nil for locally-managed stacks
	// SourceHistory and AutoCheckpoint point into the source history archive.
	// Nothing reads them; they are carried so that a write does not lose them.
	SourceHistory  json.RawMessage `json:"source_history,omitempty"`
	AutoCheckpoint *bool           `json:"auto_checkpoint,omitempty"`
	// SourceFiles names the plain files, other than Pkl, that are part of a
	// workspace stack's source: the ones Brine's editor made. A file a container
	// wrote into the stack's folder, such as ./acme.json from a relative bind, is
	// not listed, deployed or retained. Sorted, without duplicates.
	SourceFiles []string `json:"source_files,omitempty"`
	// Host is the paired host this stack deploys to. Empty means this machine.
	// It is the stack's target, whatever its source is.
	Host string `json:"host,omitempty"`
	// AutoRollback asks an automatic deploy (Git auto-deploy, a trigger or a
	// schedule) to put the old containers back if it fails. It is on for new
	// stacks and off for those made before it existed. A person's review and the
	// API's up make their own choice.
	AutoRollback bool `json:"auto_rollback,omitempty"`
	// BackupJob is the job the owner chose as the stack's backup, "" for none.
	// The choice is kept while the last deploy has no such job or schedule.
	BackupJob string `json:"backup_job,omitempty"`
	// Approval is the stack's Needs a second person setting, nil when it was
	// never set.
	Approval *Approval `json:"approval,omitempty"`
	// ChangedBy is who changed what a plan of the stack reads, as auth.Who
	// names them, and when each last did. See Changers.
	ChangedBy      map[string]time.Time `json:"changed_by,omitempty"`
	ChangedThrough time.Time            `json:"changed_through,omitzero"`
	// SameFiles is set when a stack's repository moved and its files did not
	// change. See MoveGitSource.
	SameFiles *SameFiles `json:"same_files,omitempty"`
	// Agent is set once a draft of an agent was accepted. See AgentUnseen.
	Agent *AgentSource `json:"agent,omitempty"`
	// BroughtFrom is what ran under Compose that the stack was made from, nil
	// for a stack made any other way.
	BroughtFrom *ComposeApp `json:"brought_from,omitempty"`
}

// ComposeApp is a Compose project, or the Services of it, none for all.
type ComposeApp struct {
	Project  string   `json:"project"`
	Services []string `json:"services,omitempty"`
}

// SameFiles names commits, as deploy records do, that have exactly the files of
// Commit: those the stack was at before its repository moved.
type SameFiles struct {
	Commit  string   `json:"commit"`
	Earlier []string `json:"earlier"`
}

// AtCommit reports whether revision, of a deploy record, has the files of commit,
// which the stack is at.
func (s *Stack) AtCommit(revision, commit string) bool {
	return revision == commit || s.SameFiles != nil && s.SameFiles.Commit == commit && slices.Contains(s.SameFiles.Earlier, revision)
}

// Approval is who last turned Needs a second person on or off, and when. It is
// kept when off, so that the stack can say who turned it off.
type Approval struct {
	Required bool      `json:"required"`
	By       string    `json:"by"`
	At       time.Time `json:"at"`
}

// EffectiveEntrypoint reports the filename used to read the workspace configuration.
// It does not change the stored entrypoint.
func (s *Stack) EffectiveEntrypoint() string {
	return entrypointOrDefault(s.Entrypoint)
}

// Recipe represents a reusable Pkl fragment stored in the recipes library.
type Recipe struct {
	Slug        string    `json:"slug"`
	Name        string    `json:"name"`
	Category    string    `json:"category"`
	Description string    `json:"description"`
	Body        string    `json:"body,omitempty"` // populated by Get(); omitted in List()
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// ErrRecipeNotFound indicates that no recipe metadata was found for a slug.
var ErrRecipeNotFound = errors.New("recipe not found")

// RecipeStore manages the recipe library.
type RecipeStore interface {
	// List returns all recipes.
	List() ([]*Recipe, error)

	// ListByCategory returns recipes grouped by category.
	ListByCategory() (map[string][]*Recipe, error)

	// Get returns a single recipe by slug, including its body.
	Get(slug string) (*Recipe, error)

	// Create adds a new recipe.
	Create(name, category, description, body string) (*Recipe, error)

	// Update rewrites the body of an existing recipe.
	Update(slug, body string) (*Recipe, error)

	// UpdateMeta changes the metadata fields of an existing recipe. An absent
	// recipe returns ErrRecipeNotFound or wraps it.
	UpdateMeta(slug, name, category, description string) (*Recipe, error)

	// Delete removes a recipe.
	Delete(slug string) error
}

// MaxFileBytes is the most a stack's source may hold in all, and so the most
// one file can be.
const MaxFileBytes = maxSourceSize

// ContentHash names what a file holds, so that a save can say which content it
// was made from.
func ContentHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
