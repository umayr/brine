package webhooks

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
)

// Alerts tell a person when something needs them. They are made from the
// events of the outbox, in the transaction that stores each one, and sent by
// the delivery worker. A destination's address and key are sealed like signing
// keys and never read back.

const alertSchema = `CREATE TABLE IF NOT EXISTS alert_destinations(id TEXT PRIMARY KEY,config BLOB NOT NULL,secret BLOB NOT NULL,attempts INTEGER NOT NULL DEFAULT 0,next_at INTEGER NOT NULL DEFAULT 0,error TEXT NOT NULL DEFAULT '',failed INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS alert_items(id INTEGER PRIMARY KEY AUTOINCREMENT,destination TEXT NOT NULL,subject TEXT NOT NULL,body BLOB NOT NULL,due INTEGER NOT NULL,claimed INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS alert_state(destination TEXT NOT NULL,subject TEXT NOT NULL,state TEXT NOT NULL,PRIMARY KEY(destination,subject));`

// alerts are the destinations, and what waits for each.
type alerts struct {
	*database
	*senders
	lost  atomic.Bool
	pause atomic.Int64 // no alert is sent before this time
	// fileNames are of the destinations of the settings file. It is set once,
	// before anything reads it.
	fileNames map[string]bool
	// since is when each trouble that has to last was first seen.
	troubles sync.Mutex
	since    map[string]time.Time
}

// The kinds of destination.
const (
	AlertNtfy     = "ntfy"
	AlertPushover = "pushover"
	AlertDiscord  = "discord"
	AlertSlack    = "slack"
	AlertEmail    = "email"
	AlertWebhook  = "webhook"
)

// AlertKind is one thing a destination can be told about.
type AlertKind struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Default bool   `json:"default"`
}

var builtinAlerts = []AlertKind{
	{"deploy_failed", "A deploy failed or its outcome is unknown", true},
	{"job_failed", "A job failed", true},
	{"job_overdue", "A scheduled job or save was missed", true},
	{"app_broke", "An app broke, and is fine again", true},
	{"rollback", "An update was rolled back", true},
	{"host", "A host is gone for 5 minutes, and back", true},
	{"disk_full", "A disk is 90% full", true},
	{"backup_failed", "A backup failed or is overdue", true},
	{"snapshot_failed", "A snapshot save failed", true},
	{"schedule_skipped", "A scheduled run was skipped", true},
	{"auto_deploy_waiting", "An automatic deploy is waiting for you", true},
	// A run waits without a time limit, so someone has to hear of it.
	{RoutineAsking, "A routine asks what to do", true},
	{"not_now", "An app has said not now for a day", true},
	{"deploy_succeeded", "A deploy succeeded", false},
}

// silentTypes are the event types that are not a kind of alert of their own:
// those the built-in kinds are made from, and everyday records. A type in the
// Catalog that is not listed here is offered as a kind under its own name, so
// a new event needs no change to alerts. Its producer publishes it once for
// each change.
var silentTypes = []string{
	OperationAccepted, OperationStarted, OperationCompleted, OperationUnknown, OperationRejected,
	"stack.created", "stack.updated", "stack.deleted",
	"git.sync.started", "git.sync.completed", "git.sync.failed", "git.sync.outcome_unknown",
	"target.enrolled", "target.updated", "target.removed", "target.connectivity_changed", "target.capabilities_changed",
	"container.state_changed", "container.health_changed", "stack.health_changed", "webhook.test",
	"schedule.skipped", "brine.backup_succeeded", "brine.backup_failed",
	"stack.broken", "stack.recovered", MoveWaiting, StorageLate, StorageBack, RestartsSpent, RoutineAsking,
}

// approvalWaiting is the event of a plan left for a second person.
const approvalWaiting = "deploy.waiting_for_approval"

// AlertKinds is every kind a destination can choose.
func AlertKinds() []AlertKind {
	out := slices.Clone(builtinAlerts)
	for _, t := range Catalog {
		if !slices.Contains(silentTypes, t) {
			out = append(out, AlertKind{ID: t, Label: typeWords(t)})
		}
	}
	return out
}

