package main

import (
	"path/filepath"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

func stackPathResolver(st *store.FSStore) func(string) (store.StackID, string, error) {
	return func(path string) (store.StackID, string, error) {
		stacks, err := st.List()
		if err != nil {
			return "", "", dill.ErrStackUnresolved
		}
		var id store.StackID
		name := ""
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return "", "", dill.ErrStackUnresolved
		}
		for _, stack := range stacks {
			match := stack.PklPath == path
			if !match && filepath.Dir(stack.PklPath) == filepath.Dir(path) {
				_, err := st.ReadFile(stack.Name, filepath.Base(path))
				match = err == nil
			}
			if match {
				if name != "" {
					return "", "", dill.ErrStackUnresolved
				}
				id, name = stack.ID, stack.Name
			}
		}
		if name == "" {
			return "", "", dill.ErrStackUnresolved
		}
		return id, name, nil
	}
}

// stackSourceCheck verifies content readiness independently of metadata lookup.
func stackSourceCheck(st *store.FSStore) func(string) error {
	resolve := stackPathResolver(st)
	return func(path string) error {
		_, name, err := resolve(path)
		if err != nil {
			return dill.ErrStackUnresolved
		}
		if _, err = st.ReadFile(name, filepath.Base(path)); err != nil {
			return dill.ErrStackUnresolved
		}
		return nil
	}
}
