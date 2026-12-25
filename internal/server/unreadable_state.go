package server

import (
	"errors"
	"log"
	"path/filepath"
	"strings"

	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/destinations"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/gitcred"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/store"
)

// logUnreadableState names, at start, each file of Brine's state that is there
// and cannot be used. Brine starts without it: what needs the file is off, and
// its page says so. The files Brine cannot start without say the same where
// they are opened.
func (s *Server) logUnreadableState() {
	for _, path := range s.unreadableState() {
		log.Printf("%s cannot be read: it is damaged, or a newer Brine wrote it. What needs it is off. %s", path, config.StateAdvice)
	}
}

func (s *Server) unreadableState() []string {
	dir := s.cfg.DataDir
	if dir == "" || s.store == nil || s.git == nil {
		return nil
	}
	var bad []string
	check := func(name string, err error) {
		if err != nil {
			bad = append(bad, filepath.Join(dir, name))
		}
	}
	_, err := s.registryLogins.List()
	check(registrylogin.File, err)
	_, err = gitcred.Open(dir).List()
	check(gitcred.File, err)
	_, err = s.git.Settings.Read()
	check(git.SettingsName, err)
	_, err = destinations.Open(dir).List()
	check(destinations.File, err)
	_, err = s.catalogs.List()
	check("catalogs.json", err)
	_, err = agents.SettingsStore{Dir: dir}.Load()
	check(agents.SettingsFile, err)
	_, err = hostdeploy.FileSettingsStore{Dir: dir}.Load()
	check(hostdeploy.FileSettingsFile, err)
	_, err = s.secrets.Store.Stacks()
	check("managed-secrets/bindings.json", err)
	if groups := s.web.Groups(); groups != nil {
		_, err = groups.List()
		check("groups.json", err)
	}
	if s.runs != nil {
		_, err = s.runs.List()
		check("runs.json", err)
	}
	if s.agent != nil && s.agent.Dill() != nil && s.agent.Dill().Variables != nil {
		_, err = s.agent.Dill().Variables.Values("")
		check("config-variables/variables.json", err)
	}
	if s.repos != nil {
		list, err := s.repos.List()
		check("repositories", err)
		for _, r := range list {
			if r.URL == "" {
				check(filepath.Join("repositories", r.ID, "repository.json"), errors.New(r.SyncError))
			}
		}
	}
	if s.moves != nil {
		files, _ := filepath.Glob(filepath.Join(dir, "moves", "*.json"))
		for _, file := range files {
			if errors.Is(s.moves.Held(strings.TrimSuffix(filepath.Base(file), ".json")), hostdeploy.ErrMoveUnread) {
				bad = append(bad, file)
			}
		}
	}
	if stacks, ok := s.store.(store.UnreadableStacks); ok {
		list, err := stacks.Unreadable()
		check("stacks", err)
		for _, one := range list {
			check(filepath.Join("stacks", one.Name, "meta.json"), store.ErrStackUnreadable)
		}
	}
	return bad
}
