package webhooks

// Alerts tell a person when something needs them. They are made from the
// events of the outbox, in the transaction that stores each one, and sent by
// the delivery worker. A destination's address and key are sealed like signing
// keys and never read back.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const alertSchema = `CREATE TABLE IF NOT EXISTS alert_destinations(id TEXT PRIMARY KEY,config BLOB NOT NULL,secret BLOB NOT NULL,attempts INTEGER NOT NULL DEFAULT 0,next_at INTEGER NOT NULL DEFAULT 0,error TEXT NOT NULL DEFAULT '',failed INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS alert_items(id INTEGER PRIMARY KEY AUTOINCREMENT,destination TEXT NOT NULL,subject TEXT NOT NULL,body BLOB NOT NULL,due INTEGER NOT NULL,claimed INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS alert_state(destination TEXT NOT NULL,subject TEXT NOT NULL,state TEXT NOT NULL,PRIMARY KEY(destination,subject));`

// The kinds of destination.
const (
	AlertNtfy     = "ntfy"
	AlertPushover = "pushover"
	AlertDiscord  = "discord"
	AlertSlack    = "slack"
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
	{"app_broke", "An app broke, and is fine again", true},
	{"rollback", "An update was rolled back", true},
	{"host", "A host is gone for 5 minutes, and back", true},
	{"backup_failed", "A backup failed", true},
	{"snapshot_failed", "A snapshot save failed", true},
	{"schedule_skipped", "A scheduled run was skipped", true},
	{"auto_deploy_waiting", "An automatic deploy is waiting for you", true},
	{"deploy_succeeded", "A deploy succeeded", false},
}

// silentTypes are the event types that are not a kind of alert of their own:
// those the built-in kinds are made from, and everyday records. A type in the
// Catalog that is not listed here is offered as a kind under its own name, so
// a new event needs no change to alerts. Its producer publishes it once for
// each change.
var silentTypes = []string{
	"operation.accepted", "operation.started", "operation.completed", "operation.outcome_unknown", "operation.rejected",
	"stack.created", "stack.updated", "stack.deleted", "source.revision_created", "source.restored",
	"git.sync.started", "git.sync.completed", "git.sync.failed", "git.sync.outcome_unknown",
	"target.enrolled", "target.updated", "target.removed", "target.connectivity_changed", "target.capabilities_changed",
	"container.state_changed", "container.health_changed", "stack.health_changed", "webhook.test",
	"schedule.skipped", "brine.backup_succeeded", "brine.backup_failed",
	"stack.broken", "stack.recovered", MoveWaiting, StorageLate, StorageBack, RestartsSpent,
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

// typeWords reads "stack.update_available" as "Update available".
func typeWords(t string) string {
	switch t {
	case "image.update_available":
		return "A newer image exists"
	case "image.pin_outdated":
		return "A pinned image is behind its tag"
	case "image.version_available":
		return "A later version exists"
	case approvalWaiting:
		return "A deploy waits for approval"
	}
	words := strings.ReplaceAll(t[strings.LastIndex(t, ".")+1:], "_", " ")
	if words == "" {
		return t
	}
	return strings.ToUpper(words[:1]) + words[1:]
}

// AlertDestination is what may be shown of a destination.
type AlertDestination struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Address is shown for ntfy and webhook. The others' addresses are keys.
	Address string `json:"address,omitempty"`
	// Private says the owner allowed this address on this machine or a private
	// network, also over plain HTTP. Nothing is then sent anywhere else.
	Private bool     `json:"private,omitempty"`
	Kinds   []string `json:"kinds"`
	// Stacks, by identity, and Groups limit what is told to what is of one of
	// them. With neither, everything chosen is told.
	Stacks []string `json:"stacks,omitempty"`
	Groups []string `json:"groups,omitempty"`
	// Origin is where the owner reaches Brine, for the links in messages.
	Origin string `json:"-"`
	// Error says why the last message was not delivered, and is empty once
	// one was.
	Error string `json:"error,omitempty"`
	// Broken says the saved destination cannot be read: nothing is sent to it,
	// and it can only be deleted.
	Broken   bool      `json:"broken,omitempty"`
	FailedAt time.Time `json:"failed_at,omitzero"`
	Waiting  int       `json:"waiting"`
}

