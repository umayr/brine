package hosts

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/umayr/brine/internal/store"
)

// People and programs know a stack by its host and its name. This file builds
// and reads the "host/name" a stack's addresses end in.

// LocalName always reads as Brine's own machine, whatever it is called.
const LocalName = "local"

// Namer says what each host is called, Brine's own included, whose ID here is
// LocalName. web.Handler is one.
type Namer interface {
	// HostName is the name of the host id.
	HostName(id string) string
}

// Names also reads a name back.
type Names interface {
	Namer
	// HostNamed is the ID of the host called name.
	HostNamed(ctx context.Context, name string) (string, bool)
}

// AddressName is what host, a paired host's ID or "" for this machine, is called
// in a stack's address and in the API: its name, or its ID where it has none, as
// a host that is not paired any more has not.
func AddressName(names Namer, host string) string {
	id := cmp.Or(host, LocalName)
	if names != nil {
		// What is said of a host that has no name is no name a host can have.
		if name := names.HostName(id); ValidName(name) {
			return name
		}
	}
	return id
}

// ByAddressName is the host that name, or an ID, stands for, "" for this machine.
func ByAddressName(names Names, name string) (string, bool) {
	id := name
	if names != nil {
		if at, ok := names.HostNamed(context.Background(), name); ok {
			id = at
		}
	}
	if id == LocalName {
		return "", true
	}
	return id, store.ValidHostID(id)
}

// StackAt is a stack's host and name as they stand in its addresses, such as
// "nas/web": "/stacks/" before it is the stack's page, and "/api/stacks/" its
// place in the API. Neither part holds anything an address would encode.
func StackAt(names Namer, host, name string) string {
	return AddressName(names, host) + "/" + name
}

// FindStack is the stack that the two parts of an address name.
func FindStack(stacks *store.FSStore, names Names, hostName, name string) (*store.Stack, error) {
	return find(stacks.Find, names, hostName, name)
}

func find(stack func(host, name string) (*store.Stack, error), names Names, hostName, name string) (*store.Stack, error) {
	host, ok := ByAddressName(names, hostName)
	if !ok {
		return nil, fmt.Errorf("stack %q %w", name, store.ErrStackNotFound)
	}
	return stack(host, name)
}

// FindAt is FindStack for the "host/name" that StackAt gives.
func FindAt(stacks *store.FSStore, names Names, at string) (*store.Stack, error) {
	return Finder(stacks, names)(at)
}

// Finder is FindAt for the many stacks of one list or form, as
// [store.FSStore.Finder] is.
func Finder(stacks *store.FSStore, names Names) func(at string) (*store.Stack, error) {
	stack := stacks.Finder()
	return func(at string) (*store.Stack, error) {
		hostName, name, ok := strings.Cut(at, "/")
		if !ok {
			return nil, fmt.Errorf("stack %q %w", at, store.ErrStackNotFound)
		}
		return find(stack, names, hostName, name)
	}
}
