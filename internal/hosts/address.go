package hosts

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/umayr/brine/internal/store"
)

// People and programs know a stack by its host and its name. This file says what
// a host is called for that and reads it back, and builds and reads the
// "host/name" a stack's addresses end in.

// LocalName is what an address and the API call Brine's own machine, whatever the
// pages call it.
const LocalName = "local"

var unplain = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// AddressName is what host, a paired host's ID or "" for this machine, is called
// in a stack's address and in the API: a paired host's name, in the characters an
// address takes as they are, or its ID where that would not tell it from another.
func AddressName(dir Directory, host string) string {
	return addressName(paired(dir), host)
}

// ByAddressName is the host that name stands for, "" for this machine.
func ByAddressName(dir Directory, name string) (string, bool) {
	if name == LocalName {
		return "", true
	}
	all := paired(dir)
	for _, h := range all {
		if addressName(all, h.ID) == name {
			return h.ID, true
		}
	}
	// A host that is not paired any more still has its stacks, under its ID.
	return name, store.ValidHostID(name)
}

func paired(dir Directory) []Host {
	if dir == nil {
		return nil
	}
	return dir.List()
}

func addressName(all []Host, id string) string {
	if id == "" {
		return LocalName
	}
	plain := func(h Host) string { return strings.Trim(unplain.ReplaceAllString(h.Name, "-"), "-.") }
	name := ""
	for _, h := range all {
		if h.ID == id {
			name = plain(h)
		}
	}
	if name == "" || strings.EqualFold(name, LocalName) {
		return id
	}
	for _, h := range all {
		if h.ID != id && (strings.EqualFold(plain(h), name) || h.ID == name) {
			return id
		}
	}
	return name
}

// StackAt is a stack's host and name as they stand in its addresses, such as
// "local/web": "/stacks/" before it is the stack's page, and "/api/stacks/" its
// place in the API. Neither part holds anything an address would encode.
func StackAt(dir Directory, host, name string) string {
	return AddressName(dir, host) + "/" + name
}

// FindStack is the stack that the two parts of an address name.
func FindStack(stacks *store.FSStore, dir Directory, hostName, name string) (*store.Stack, error) {
	host, ok := ByAddressName(dir, hostName)
	if !ok {
		return nil, fmt.Errorf("stack %q %w", name, store.ErrStackNotFound)
	}
	return stacks.Find(host, name)
}

// FindAt is FindStack for the "host/name" that StackAt gives.
func FindAt(stacks *store.FSStore, dir Directory, at string) (*store.Stack, error) {
	hostName, name, ok := strings.Cut(at, "/")
	if !ok {
		return nil, fmt.Errorf("stack %q %w", at, store.ErrStackNotFound)
	}
	return FindStack(stacks, dir, hostName, name)
}
