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
	"slices"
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
	{"rollback", "An update was rolled back", true},
	{"host", "A host is gone for 5 minutes, and back", true},
	{"backup_failed", "A backup failed", true},
	{"snapshot_failed", "A snapshot save failed", true},
	{"schedule_skipped", "A scheduled run was skipped", true},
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
}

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
	Address string   `json:"address,omitempty"`
	Kinds   []string `json:"kinds"`
	// Origin is where the owner reaches Brine, for the links in messages.
	Origin string `json:"-"`
	// Error says why the last message was not delivered, and is empty once
	// one was.
	Error    string    `json:"error,omitempty"`
	FailedAt time.Time `json:"failed_at,omitzero"`
	Waiting  int       `json:"waiting"`
}

// AlertInput is what the owner sends. Address is the topic or endpoint URL,
// the webhook URL of Discord and Slack, or the Pushover user key. Key is the
// ntfy or webhook access token (optional) or the Pushover API token. When
// editing, an empty Address or Key keeps what is saved.
type AlertInput struct {
	ID, Name, Kind, Address, Key, Origin string
	Kinds                                []string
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
	label := map[string]string{AlertNtfy: "ntfy", AlertPushover: "Pushover", AlertDiscord: "Discord", AlertSlack: "Slack", AlertWebhook: "Webhook"}[d.Kind]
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
		if ValidateDestination(secret.URL) != nil {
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
	return d, secret, nil
}

type alertConfig struct {
	AlertDestination
	Origin string `json:"origin"`
}

func (s *Service) alertDestination(ctx context.Context, id string) (AlertDestination, alertSecret, []byte, error) {
	var config, sealed []byte
	var c alertConfig
	var secret alertSecret
	e := s.db.QueryRowContext(ctx, "SELECT config,secret FROM alert_destinations WHERE id=?", id).Scan(&config, &sealed)
	if errors.Is(e, sql.ErrNoRows) {
		return c.AlertDestination, secret, nil, ErrNotFound
	}
	if e != nil || json.Unmarshal(config, &c) != nil {
		return c.AlertDestination, secret, nil, errStorage
	}
	plain, e := s.unseal(sealed)
	if e != nil {
		return c.AlertDestination, secret, nil, errStorage
	}
	defer clear(plain)
	if json.Unmarshal(plain, &secret) != nil {
		return c.AlertDestination, secret, nil, errStorage
	}
	c.AlertDestination.Origin = c.Origin
	return c.AlertDestination, secret, sealed, nil
}

// AlertDestinations lists the destinations, oldest first.
func (s *Service) AlertDestinations(ctx context.Context) ([]AlertDestination, error) {
	rows, e := s.db.QueryContext(ctx, `SELECT config,error,failed,(SELECT COUNT(*) FROM alert_items i WHERE i.destination=d.id) FROM alert_destinations d ORDER BY rowid`)
	if e != nil {
		return nil, errStorage
	}
	defer rows.Close()
	out := []AlertDestination{}
	for rows.Next() {
		var config []byte
		var c alertConfig
		var failed int64
		var reason string
		var waiting int
		if rows.Scan(&config, &reason, &failed, &waiting) != nil || json.Unmarshal(config, &c) != nil {
			return nil, errStorage
		}
		d := c.AlertDestination
		d.Error, d.Waiting = reason, waiting
		if failed > 0 {
			d.FailedAt = time.UnixMilli(failed).UTC()
		}
		out = append(out, d)
	}
	if rows.Err() != nil {
		return nil, errStorage
	}
	return out, nil
}

// SaveAlertDestination adds a destination, or changes the one with in.ID.
func (s *Service) SaveAlertDestination(ctx context.Context, in AlertInput) (AlertDestination, error) {
	var old AlertDestination
	var secret alertSecret
	if in.ID != "" {
		var e error
		if old, secret, _, e = s.alertDestination(ctx, in.ID); e != nil {
			return old, e
		}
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
	res, e := tx.ExecContext(ctx, "DELETE FROM alert_destinations WHERE id=?", id)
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
		switch e.Action {
		case "deploy", "update":
			c.subject = "deploy|" + where
			if succeeded {
				c.clears = append(c.clears, c.subject)
				if len(c.kinds) == 0 {
					c.kinds, c.subject, item.State = []string{"deploy_succeeded"}, "", "succeeded"
				}
				break
			}
			if state == "rolled_back" {
				c.kinds = append(c.kinds, "rollback")
			}
			c.kinds = append(c.kinds, "deploy_failed")
			c.state, item.State = state, state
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

// alertsTx records what an event means for each destination.
func (s *Service) alertsTx(ctx context.Context, tx *sql.Tx, event Event) error {
	changes := alertChanges(event)
	if len(changes) == 0 {
		return nil
	}
	rows, e := tx.QueryContext(ctx, "SELECT config FROM alert_destinations")
	if e != nil {
		return errStorage
	}
	var all []AlertDestination
	for rows.Next() {
		var config []byte
		var c alertConfig
		if rows.Scan(&config) != nil || json.Unmarshal(config, &c) != nil {
			rows.Close()
			return errStorage
		}
		all = append(all, c.AlertDestination)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return errStorage
	}
	for _, d := range all {
		for _, change := range changes {
			if e = s.alertOne(ctx, tx, d, change); e != nil {
				return e
			}
		}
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
	kind := ""
	for _, k := range c.kinds {
		if slices.Contains(d.Kinds, k) {
			kind = k
			break
		}
	}
	if kind == "" {
		return nil
	}
	var was string
	if c.subject != "" {
		e := tx.QueryRowContext(ctx, "SELECT state FROM alert_state WHERE destination=? AND subject=?", d.ID, c.subject).Scan(&was)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return errStorage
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