var alertLabels = map[string]string{AlertNtfy: "ntfy", AlertPushover: "Pushover", AlertDiscord: "Discord", AlertSlack: "Slack", AlertWebhook: "Webhook"}

// AlertLabel is a kind of destination's name.
func AlertLabel(kind string) string { return alertLabels[kind] }

// AlertInput is what the owner sends. Address is the topic or endpoint URL,
// the webhook URL of Discord and Slack, or the Pushover user key. Key is the
// ntfy or webhook access token (optional) or the Pushover API token. When
// editing, an empty Address or Key keeps what is saved.
type AlertInput struct {
	ID, Name, Kind, Address, Key, Origin string
	Private                              bool // ntfy and webhook only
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
	d.ID, d.Origin = in.ID, in.Origin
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
	if !printable(address, 2048) || !printable(key, 512) {
		return d, secret, AlertInvalid("The address and key may not contain spaces.")
	}
	switch d.Kind {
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
			return d, secret, AlertInvalid("Enter an https address without a user name, query or fragment.")
		}
	}
	d.Address = ""
	if d.Kind == AlertNtfy || d.Kind == AlertWebhook {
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

// SetGroups is startup-only: how the stacks of a group, by identity, are read.
func (s *Service) SetGroups(stacks func(group string) ([]string, error)) { s.groupStacks = stacks }

// about reports whether d is told of something of the stack, "" for what is of
// none. Where a group cannot be read, more is told rather than less.
func (s *Service) about(d AlertDestination, stackID string) bool {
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
		if s.groupStacks == nil {
			return true
		}
		stacks, err := s.groupStacks(group)
		if err != nil || slices.Contains(stacks, stackID) {
			return true
		}
	}
	return false
}