// eventWords says each type of event in words.
var eventWords = map[string]string{
	OperationAccepted:             "An operation was accepted",
	OperationStarted:              "An operation started",
	OperationCompleted:            "An operation ended",
	OperationRejected:             "An operation was refused",
	OperationUnknown:              "An operation's outcome is unknown",
	approvalWaiting:               "A deploy waits for approval",
	MoveWaiting:                   "A move needs you",
	"stack.created":               "A stack was added",
	"stack.updated":               "A stack was changed",
	"stack.deleted":               "A stack was deleted",
	"git.sync.started":            "A Git sync started",
	"git.sync.completed":          "A Git sync ended",
	"git.sync.failed":             "A Git sync failed",
	"git.sync.outcome_unknown":    "A Git sync's outcome is unknown",
	"target.enrolled":             "A host was added",
	"target.updated":              "A host was changed",
	"target.removed":              "A host was removed",
	"target.connectivity_changed": "A host is gone, or back",
	"target.capabilities_changed": "What a host can do changed",
	"container.state_changed":     "A container started or stopped",
	"container.health_changed":    "A container's health changed",
	"stack.health_changed":        "A stack's health changed",
	"webhook.test":                "A test",
	"image.update_available":      "A newer image exists",
	"image.pin_outdated":          "A pinned image is behind its tag",
	"image.version_available":     "A later version exists",
	"stack.broken":                "An app broke",
	"stack.recovered":             "An app is fine again",
	StorageLate:                   "An app waits for its storage",
	StorageBack:                   "An app's storage is back",
	RestartsSpent:                 "An app is still unhealthy after its restarts",
	"schedule.skipped":            "A scheduled run was skipped",
	RoutineAsking:                 "A routine asks what to do",
	"brine.backup_succeeded":      "Brine's own backup succeeded",
	"brine.backup_failed":         "Brine's own backup failed",
}

// typeWords are a type's words. One without any reads "stack.update_available" as
// "Update available".
func typeWords(t string) string {
	if words := eventWords[t]; words != "" {
		return words
	}
	words := strings.ReplaceAll(t[strings.LastIndex(t, ".")+1:], "_", " ")
	if words == "" {
		return t
	}
	return strings.ToUpper(words[:1]) + words[1:]
}

// EventLabels are the words for every type in the Catalog.
func EventLabels() map[string]string {
	labels := map[string]string{}
	for _, t := range Catalog {
		labels[t] = typeWords(t)
	}
	return labels
}

// AlertDestination is what may be shown of a destination.
type AlertDestination struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Address is shown for ntfy, webhook and e-mail, where it is the mail server.
	// The others' addresses are keys.
	Address string `json:"address,omitempty"`
	// Private says the owner allowed this address on this machine or a private
	// network, also over plain HTTP. Nothing is then sent anywhere else.
	Private bool `json:"private,omitempty"`
	// Mail is the rest of an e-mail destination, and nil for every other.
	Mail  *AlertMail `json:"mail,omitempty"`
	Kinds []string   `json:"kinds"`
	// Stacks, by identity, and Groups limit what is told to what is of one of
	// them. With neither, everything chosen is told.
	Stacks []string `json:"stacks,omitempty"`
	Groups []string `json:"groups,omitempty"`
	// Origin is where the owner reaches Brine, for the links in messages.
	Origin string `json:"-"`
	// Look is how the browser that saved the destination shows Brine.
	Look Appearance `json:"-"`
	// FromFile says the settings file has the destination.
	FromFile bool `json:"from_file,omitempty"`
	// HasKey says a key or password is saved for it.
	HasKey bool `json:"-"`
	// Error says why the last message was not delivered, and is empty once
	// one was.
	Error string `json:"error,omitempty"`
	// Broken says the saved destination cannot be read: nothing is sent to it,
	// and it can only be deleted.
	Broken   bool      `json:"broken,omitempty"`
	FailedAt time.Time `json:"failed_at,omitzero"`
	Waiting  int       `json:"waiting"`
}

var alertLabels = map[string]string{AlertNtfy: "ntfy", AlertPushover: "Pushover", AlertDiscord: "Discord", AlertSlack: "Slack", AlertEmail: "E-mail", AlertWebhook: "Webhook"}

// AlertLabel is a kind of destination's name.
func AlertLabel(kind string) string { return alertLabels[kind] }

// AlertInput is what the owner sends. Address is the topic or endpoint URL,
// the webhook URL of Discord and Slack, or the Pushover user key. Key is the
// ntfy or webhook access token (optional) or the Pushover API token. For e-mail
// they are the mail server and the password, and Mail holds the rest. When
// editing, an empty Address or Key keeps what is saved.
type AlertInput struct {
	ID, Name, Kind, Address, Key, Origin string
	Private                              bool // ntfy, webhook and e-mail only
	Mail                                 MailInput
	Look                                 Appearance
	Kinds                                []string
	Stacks, Groups                       []string
}

