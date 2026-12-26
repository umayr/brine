package webhooks

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"slices"

	"github.com/umayr/brine/internal/settingsfile"
)

// fromFile is r with what the settings file names in its place.
func (r Reliability) fromFile(file settingsfile.Reliability) Reliability {
	r.StartHeld = settingsfile.Or(file.StartWhenStorageIsBack, r.StartHeld)
	r.Restart = settingsfile.Or(file.RestartUnhealthy, r.Restart)
	r.Tries = settingsfile.Or(file.Tries, r.Tries)
	if file.AlertAfter != nil {
		r.AlertMinutes = file.AlertAfter.Minutes()
	}
	if file.UnhealthyFor != nil {
		r.Minutes = file.UnhealthyFor.Minutes()
	}
	return r
}

// keepSaved is r with the saved value wherever the file names one, which is
// never written over the saved one.
func (r Reliability) keepSaved(saved Reliability, file settingsfile.Reliability) Reliability {
	if file.StartWhenStorageIsBack != nil {
		r.StartHeld = saved.StartHeld
	}
	if file.RestartUnhealthy != nil {
		r.Restart = saved.Restart
	}
	if file.Tries != nil {
		r.Tries = saved.Tries
	}
	if file.AlertAfter != nil {
		r.AlertMinutes = saved.AlertMinutes
	}
	if file.UnhealthyFor != nil {
		r.Minutes = saved.Minutes
	}
	return r
}

// fileDestinationID is the ID of the destination that the settings file has
// under name, the same at every start.
func fileDestinationID(name string) string {
	sum := sha256.Sum256([]byte("settings file\x00" + name))
	return "al_" + hex.EncodeToString(sum[:16])
}

// FixAlerts makes the destinations of the settings file those given, each known
// by its name. While the file has one, a saved destination of that name is told
// nothing; it lends the file's its secret where the file names no file for one.
// Call it before Run, also with none, so that those taken out of the file go.
// An error names the destination it is about.
func (s *alerts) FixAlerts(ctx context.Context, file []AlertInput) (name string, err error) {
	saved, err := s.destinations(ctx, s.db)
	if err != nil {
		return "", err
	}
	type row struct {
		id             string
		config, sealed []byte
	}
	var rows []row
	names, ids := map[string]bool{}, map[string]bool{}
	for _, in := range file {
		var old AlertDestination
		var secret alertSecret
		if i := slices.IndexFunc(saved, func(d savedDestination) bool {
			return !d.FromFile && !d.Broken && d.Name == in.Name && d.Kind == in.Kind
		}); i >= 0 {
			old, secret = saved[i].AlertDestination, saved[i].secret
		}
		// The file cannot name which stacks, so the saved limits stay.
		in.ID, in.Stacks, in.Groups = "", old.Stacks, old.Groups
		in.Origin = cmp.Or(in.Origin, old.Origin)
		d, secret, err := in.apply(old, secret)
		if err != nil {
			return in.Name, err
		}
		d.ID, d.FromFile = fileDestinationID(in.Name), true
		names[d.Name], ids[d.ID] = true, true
		rows = append(rows, row{d.ID, marshal(alertConfig{AlertDestination: d, Origin: d.Origin}), s.seal(marshal(secret))})
	}
	others := 0
	for _, d := range saved {
		if !d.FromFile {
			others++
		}
	}
	if others+len(rows) > maxDestinations {
		return "", ErrCapacity
	}
	for _, d := range saved {
		if d.FromFile && !ids[d.ID] {
			if err := s.deleteDestination(ctx, d.ID); err != nil {
				return "", err
			}
		}
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		for _, r := range rows {
			if err := write(ctx, tx, `INSERT INTO alert_destinations(id,config,secret) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET config=excluded.config,secret=excluded.secret,attempts=0,next_at=0`, r.id, r.config, r.sealed); err != nil {
				return err
			}
		}
		return nil
	})
	s.fileNames = names
	return "", err
}

// DefaultReliability is the setting where nothing is saved.
func DefaultReliability() Reliability { return reliabilityDefaults() }