type alertConfig struct {
	AlertDestination
	Origin string `json:"origin"`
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

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// destinations reads every destination, oldest first. A damaged row does not
// keep the others from being read.
func (s *Service) destinations(ctx context.Context, q querier) ([]savedDestination, error) {
	rows, e := q.QueryContext(ctx, `SELECT rowid,CASE WHEN typeof(id)='text' THEN id ELSE '' END,config,secret,
 CASE WHEN typeof(attempts)='integer' THEN attempts ELSE -1 END,CASE WHEN typeof(next_at)='integer' THEN next_at ELSE -1 END,
 CAST(error AS TEXT),CASE WHEN typeof(failed)='integer' THEN failed ELSE -1 END,
 (SELECT COUNT(*) FROM alert_items i WHERE i.destination=d.id) FROM alert_destinations d ORDER BY rowid`)
	if e != nil {
		return nil, errStorage
	}
	defer rows.Close()
	var out []savedDestination
	for rows.Next() {
		var row, failed int64
		var id, reason string
		var config []byte
		var d savedDestination
		var waiting int
		if rows.Scan(&row, &id, &config, &d.sealed, &d.attempts, &d.nextAt, &reason, &failed, &waiting) != nil {
			return nil, errStorage
		}
		var c alertConfig
		parsed := json.Unmarshal(config, &c) == nil
		sound := parsed && destinationID.MatchString(id) && c.ID == id && alertLabels[c.Kind] != "" && d.attempts >= 0 && d.nextAt >= 0 && failed >= 0
		if sound {
			plain, e := s.unseal(d.sealed)
			sound = e == nil && json.Unmarshal(plain, &d.secret) == nil
			clear(plain)
		}
		if sound {
			d.AlertDestination = c.AlertDestination
			d.Origin, d.Error = c.Origin, reason
			if failed > 0 {
				d.FailedAt = time.UnixMilli(failed).UTC()
			}
		} else {
			d.AlertDestination = AlertDestination{ID: id, Name: "A destination", Broken: true, Error: unreadableDestination}
			if parsed && c.Name != "" {
				d.Name = c.Name
			}
			if !destinationID.MatchString(id) {
				d.ID = "row-" + strconv.FormatInt(row, 10)
			}
		}
		d.Waiting = waiting
		out = append(out, d)
	}
	if rows.Err() != nil {
		return nil, errStorage
	}
	return out, nil
}

func (s *Service) alertDestination(ctx context.Context, id string) (savedDestination, error) {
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
func (s *Service) AlertDestinations(ctx context.Context) ([]AlertDestination, error) {
	all, e := s.destinations(ctx, s.db)
	if e != nil {
		return nil, e
	}
	out := []AlertDestination{}
	for _, d := range all {
		// Where the owner reaches Brine is not part of what is shown.
		d.Origin = ""
		out = append(out, d.AlertDestination)
	}
	return out, nil
}

// SaveAlertDestination adds a destination, or changes the one with in.ID.
func (s *Service) SaveAlertDestination(ctx context.Context, in AlertInput) (AlertDestination, error) {
	var old AlertDestination
	var secret alertSecret
	if in.ID != "" {
		saved, e := s.alertDestination(ctx, in.ID)
		if e != nil {
			return old, e
		}
		old, secret = saved.AlertDestination, saved.secret
	}
	d, secret, e := in.apply(old, secret)
	if e != nil {
		return d, e
	}
	sealed, e := s.seal(marshal(secret))
	if e != nil {
		return d, e
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return d, errStorage
	}
	defer tx.Rollback()
	if d.ID == "" {
		var count int
		if tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM alert_destinations").Scan(&count) != nil {
			return d, errStorage
		}
		if count >= maxDestinations {
			return d, ErrCapacity
		}
		d.ID = newID("al_")
	}
	config := marshal(alertConfig{AlertDestination: d, Origin: d.Origin})
	// A change gives what waits a fresh set of attempts.
	if _, e = tx.ExecContext(ctx, `INSERT INTO alert_destinations(id,config,secret) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET config=excluded.config,secret=excluded.secret,attempts=0,next_at=0`, d.ID, config, sealed); e != nil {
		return d, errStorage
	}
	if tx.Commit() != nil {
		return d, errStorage
	}
	return d, nil
}

// DeleteAlertDestination forgets a destination, its keys and what waits for it.
func (s *Service) DeleteAlertDestination(ctx context.Context, id string) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return errStorage
	}
	defer tx.Rollback()
	// A damaged row may have no readable ID; it is named by its place.
	column := "id"
	if _, ok := strings.CutPrefix(id, "row-"); ok {
		column, id = "rowid", id[len("row-"):]
	}
	res, e := tx.ExecContext(ctx, "DELETE FROM alert_destinations WHERE "+column+"=?", id)
	if e != nil {
		return errStorage
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	for _, q := range []string{"DELETE FROM alert_items WHERE destination=?", "DELETE FROM alert_state WHERE destination=?"} {
		if _, e = tx.ExecContext(ctx, q, id); e != nil {
			return errStorage
		}
	}
	if tx.Commit() != nil {
		return errStorage
	}
	return nil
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
}

// waitingGrace is how long a passing reason holds an automatic deploy before
// it is told.
const waitingGrace = 10 * time.Minute

var passingReasons = []string{"stack_busy", "host_busy", "host_unavailable", "host_not_ready", "registry_unavailable", "review_replaced", "git_pull_failed", "restart_before_execution"}

func waitingPrefix(stackID string) string { return "waiting|" + stackID + "|" }

// waitingChange is an automatic deploy refused before anything was sent, told
// once for each stack and reason until a deploy succeeds.
func waitingChange(stack, target Resource, reason string) alertChange {
	return alertChange{kinds: []string{"auto_deploy_waiting"}, subject: waitingPrefix(stack.ID) + reason, state: "told", passes: slices.Contains(passingReasons, reason),
		item: alertItem{Type: "auto_deploy", State: reason, Stack: stack, Target: target, Action: "deploy"}}
}