type alertSecret struct{ URL, Key, User string }

const (
	maxDestinations = 20
	maxAlertItems   = 200 // waiting for one destination
	maxAlertKinds   = 64
)

// AlertInvalid is a fixed sentence about an input. It never repeats a value.
type AlertInvalid string

func (e AlertInvalid) Error() string { return string(e) }
func (e AlertInvalid) Unwrap() error { return ErrInvalid }

func printable(s string, limit int) bool {
	return len(s) <= limit && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f })
}

// apply checks in against what is saved and returns what to save.
func (in AlertInput) apply(old AlertDestination, secret alertSecret) (AlertDestination, alertSecret, error) {
	d := old
	d.ID, d.Origin, d.Look = in.ID, in.Origin, in.Look.known()
	if d.ID == "" {
		d.Kind = in.Kind
	} else if in.Kind != "" && in.Kind != d.Kind {
		return d, secret, AlertInvalid("A destination's kind cannot be changed.")
	}
	label := alertLabels[d.Kind]
	if label == "" {
		return d, secret, AlertInvalid("Choose a kind.")
	}
	if d.Name = strings.TrimSpace(in.Name); d.Name == "" {
		d.Name = label
	}
	if len(d.Name) > 60 {
		return d, secret, AlertInvalid("The name is too long.")
	}
	address, key := strings.TrimSpace(in.Address), strings.TrimSpace(in.Key)
	// A mail password may hold spaces, and is checked by applyMail.
	if !printable(address, 2048) || d.Kind != AlertEmail && !printable(key, 512) {
		return d, secret, AlertInvalid("The address and key may not contain spaces.")
	}
	switch d.Kind {
	case AlertEmail:
		var e error
		if d.Mail, secret, e = in.applyMail(old, secret, address); e != nil {
			return d, secret, e
		}
		d.Private = in.Private
	case AlertPushover:
		if address != "" {
			secret.User = address
		}
		if key != "" {
			secret.Key = key
		}
		if secret.User == "" || secret.Key == "" {
			return d, secret, AlertInvalid("Enter the user key and the API token.")
		}
	default:
		if address != "" && address != secret.URL {
			// A saved key is never sent to a new address.
			secret.URL, secret.Key = address, ""
		}
		if key != "" && (d.Kind == AlertNtfy || d.Kind == AlertWebhook) {
			secret.Key = key
		}
		d.Private = in.Private && (d.Kind == AlertNtfy || d.Kind == AlertWebhook)
		if validateDestination(secret.URL, d.Private) != nil {
			if d.Private {
				return d, secret, AlertInvalid("Enter an http or https address on this machine or a private network, without a user name, query or fragment.")
			}
			why := "Enter an https address without a user name, query or fragment."
			// Only these two kinds have the switch.
			if d.Kind == AlertNtfy || d.Kind == AlertWebhook {
				why += " For one on your own network, turn on “On this machine or a private network”."
			}
			return d, secret, AlertInvalid(why)
		}
	}
	d.Address = ""
	if d.Kind == AlertNtfy || d.Kind == AlertWebhook || d.Kind == AlertEmail {
		d.Address = secret.URL
	}
	d.Kinds = []string{}
	for _, kind := range in.Kinds {
		// A kind saved before and no longer known is kept.
		known := slices.ContainsFunc(AlertKinds(), func(k AlertKind) bool { return k.ID == kind }) || slices.Contains(old.Kinds, kind)
		if !known {
			return d, secret, AlertInvalid("Unknown kind of alert.")
		}
		if !slices.Contains(d.Kinds, kind) {
			d.Kinds = append(d.Kinds, kind)
		}
	}
	if len(d.Kinds) == 0 || len(d.Kinds) > maxAlertKinds {
		return d, secret, AlertInvalid("Choose what to be told about.")
	}
	d.Stacks, d.Groups = compact(in.Stacks), compact(in.Groups)
	if len(d.Stacks) > maxAlertLimits || len(d.Groups) > maxAlertLimits {
		return d, secret, AlertInvalid("Choose fewer stacks and groups.")
	}
	return d, secret, nil
}

const maxAlertLimits = 200

// compact is values in order, each once.
func compact(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return slices.Compact(out)
}

