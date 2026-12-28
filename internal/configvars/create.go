package configvars

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"

	"github.com/umayr/brine/internal/durable"
	"github.com/umayr/brine/internal/store"
)

// CreateStack makes a stack that has its variables from the moment it exists, or
// makes neither: they are saved while the stack is still being staged, so a
// failure or a crash before it is published leaves no stack. authority is as for
// SetContext. An error never holds a value.
func (s *Store) CreateStack(ctx context.Context, host, name, entrypoint string, files, values map[string]string, authority func(context.Context) (context.Context, func(), error)) (*store.Stack, error) {
	for key, value := range values {
		if err := validate(key, value); err != nil {
			return nil, fmt.Errorf("variable %s: %w", key, err)
		}
	}
	if err := store.ValidateStackName(name); err != nil {
		return nil, err
	}
	release, err := s.ReadLease(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if authority != nil {
		var releaseAuthority func()
		ctx, releaseAuthority, err = authority(ctx)
		if err != nil {
			return nil, err
		}
		if ctx == nil || releaseAuthority == nil {
			return nil, errors.New("authority unavailable")
		}
		defer releaseAuthority()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Held before the stack store's lock, as in Effective.
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.read()
	if err != nil {
		return nil, err
	}
	var made store.StackID
	var previous stackValues
	had, saved := false, ""
	stack, err := s.stacks.CreateFilesPrepared(host, name, entrypoint, files, func(staged *store.Stack) error {
		id := stackIdentity(staged)
		made = staged.ID
		previous, had = d.Stacks[made]
		d.Stacks[made] = stackValues{CreatedAt: id, Values: maps.Clone(values)}
		if err := s.save(ctx, d); err != nil {
			return fmt.Errorf("save variables: %w", err)
		}
		saved = id
		// The values must be on disk before the stack that reads them is.
		dir, err := os.Open(s.dir)
		if err != nil {
			return errors.New("variable store unavailable")
		}
		defer dir.Close()
		if err := durable.Sync(dir); err != nil {
			return errors.New("variable store unavailable")
		}
		return nil
	})
	if err != nil && saved != "" {
		// Take the values back, unless the stack was published after all. Left
		// behind they belong to no stack and are never read.
		if id, gone := s.identity(made); gone != nil || id != saved {
			delete(d.Stacks, made)
			if had {
				d.Stacks[made] = previous
			}
			_ = s.save(context.WithoutCancel(ctx), d)
		}
	}
	return stack, err
}
