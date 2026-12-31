package auth

import (
	"time"

	"github.com/umayr/brine/internal/store"
)

// Reach is one person who has access to a stack.
type Reach struct {
	Handle string
	// Role is set for a person who has one for every stack, and Level for one
	// whose lines cover this one.
	Role  Role
	Level Level
	// From is the line the level comes from.
	From Line
}

// Reaches lists who reaches the stack made then, without the local owner.
func (a *Authenticator) Reaches(id store.StackID, made time.Time) ([]Reach, error) {
	people, err := a.People()
	if err != nil {
		return nil, err
	}
	var out []Reach
	for _, p := range people {
		if p.Disabled {
			continue
		}
		one := Reach{Handle: p.Handle, Role: p.Role}
		if p.Role == 0 {
			for _, l := range p.Lines {
				if level := a.resolve([]Line{l}).level(id, made); level > one.Level {
					one.Level, one.From = level, l
				}
			}
		}
		if one.Role != 0 || one.Level != 0 {
			out = append(out, one)
		}
	}
	return out, nil
}