// about reports whether d is told of something of the stack, "" for what is of
// none. Where a group cannot be read, more is told rather than less.
func (s *alerts) about(d AlertDestination, stackID string) bool {
	if len(d.Stacks)+len(d.Groups) == 0 {
		return true
	}
	if stackID == "" {
		return false
	}
	if slices.Contains(d.Stacks, stackID) {
		return true
	}
	for _, group := range d.Groups {
		if s.cfg.GroupStacks == nil {
			return true
		}
		stacks, err := s.cfg.GroupStacks(group)
		if err != nil || slices.Contains(stacks, stackID) {
			return true
		}
	}
	return false
}

type alertConfig struct {
	AlertDestination
	Origin string     `json:"origin"`
	Look   Appearance `json:"look,omitzero"`
}

const unreadableDestination = "Cannot be read; delete it and add it again."

// savedDestination is one stored destination. A damaged one is Broken and has
// nothing but what names it.
type savedDestination struct {
	AlertDestination
	secret   alertSecret
	sealed   []byte
	attempts int
	nextAt   int64
}

var destinationID = regexp.MustCompile(`^al_[0-9a-f]{32}$`)

// destinations reads every destination, oldest first. A damaged row does not
// keep the others from being read.
func (s *alerts) destinations(ctx context.Context, q querier) ([]savedDestination, error) {
	type stored struct {
		savedDestination
		row, failed int64
		waiting     int
		id, reason  string
		config      []byte
	}
	rows, e := all(ctx, q, func(d *stored) []any {
		return []any{&d.row, &d.id, &d.config, &d.sealed, &d.attempts, &d.nextAt, &d.reason, &d.failed, &d.waiting}
	}, `SELECT rowid,CASE WHEN typeof(id)='text' THEN id ELSE '' END,config,secret,
 CASE WHEN typeof(attempts)='integer' THEN attempts ELSE -1 END,CASE WHEN typeof(next_at)='integer' THEN next_at ELSE -1 END,
 CAST(error AS TEXT),CASE WHEN typeof(failed)='integer' THEN failed ELSE -1 END,
 (SELECT COUNT(*) FROM alert_items i WHERE i.destination=d.id) FROM alert_destinations d ORDER BY rowid`)
	var out []savedDestination
	for _, d := range rows {
		var c alertConfig
		parsed := json.Unmarshal(d.config, &c) == nil
		sound := parsed && destinationID.MatchString(d.id) && c.ID == d.id && alertLabels[c.Kind] != "" && (c.Kind != AlertEmail || c.Mail != nil) && d.attempts >= 0 && d.nextAt >= 0 && d.failed >= 0
		if sound {
			plain, e := s.unseal(d.sealed)
			sound = e == nil && json.Unmarshal(plain, &d.secret) == nil
			clear(plain)
		}
		if sound {
			d.AlertDestination = c.AlertDestination
			d.Origin, d.Look, d.Error = c.Origin, c.Look, d.reason
			d.HasKey = d.secret.Key != ""
			if d.failed > 0 {
				d.FailedAt = time.UnixMilli(d.failed).UTC()
			}
		} else {
			d.AlertDestination = AlertDestination{ID: d.id, Name: "A destination", Broken: true, Error: unreadableDestination}
			if parsed && c.Name != "" {
				d.Name = c.Name
			}
			if !destinationID.MatchString(d.id) {
				d.ID = "row-" + strconv.FormatInt(d.row, 10)
			}
		}
		d.Waiting = d.waiting
		if !d.FromFile && s.fileNames[d.Name] {
			continue
		}
		out = append(out, d.savedDestination)
	}
	return out, e
}

func (s *alerts) alertDestination(ctx context.Context, id string) (savedDestination, error) {
	all, e := s.destinations(ctx, s.db)
	if e != nil {
		return savedDestination{}, e
	}
	for _, d := range all {
		if d.ID != id {
			continue
		}
		if d.Broken {
			return d, AlertInvalid(unreadableDestination)
		}
		return d, nil
	}
	return savedDestination{}, ErrNotFound
}

// AlertDestinations lists the destinations, oldest first.
func (s *alerts) AlertDestinations(ctx context.Context) ([]AlertDestination, error) {
	all, e := s.destinations(ctx, s.db)
	if e != nil {
		return nil, e
	}
	out := []AlertDestination{}
	for _, d := range all {
		// Where the owner reaches Brine is not part of what is shown.
		d.Origin, d.Look = "", Appearance{}
		out = append(out, d.AlertDestination)
	}
	return out, nil
}

