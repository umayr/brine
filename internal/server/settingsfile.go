package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/destinations"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/metricshistory"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/webhooks"
)

// applySettingsFile has each store read what the settings file names in place
// of what it keeps. What cannot be applied stops the start.
func (s *Server) applySettingsFile() error {
	f := s.Settings
	wrong := func(section string, err error) error { return fmt.Errorf("%s: %s: %w", f.Path, section, err) }

	if len(f.Groups) > groups.MaxGroups {
		return wrong("groups", errors.New("Brine keeps at most 20 groups"))
	}
	for name, stacks := range f.Groups {
		if err := groups.CheckFile(name, stacks); err != nil {
			return f.Mistake("groups", name, err)
		}
	}
	s.groups.Fix(f.Groups)

	if err := groups.CheckFoundations(f.Foundations); err != nil {
		return wrong("foundations", err)
	}
	s.groups.FixFoundations(f.Foundations)

	var places []destinations.Destination
	for _, name := range settingsfile.Names(f.Destinations) {
		place, err := destinations.FromFile(name, f.Destinations[name], s.connectionKind)
		if err != nil {
			return f.Mistake("destinations", name, err)
		}
		places = append(places, place)
	}
	s.destinations.Fix(places)

	if err := s.Git.Settings.Fix(f.Git); err != nil {
		return wrong("git", err)
	}
	s.deploys.Updates().Fix(f.Updates)
	if err := agents.CheckFile(f.Agents); err != nil {
		return wrong("agents", err)
	}
	s.agents.Settings.File = f.Agents
	s.limits.File = f.Limits
	if err := s.limits.CheckFile(); err != nil {
		return wrong("limits", err)
	}
	if zone := f.JobSchedules.TimeZone; zone != nil {
		if err := s.deploys.FixTimeZone(*zone); err != nil {
			return wrong("jobSchedules", err)
		}
	}
	if f.Tokens.EndAfter != nil {
		s.Auth.FixTokenDays(f.Tokens.EndAfter.Days())
	}
	if store, ok := s.history.(*metricshistory.Store); ok && f.MetricsHistory.Keep != nil {
		store.Fix(f.MetricsHistory.Keep.Days())
	}
	if err := s.applyRoutines(); err != nil {
		return err
	}
	return s.applyAlerts()
}

func (s *Server) connectionKind(connection string) (secrets.Kind, bool) {
	// One that needs its credential again counts: after a restore Brine must start.
	if p := s.secrets.Service(); p != nil {
		for _, c := range p.List() {
			if c.ID == connection && !c.LocalFiles() {
				return c.SecretKind(), true
			}
		}
	}
	return "", false
}

func (s *Server) applyAlerts() error {
	f := s.Settings
	if s.webhooks == nil {
		if len(f.Alerts) > 0 || f.Reliability != (settingsfile.Reliability{}) {
			return fmt.Errorf("%s: alerts and reliability need sign-in, and storage that can be opened; Brine's log says more", f.Path)
		}
		return nil
	}
	var list []webhooks.AlertInput
	for _, name := range settingsfile.Names(f.Alerts) {
		in, err := alertInput(name, f.Alerts[name])
		if err != nil {
			return f.Mistake("alerts", name, err)
		}
		// For the links in messages; no browser says where Brine is reached.
		in.Origin = strings.TrimSuffix(s.Config.OIDC.PublicURL, "/")
		list = append(list, in)
	}
	name, err := s.webhooks.FixAlerts(context.Background(), list)
	if err == nil {
		return nil
	}
	// A file without alerts asks nothing of what cannot be read: the start goes
	// on, and the Alerts page says so.
	if len(list) == 0 {
		log.Printf("alert destinations of an earlier settings file may remain: %v", err)
		return nil
	}
	if name == "" {
		return fmt.Errorf("%s: alerts: %w", f.Path, err)
	}
	a := f.Alerts[name]
	switch {
	case a.Kind == webhooks.AlertPushover && (a.UserKeyFile == "" || a.TokenFile == ""):
		err = fmt.Errorf("%w userKeyFile and tokenFile name the files with them", err)
	case (a.Kind == webhooks.AlertDiscord || a.Kind == webhooks.AlertSlack) && a.WebhookURLFile == "":
		err = errors.New("webhookUrlFile has to name the file with the webhook URL")
	}
	return f.Mistake("alerts", name, err)
}

