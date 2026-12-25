package plan

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
)

// Command is one command of a job or of a service's snapshot block, as the
// plan shows it: its arguments joined as a service's command is, with their
// line breaks.
type Command struct {
	// Job or Service is whose it is.
	Job, Service string
	// Name is "entrypoint" or "command" of a job, and "save", "restore" or
	// "remove" of a snapshot block.
	Name, Text string
}

// Commands are those of the configuration's jobs, then of its snapshot blocks,
// in name order.
func Commands(cfg *config.DillConfig) []Command {
	var out []Command
	add := func(job, service, name string, argv []string) {
		if len(argv) > 0 {
			out = append(out, Command{Job: job, Service: service, Name: name, Text: strings.Join(argv, " ")})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Jobs)) {
		add(name, "", "entrypoint", cfg.Jobs[name].Entrypoint)
		add(name, "", "command", cfg.Jobs[name].Command)
	}
	for _, name := range cfg.SnapshotServices() {
		snapshot := cfg.Services[name].Snapshot
		add("", name, "save", snapshot.Save)
		add("", name, "restore", snapshot.Restore)
		add("", name, "remove", snapshot.Remove)
	}
	return out
}

// maxCommandLine is how much of a command the text plan prints.
const maxCommandLine = 160

// RenderCommands writes each command on a line of the text plan. The CLI keeps
// no record of what ran before, so it says nothing of which changed.
func RenderCommands(commands []Command, w io.Writer) error {
	if len(commands) == 0 {
		return nil
	}
	if _, err := fmt.Fprintln(w, "\nCommands:"); err != nil {
		return err
	}
	for _, c := range commands {
		whose := "job " + c.Job
		if c.Job == "" {
			whose = "snapshot " + c.Service
		}
		// Quoted, so that nothing in it moves the terminal.
		quoted := strconv.Quote(c.Text)
		line := []rune(quoted[1 : len(quoted)-1])
		if len(line) > maxCommandLine {
			line = append(line[:maxCommandLine], []rune(" … (cut)")...)
		}
		if _, err := fmt.Fprintf(w, "  %s %s: %s\n", whose, c.Name, string(line)); err != nil {
			return err
		}
	}
	return nil
}