// SaveAlertDestination adds a destination, or changes the one with in.ID.
func (s *alerts) SaveAlertDestination(ctx context.Context, in AlertInput) (AlertDestination, error) {
	var old AlertDestination
	var secret alertSecret
	if in.ID != "" {
		saved, e := s.alertDestination(ctx, in.ID)
		if e != nil {
			return old, e
		}
		old, secret = saved.AlertDestination, saved.secret
	}
	if old.FromFile {
		return old, AlertInvalid("Set by file: change it there.")
	}
	d, secret, e := in.apply(old, secret)
	if e != nil {
		return d, e
	}
	if s.fileNames[d.Name] {
		return d, AlertInvalid("The settings file has a destination of this name.")
	}
	sealed := s.seal(marshal(secret))
	e = s.inTx(ctx, func(tx *sql.Tx) error {
		if d.ID == "" {
			if n, e := count(ctx, tx, "SELECT COUNT(*) FROM alert_destinations"); e != nil || n >= maxDestinations {
				return cmp.Or(e, ErrCapacity)
			}
			d.ID = newID("al_")
		}
		// A change gives what waits a fresh set of attempts.
		return write(ctx, tx, `INSERT INTO alert_destinations(id,config,secret) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET config=excluded.config,secret=excluded.secret,attempts=0,next_at=0`, d.ID, marshal(alertConfig{AlertDestination: d, Origin: d.Origin, Look: d.Look}), sealed)
	})
	return d, e
}

// DeleteAlertDestination forgets a destination, its keys and what waits for it.
func (s *alerts) DeleteAlertDestination(ctx context.Context, id string) error {
	all, e := s.destinations(ctx, s.db)
	if e != nil {
		return e
	}
	if slices.ContainsFunc(all, func(d savedDestination) bool { return d.ID == id && d.FromFile }) {
		return AlertInvalid("Set by file: change it there.")
	}
	return s.deleteDestination(ctx, id)
}

func (s *alerts) deleteDestination(ctx context.Context, id string) error {
	// A damaged row may have no readable ID; it is named by its place.
	column := "id"
	if row, ok := strings.CutPrefix(id, "row-"); ok {
		column, id = "rowid", row
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if n, e := changed(ctx, tx, "DELETE FROM alert_destinations WHERE "+column+"=?", id); e != nil || n == 0 {
			return cmp.Or(e, ErrNotFound)
		}
		if e := write(ctx, tx, "DELETE FROM alert_items WHERE destination=?", id); e != nil {
			return e
		}
		return write(ctx, tx, "DELETE FROM alert_state WHERE destination=?", id)
	})
}

// alertItem is one line of a message. It holds names and fixed words only.
type alertItem struct {
	Kind     string   `json:"kind"`
	Type     string   `json:"type"`
	State    string   `json:"state,omitempty"`
	Stack    Resource `json:"stack"`
	Target   Resource `json:"target"`
	Action   string   `json:"action,omitempty"`
	Services []string `json:"services,omitempty"`
	// ServiceWords are what is wrong with each of Services of a broken app.
	ServiceWords []string `json:"service_words,omitempty"`
	Job          string   `json:"job,omitempty"`
	Why          string   `json:"why,omitempty"`
	Run          bool     `json:"run,omitempty"`
	// Routine is the routine that asks.
	Routine Resource `json:"routine,omitzero"`
}

// alertChange is what one event means for alerts.
type alertChange struct {
	// kinds the event is, the one that says most first. A destination is told
	// once, as the first of these it chose.
	kinds   []string
	subject string // what has a state; empty has none and is always told
	state   string
	clears  []string // subjects that are well again
	back    bool     // a host is connected again
	hold    time.Duration
	item    alertItem
	// passes is a reason that goes away by itself: it is told only when it is
	// still there after waitingGrace.
	passes bool
	// resolved is the start of the subjects that are over.
	resolved string
	// run is set for a job, which is news when it is another run.
	run *jobRun
	// quiet is kept as told and not told.
	quiet bool
	// unless is a subject that, while it has a state, told this already.
	unless string
}

// waitingGrace is how long a passing reason holds an automatic deploy before
// it is told.
const waitingGrace = 10 * time.Minute

var passingReasons = []string{"stack_busy", "host_busy", "host_unavailable", "host_not_ready", "registry_unavailable", "review_replaced", "git_pull_failed", ReasonNeverStarted}

func waitingPrefix(stackID string) string { return "waiting|" + stackID + "|" }

