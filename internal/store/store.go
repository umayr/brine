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
	URL          string     `json:"url"`                    // remote clone URL
	Branch       string     `json:"branch"`                 // branch to track, default "main"
	Folder       string     `json:"folder"`                 // subfolder within repo, e.g. "stacks/web"
	ReadOnly     bool       `json:"read_only"`              // disables editor and push; brine is deploy-only
	AutoDeploy   bool       `json:"auto_deploy"`            // pull + dill up automatically on new commits
	PollInterval string     `json:"poll_interval"`          // e.g. "5m"; only used when AutoDeploy=true
	LastSyncAt   *time.Time `json:"last_sync_at,omitempty"` // set after each pull
	LastCommit   string     `json:"last_commit,omitempty"`  // short SHA of last synced commit
	SyncError    string     `json:"sync_error,omitempty"`   // last sync error message, if any
	// Repository names the connected repository the stack was added from. Its
	// checkout is then a local copy of Folder, which only Brine writes.
	Repository string `json:"repository,omitempty"`
	// Submodules has a pull fetch the submodules in Folder too.
	Submodules bool `json:"submodules,omitempty"`
}

// Stack represents a dill stack managed by brine.
type Stack struct {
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

// StackStore manages stack metadata and .pkl file storage.
type StackStore interface {
	// List returns all registered stacks.
	List() ([]*Stack, error)

	// Get returns a single stack by name. An absent stack returns ErrStackNotFound or wraps it.
	Get(name string) (*Stack, error)

	// Create registers a new stack and writes its .pkl content to disk.
	Create(name, pklContent string) (*Stack, error)

	// Update rewrites the entrypoint .pkl content for an existing stack.
	Update(name, pklContent string) (*Stack, error)

	// Delete removes the stack and all its files from disk.
	Delete(name string) error

	// ReadPkl returns the current entrypoint .pkl file content for a stack.
	ReadPkl(name string) (string, error)

	// Multi-file methods

	// Files returns all .pkl filenames in the stack directory.
	Files(name string) ([]string, error)

	// SourceFiles is Files for sending the files to be deployed: a file that
	// cannot be opened is an error naming it, not a file left out.
	SourceFiles(name string) ([]string, error)

	// SourceReport is SourceFiles with notes on what the search left out.
	SourceReport(name string) (files, notes []string, err error)

	// GitSourceFiles is SourceFiles for a Git stack's own files: links are
	// listed for the archive to judge, and any other file that cannot be opened
	// is an error naming it.
	GitSourceFiles(name string) ([]string, error)

	// ReadSourceFile is ReadFile for the files SourceFiles lists, which include
	// Pkl modules below the top level.
	ReadSourceFile(name, filename string) (string, error)

	// ReadFile returns the content of a specific file within the stack.
	ReadFile(name, filename string) (string, error)

	// WriteFile writes (or creates) a specific file within the stack.
	WriteFile(name, filename, content string) error

	// DeleteFile removes a file from the stack. Returns an error if it is the entrypoint.
	DeleteFile(name, filename string) error

	// SetEntrypoint changes the entrypoint file for the stack.
	SetEntrypoint(name, filename string) error

	// SetHost sets the paired host the stack deploys to, or "" for this
	// machine. It changes nothing on either target.
	SetHost(name, host string) error

	// SetAutoRollback sets whether automatic deploys of the stack roll back.
	SetAutoRollback(name string, on bool) error

	// SetApproval sets whether another person than the planner has to apply the
	// stack's plans, and records that by did so.
	SetApproval(name string, required bool, by string) error

	// RecordChange and RecordGlobalChange record who changed what a plan
	// reads, Changers answers who did since the last approved deploy, and
	// ChangesDeployed ends that for what such a deploy read.
	RecordChange(name, by string) error
	RecordGlobalChange(by string) error
	Changers(name string) ([]string, error)
	ChangesDeployed(name string, through time.Time) error

	AgentSources

	// Git-backed stack methods

	// CreateFromGit registers a new stack whose files live in a cloned Git repo.
	// The repo must already be cloned at the path returned by RepoDir(name).
	// entrypoint is the filename within {repoDir}/{src.Folder} to use as the pkl entrypoint.
	CreateFromGit(name string, src *GitSource, entrypoint string) (*Stack, error)

	// UpdateGitStatus records the result of the most recent git pull/sync.
	// On failure (syncErr is nonempty), commit is ignored and the last successful commit is preserved.
	UpdateGitStatus(name, commit, syncErr string, syncTime time.Time) error

	// UpdateGitSource updates the mutable git configuration fields (branch, folder,
	// auto_deploy, poll_interval). Does not affect sync status fields.
	UpdateGitSource(name string, src *GitSource) error

	// RepoDir returns the absolute path of the git clone directory for a stack.
	// Returns the computed path even before the stack is registered.
	RepoDir(name string) (string, error)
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

// BinaryFiles is a store that keeps the files of a stack as bytes: a plain file
// of a workspace stack, such as a certificate, need not be text.
type BinaryFiles interface {
	ReadFileBytes(name, filename string) ([]byte, error)
	WriteFileBytes(name, filename string, data []byte) error
}

// GitFiles reads the files of a Git stack's folder that the stack deploys.
type GitFiles interface {
	ReadGitFile(name, filename string) ([]byte, error)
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
