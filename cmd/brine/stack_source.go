package main

import (
	"path/filepath"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

func stackPathResolver(st store.StackStore) func(string) (string, error) {
	return func(path string) (string, error) {
		stacks, err := st.List()
		if err != nil {
			return "", dill.ErrStackUnresolved
		}
		name := ""
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return "", dill.ErrStackUnresolved
		}
		for _, stack := range stacks {
			match := stack.PklPath == path
			if !match && filepath.Dir(stack.PklPath) == filepath.Dir(path) {
				_, err := st.ReadFile(stack.Name, filepath.Base(path))
				match = err == nil
			}
			if match {
				if name != "" {
					return "", dill.ErrStackUnresolved
				}
				name = stack.Name
			}
		}
		if name == "" {
			return "", dill.ErrStackUnresolved
		}
		return name, nil
	}
}

// stackSourceCheck verifies content readiness independently of metadata lookup.
func stackSourceCheck(st store.StackStore) func(string) error {
	resolve := stackPathResolver(st)
	return func(path string) error {
		name, err := resolve(path)
		if err != nil {
			return dill.ErrStackUnresolved
		}
		if _, err = st.ReadFile(name, filepath.Base(path)); err != nil {
			return dill.ErrStackUnresolved
		}
		return nil
	}
}