// waitingChange is an automatic deploy refused before anything was sent, told
// once for each stack and reason until a deploy succeeds.
func waitingChange(stack, target Resource, reason string) alertChange {
	return alertChange{kinds: []string{"auto_deploy_waiting"}, subject: waitingPrefix(stack.ID) + reason, state: "told", passes: slices.Contains(passingReasons, reason),
		item: alertItem{Type: "auto_deploy", State: reason, Stack: stack, Target: target, Action: "deploy"}}
}

// hostGrace is how long a host is gone before it is told.
const hostGrace = 5 * time.Minute

// ToldAsHeld reports a refusal over a held source that is told by what was asked
// for. A trigger that does something other than deploy is refused so as well
// while the stack's source is held. A deploy or update is told as one that
// waits, and a save as a backup that failed.
func ToldAsHeld(e Event) bool {
	return e.Type == OperationRejected && hostdeploy.SourceHold(e.Reason) && !slices.Contains([]string{"deploy", "update", ActionBackup}, e.Action)
}

func alertChanges(e Event) []alertChange {
	item := alertItem{Type: e.Type, Stack: e.Stack, Target: e.Target, Action: e.Action}
	where := e.Stack.ID + "|" + e.Target.ID
	one := func(c alertChange) []alertChange { c.item = item; return []alertChange{c} }
	// Work that is told not now is made again, and nothing is wrong yet: its
	// finding says when it has gone on for a day.
	if e.Type == OperationRejected && e.Reason == ReasonNotNow {
		return nil
	}
	switch e.Type {
	case OperationCompleted, OperationUnknown, OperationRejected:
		if e.Reason == ReasonMaintenance {
			return nil
		}
		succeeded := e.Type == OperationCompleted && e.Outcome == OutcomeSuccess
		unknown := e.Type == OperationUnknown
		c := alertChange{}
		for _, x := range e.Snapshots {
			if x.Operation == "save" && (x.State == "failed" || x.State == "unknown") {
				item.Services = append(item.Services, x.Service)
				item.State = x.State
			}
		}
		if len(item.Services) > 0 {
			c.kinds, c.state = []string{"snapshot_failed"}, "snapshot_"+item.State
		}
		if succeeded {
			c.clears = []string{"schedule|" + where + "|" + e.Action}
		}
		state := "failed"
		switch {
		case unknown:
			state = "unknown"
		case e.Type == OperationRejected:
			state = "rejected"
		case e.Reason == "rolled_back":
			state = "rolled_back"
		}
		if ToldAsHeld(e) {
			c := waitingChange(e.Stack, e.Target, e.Reason)
			c.subject += "|" + e.Action
			c.item.Action = e.Action
			return []alertChange{c}
		}
		switch e.Action {
		case "deploy", "update":
			if e.Reason == ReasonStackStopped {
				return nil
			}
			// Only Dill declines what was sent. Any other refusal is of a
			// trigger's deploy, which nobody is watching.
			if e.Type == OperationRejected && e.Reason != "target_declined" && e.Reason != "check_failed" {
				return []alertChange{waitingChange(e.Stack, e.Target, e.Reason)}
			}
			c.subject = "deploy|" + where
			if succeeded {
				c.clears = append(c.clears, c.subject)
				c.resolved = waitingPrefix(e.Stack.ID)
				if len(c.kinds) == 0 {
					c.kinds, c.subject, item.State = []string{"deploy_succeeded"}, "", "succeeded"
				}
				break
			}
			if state == "rolled_back" {
				c.kinds = append(c.kinds, "rollback")
			}
			c.kinds = append(c.kinds, "deploy_failed")
			// Another version that fails is news.
			c.state, item.State = state+"|"+e.Version, state
		case ActionBackup:
			// A save that was skipped is not a failed one.
			if e.Reason == ReasonNothingRunning {
				return nil
			}
			c.subject = "backup|" + where
			if succeeded {
				c.clears = append(c.clears, c.subject)
				break
			}
			c.kinds = append(c.kinds, "backup_failed")
			c.state, item.State = state, state
		default:
			c.subject = "snapshot|" + where
		}
		return one(c)
	case MoveWaiting:
		return one(alertChange{kinds: []string{"deploy_failed"}})
	case "stack.broken":
		item.Services, item.ServiceWords, item.State = e.Services, e.ServiceWords, "broken"
		return one(alertChange{kinds: []string{"app_broke"}, subject: appSubject(e.Stack.ID, e.Target.ID), state: strings.Join(e.Services, ",")})
	case "stack.recovered":
		item.State = "fine"
		return one(alertChange{kinds: []string{"app_broke"}, subject: appSubject(e.Stack.ID, e.Target.ID), back: true})
	case StorageLate:
		item.Services, item.State = e.Services, e.Reason
		return one(alertChange{kinds: []string{"app_broke"}, subject: storageSubject(e.Stack.ID, e.Target.ID), state: e.Reason})
	case StorageBack:
		item.State = "fine"
		return one(alertChange{kinds: []string{"app_broke"}, subject: storageSubject(e.Stack.ID, e.Target.ID), back: true})
	case RestartsSpent:
		// Over when the app is, which is told as it is of any broken one.
		item.Services, item.State = e.Services, "spent"
		return one(alertChange{kinds: []string{"app_broke"}, subject: appSubject(e.Stack.ID, e.Target.ID), state: "spent"})
	case RoutineAsking:
		// Each question is told once.
		item.Routine = e.Source
		return one(alertChange{kinds: []string{e.Type}, subject: "routine|" + e.Source.ID, state: e.ID})
	case "schedule.skipped":
		return one(alertChange{kinds: []string{"schedule_skipped"}, subject: "schedule|" + where + "|" + e.Action, state: "skipped"})
	case "brine.backup_failed":
		return one(alertChange{kinds: []string{"backup_failed"}, subject: BrineBackupSubject, state: "failed"})
	case "brine.backup_succeeded":
		return one(alertChange{clears: []string{BrineBackupSubject}})
	case "target.connectivity_changed":
		if e.Target.Kind != "host" || e.Observation == nil {
			return nil
		}
		c := alertChange{kinds: []string{"host"}, subject: "host|" + e.Target.ID}
		switch {
		case e.Observation.Current.Availability == Unavailable:
			c.state, c.hold, item.State = "gone", hostGrace, "gone"
		case e.Observation.Current.Availability == Reported:
			c.back, item.State = true, "back"
		default:
			return nil
		}
		return one(c)
	}
	if slices.Contains(silentTypes, e.Type) {
		return nil
	}
	return one(alertChange{kinds: []string{e.Type}})
}