// hostGrace is how long a host is gone before it is told.
const hostGrace = 5 * time.Minute

func alertChanges(e Event) []alertChange {
	item := alertItem{Type: e.Type, Stack: e.Stack, Target: e.Target, Action: e.Action}
	where := e.Stack.ID + "|" + e.Target.ID
	one := func(c alertChange) []alertChange { c.item = item; return []alertChange{c} }
	switch e.Type {
	case "operation.completed", "operation.outcome_unknown", "operation.rejected":
		succeeded := e.Type == "operation.completed" && e.Outcome == "success"
		unknown := e.Type == "operation.outcome_unknown"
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
		case e.Type == "operation.rejected":
			state = "rejected"
		case e.Reason == "rolled_back":
			state = "rolled_back"
		}
		// A trigger that does something else is refused so as well while the
		// stack's source is held. A backup is told as one that failed.
		if e.Type == "operation.rejected" && (strings.HasPrefix(e.Reason, "agent_source_") || e.Reason == "repository_moved") && !slices.Contains([]string{"deploy", "update", ActionBackup}, e.Action) {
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
			if e.Type == "operation.rejected" && e.Reason != "target_declined" && e.Reason != "check_failed" {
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
		item.Services, item.State = e.Services, "broken"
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
	case "schedule.skipped":
		return one(alertChange{kinds: []string{"schedule_skipped"}, subject: "schedule|" + where + "|" + e.Action, state: "skipped"})
	case "brine.backup_failed":
		return one(alertChange{kinds: []string{"backup_failed"}, subject: "brine-backup", state: "failed"})
	case "brine.backup_succeeded":
		return one(alertChange{clears: []string{"brine-backup"}})
	case "target.connectivity_changed":
		if e.Target.Kind != "host" || e.Observation == nil {
			return nil
		}
		c := alertChange{kinds: []string{"host"}, subject: "host|" + e.Target.ID}
		switch {
		case e.Observation.Current.Availability == "unavailable":
			c.state, c.hold, item.State = "gone", hostGrace, "gone"
		case e.Observation.Current.Availability == "reported":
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
func (s *Service) recordAlerts(ctx context.Context, tx *sql.Tx, changes []alertChange) {
	if len(changes) == 0 {
		return
	}
	if _, e := tx.ExecContext(ctx, "SAVEPOINT alerts"); e != nil {
		s.alertLost()
		return
	}
	if s.alertsTx(ctx, tx, changes) != nil {
		s.alertLost()
		_, _ = tx.ExecContext(ctx, "ROLLBACK TO alerts")
	}
	_, _ = tx.ExecContext(ctx, "RELEASE alerts")
}

func (s *Service) alertLost() {
	if !s.alertsLost.Swap(true) {
		log.Print("alerts: an alert could not be recorded or sent; check the webhook storage")
	}
}

// AlertsLost says an alert was lost since the last one that was delivered.
func (s *Service) AlertsLost() bool { return s.alertsLost.Load() }

func (s *Service) alertsTx(ctx context.Context, tx *sql.Tx, changes []alertChange) error {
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
func (s *Service) AutoDeployRefused(ctx context.Context, stack, target Resource, reason string) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return errStorage
	}
	defer tx.Rollback()
	s.recordAlerts(ctx, tx, []alertChange{waitingChange(stack, target, reason)})
	if tx.Commit() != nil {
		return errStorage
	}
	return nil
}

// AutoDeployPassed forgets the passing reasons of a stack whose pass was not
// refused, so their time starts again.
func (s *Service) AutoDeployPassed(ctx context.Context, stackID string) error {
	prefix := waitingPrefix(stackID)
	if _, e := s.db.ExecContext(ctx, "DELETE FROM alert_state WHERE substr(subject,1,?)=? AND state LIKE 'since:%'", len(prefix), prefix); e != nil {
		return errStorage
	}
	return nil
}

func (s *Service) alertOne(ctx context.Context, tx *sql.Tx, d AlertDestination, c alertChange) error {
	exec := func(query string, args ...any) error {
		if _, e := tx.ExecContext(ctx, query, args...); e != nil {
			return errStorage
		}
		return nil
	}
	for _, subject := range c.clears {
		if e := exec("DELETE FROM alert_state WHERE destination=? AND subject=?", d.ID, subject); e != nil {
			return e
		}
	}
	if c.resolved != "" {
		for _, q := range []string{"DELETE FROM alert_state WHERE destination=? AND substr(subject,1,?)=?", "DELETE FROM alert_items WHERE destination=? AND substr(subject,1,?)=? AND claimed=0"} {
			if e := exec(q, d.ID, len(c.resolved), c.resolved); e != nil {
				return e
			}
		}
	}
	// Said once: a destination told of every waiting plan hears of an automatic
	// one from that.
	if c.item.Type == "auto_deploy" && c.item.State == "waiting_for_approval" && slices.Contains(d.Kinds, approvalWaiting) {
		return nil
	}
	kind := ""
	for _, k := range c.kinds {
		if slices.Contains(d.Kinds, k) {
			kind = k
			break
		}
	}
	if kind == "" || !s.about(d, c.item.Stack.ID) {
		return nil
	}
	var was string
	if c.subject != "" {
		e := tx.QueryRowContext(ctx, "SELECT state FROM alert_state WHERE destination=? AND subject=?", d.ID, c.subject).Scan(&was)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return errStorage
		}
	}
	if kind == "auto_deploy_waiting" {
		// A passing reason that another has replaced did not last.
		prefix := waitingPrefix(c.item.Stack.ID)
		if e := exec("DELETE FROM alert_state WHERE destination=? AND substr(subject,1,?)=? AND subject<>? AND state LIKE 'since:%'", d.ID, len(prefix), prefix, c.subject); e != nil {
			return e
		}
	}
	if c.passes && was != c.state {
		since, pending := strings.CutPrefix(was, "since:")
		first, err := strconv.ParseInt(since, 10, 64)
		if !pending || err != nil {
			return exec("INSERT INTO alert_state(destination,subject,state) VALUES(?,?,?) ON CONFLICT(destination,subject) DO UPDATE SET state=excluded.state", d.ID, c.subject, "since:"+strconv.FormatInt(encodeTime(s.now()), 10))
		}
		if s.now().Sub(time.UnixMilli(first)) < waitingGrace {
			return nil
		}
	}
	switch {
	case c.back:
		if was == "" {
			return nil
		}
		if e := exec("DELETE FROM alert_state WHERE destination=? AND subject=?", d.ID, c.subject); e != nil {
			return e
		}
		// Back before it was told to be gone: neither is said.
		res, e := tx.ExecContext(ctx, "DELETE FROM alert_items WHERE destination=? AND subject=? AND claimed=0 AND due>?", d.ID, c.subject, encodeTime(s.now()))
		if e != nil {
			return errStorage
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
	case c.state != "":
		if was == c.state {
			return nil
		}
		if e := exec("INSERT INTO alert_state(destination,subject,state) VALUES(?,?,?) ON CONFLICT(destination,subject) DO UPDATE SET state=excluded.state", d.ID, c.subject, c.state); e != nil {
			return e
		}
	}
	var waiting int
	if tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM alert_items WHERE destination=?", d.ID).Scan(&waiting) != nil {
		return errStorage
	}
	if waiting >= maxAlertItems {
		return nil
	}
	item := c.item
	item.Kind = kind
	return exec("INSERT INTO alert_items(destination,subject,body,due) VALUES(?,?,?,?)", d.ID, c.subject, marshal(item), encodeTime(s.now().Add(c.hold)))
}