// alertInput is a destination of the settings file as its form would send it,
// with its secrets read from the files it names.
func alertInput(name string, a settingsfile.Alert) (webhooks.AlertInput, error) {
	in := webhooks.AlertInput{Name: name, Kind: a.Kind, Private: a.Private}
	if strings.TrimSpace(name) != name {
		return in, errors.New("a name has no spaces around it")
	}
	// Which fields are of which kinds. One of another kind is a mistake.
	for _, field := range []struct {
		name  string
		given bool
		kinds string
	}{
		{"address", a.Address != "", "ntfy webhook"},
		{"private", a.Private, "ntfy webhook email"},
		{"tokenFile", a.TokenFile != "", "ntfy webhook pushover"},
		{"userKeyFile", a.UserKeyFile != "", "pushover"},
		{"webhookUrlFile", a.WebhookURLFile != "", "discord slack"},
		{"server", a.Server != "", "email"},
		{"port", a.Port != 0, "email"},
		{"encryption", a.Encryption != "", "email"},
		{"user", a.User != "", "email"},
		{"passwordFile", a.PasswordFile != "", "email"},
		{"from", a.From != "", "email"},
		{"to", len(a.To) > 0, "email"},
	} {
		if field.given && !slices.Contains(strings.Fields(field.kinds), a.Kind) {
			return in, fmt.Errorf("%s is not a field of %s", field.name, a.Kind)
		}
	}
	var err error
	read := func(field, path string) string {
		if path == "" || err != nil {
			return ""
		}
		var value string
		value, err = auth.ReadSecretFile(field, path)
		return value
	}
	switch a.Kind {
	case webhooks.AlertEmail:
		in.Address, in.Key = a.Server, read("passwordFile", a.PasswordFile)
		in.Mail = webhooks.MailInput{Encryption: a.Encryption, User: a.User, From: a.From, To: strings.Join(a.To, ",")}
		if a.Port != 0 {
			in.Mail.Port = fmt.Sprint(a.Port)
		}
	case webhooks.AlertPushover:
		in.Address, in.Key = read("userKeyFile", a.UserKeyFile), read("tokenFile", a.TokenFile)
	case webhooks.AlertDiscord, webhooks.AlertSlack:
		in.Address = read("webhookUrlFile", a.WebhookURLFile)
	default:
		in.Address, in.Key = a.Address, read("tokenFile", a.TokenFile)
	}
	if a.TellMeWhen != nil {
		in.Kinds = *a.TellMeWhen
	} else {
		for _, k := range webhooks.AlertKinds() {
			if k.Default {
				in.Kinds = append(in.Kinds, k.ID)
			}
		}
	}
	return in, err
}

// startedSettings is what Brine's options have of the settings file, which an
// export writes.
func startedSettings(cfg *config.Config) (f settingsfile.File) {
	on := func(is bool) *bool {
		if !is {
			return nil
		}
		return &is
	}
	text := func(is string) *string {
		if is == "" {
			return nil
		}
		return &is
	}
	f.Metrics, f.Webhooks, f.Console = on(cfg.Metrics), on(cfg.WebhooksEnabled), on(cfg.Console)
	f.MetricsHistory.Enabled = on(cfg.MetricsHistoryEnabled)
	f.Backup.Folder = text(cfg.BackupDir)
	if cfg.BackupInterval > 0 {
		every := settingsfile.Seconds(cfg.BackupInterval.Seconds())
		f.Backup.Every = &every
	}
	if cfg.BackupKeep > 0 {
		f.Backup.Keep = &cfg.BackupKeep
	}
	o := cfg.OIDC
	f.SignIn = settingsfile.SignIn{PublicURL: text(o.PublicURL), Issuer: text(o.Issuer), ClientID: text(o.ClientID), ClientSecretFile: text(o.ClientSecretFile),
		OwnerGroup: text(o.OwnerGroup), DeployerGroup: text(o.DeployerGroup), ViewerGroup: text(o.ViewerGroup), GroupsClaim: text(o.GroupsClaim)}
	return f
}