// recordAlerts records what changes mean for each destination inside tx. A
// failure of the alert tables is undone, logged and shown, and leaves the rest
// of tx as it was.
func (s *alerts) recordAlerts(ctx context.Context, tx *sql.Tx, changes []alertChange) {
	if len(changes) == 0 {
		return
	}
	if write(ctx, tx, "SAVEPOINT alerts") != nil {
		s.alertLost()
		return
	}
	if s.alertsTx(ctx, tx, changes) != nil {
		s.alertLost()
		_ = write(ctx, tx, "ROLLBACK TO alerts")
	}
	_ = write(ctx, tx, "RELEASE alerts")
}

func (s *alerts) alertLost() {
	if !s.lost.Swap(true) {
		log.Print("alerts: an alert could not be recorded or sent; check the webhook storage")
	}
}

// AlertsLost says an alert was lost since the last one that was delivered.
func (s *alerts) AlertsLost() bool { return s.lost.Load() }

func (s *alerts) alertsTx(ctx context.Context, tx *sql.Tx, changes []alertChange) error {
	all, e := s.destinations(ctx, tx)
	if e != nil {
		return e
	}
	for _, d := range all {
		if d.Broken {
			continue
		}
		for _, change := range changes {
			if e = s.alertOne(ctx, tx, d.AlertDestination, change); e != nil {
				return e
			}
		}
	}
	return nil
}

// AutoDeployRefused records that an automatic deploy of stack was refused,
// for a fixed reason, before anything was sent.
func (s *alerts) AutoDeployRefused(ctx context.Context, stack, target Resource, reason string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		s.recordAlerts(ctx, tx, []alertChange{waitingChange(stack, target, reason)})
		return nil
	})
}

// AutoDeployPassed forgets the passing reasons of a stack whose pass was not
// refused, so their time starts again.
func (s *alerts) AutoDeployPassed(ctx context.Context, stackID string) error {
	prefix := waitingPrefix(stackID)
	return write(ctx, s.db, "DELETE FROM alert_state WHERE substr(subject,1,?)=? AND state LIKE 'since:%'", len(prefix), prefix)
}

// alertOne records what one change means for one destination.
func (s *alerts) alertOne(ctx context.Context, tx *sql.Tx, d AlertDestination, c alertChange) error {
	if e := settleAlerts(ctx, tx, d.ID, c); e != nil {
		return e
	}
	// Said once: a destination told of every waiting plan hears of an automatic
	// one from that.
	if c.item.Type == "auto_deploy" && c.item.State == ReasonApprovalWaiting && slices.Contains(d.Kinds, approvalWaiting) {
		return nil
	}
	chosen := slices.IndexFunc(c.kinds, func(kind string) bool { return slices.Contains(d.Kinds, kind) })
	if chosen < 0 || !s.about(d, c.item.Stack.ID) {
		return nil
	}
	if c.unless != "" {
		var told string
		if e := ifAny(one(ctx, tx, "SELECT state FROM alert_state WHERE destination=? AND subject=?", d.ID, c.unless).into(&told)); e != nil || told != "" {
			return e
		}
	}
	item := c.item
	item.Kind = c.kinds[chosen]
	if news, e := s.isNews(ctx, tx, d.ID, item.Kind, c); e != nil || !news {
		return e
	}
	if n, e := count(ctx, tx, "SELECT COUNT(*) FROM alert_items WHERE destination=?", d.ID); e != nil || n >= maxAlertItems {
		return e
	}
	return write(ctx, tx, "INSERT INTO alert_items(destination,subject,body,due) VALUES(?,?,?,?)", d.ID, c.subject, marshal(item), encodeTime(s.now().Add(c.hold)))
}

// settleAlerts forgets the subjects that c says are over, whether or not the
// destination hears of c.
func settleAlerts(ctx context.Context, tx *sql.Tx, destination string, c alertChange) error {
	for _, subject := range c.clears {
		if e := write(ctx, tx, forgetState, destination, subject); e != nil {
			return e
		}
	}
	if c.resolved == "" {
		return nil
	}
	if e := write(ctx, tx, "DELETE FROM alert_state WHERE destination=? AND substr(subject,1,?)=?", destination, len(c.resolved), c.resolved); e != nil {
		return e
	}
	return write(ctx, tx, "DELETE FROM alert_items WHERE destination=? AND substr(subject,1,?)=? AND claimed=0", destination, len(c.resolved), c.resolved)
}

const (
	forgetState = "DELETE FROM alert_state WHERE destination=? AND subject=?"
	keepState   = "INSERT INTO alert_state(destination,subject,state) VALUES(?,?,?) ON CONFLICT(destination,subject) DO UPDATE SET state=excluded.state"
)

// isNews says whether a destination has still to be told of c, and keeps the
// state it is told of.
func (s *alerts) isNews(ctx context.Context, tx *sql.Tx, destination, kind string, c alertChange) (bool, error) {
	var was string
	if c.subject != "" {
		if e := ifAny(one(ctx, tx, "SELECT state FROM alert_state WHERE destination=? AND subject=?", destination, c.subject).into(&was)); e != nil {
			return false, e
		}
	}
	if kind == "auto_deploy_waiting" {
		// A passing reason that another has replaced did not last.
		prefix := waitingPrefix(c.item.Stack.ID)
		if e := write(ctx, tx, "DELETE FROM alert_state WHERE destination=? AND substr(subject,1,?)=? AND subject<>? AND state LIKE 'since:%'", destination, len(prefix), prefix, c.subject); e != nil {
			return false, e
		}
	}
	if c.passes && was != c.state {
		since, pending := strings.CutPrefix(was, "since:")
		first, err := strconv.ParseInt(since, 10, 64)
		if !pending || err != nil {
			return false, write(ctx, tx, keepState, destination, c.subject, "since:"+strconv.FormatInt(encodeTime(s.now()), 10))
		}
		if s.now().Sub(time.UnixMilli(first)) < waitingGrace {
			return false, nil
		}
	}
	switch {
	case c.back:
		if was == "" {
			return false, nil
		}
		if e := write(ctx, tx, forgetState, destination, c.subject); e != nil {
			return false, e
		}
		// Back before it was told to be gone: neither is said.
		n, e := changed(ctx, tx, "DELETE FROM alert_items WHERE destination=? AND subject=? AND claimed=0 AND due>?", destination, c.subject, encodeTime(s.now()))
		return n == 0, e
	case c.run != nil:
		keep, another := c.run.after(was)
		return another && !c.quiet, write(ctx, tx, keepState, destination, c.subject, keep)
	case c.state != "":
		if was == c.state {
			return false, nil
		}
		return true, write(ctx, tx, keepState, destination, c.subject, c.state)
	}
	return true, nil
}
