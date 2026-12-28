package web

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/hostdeploy"
)

// Settings, Reliability: the limits for apps without their own. An owner's
// browser session sets them.

type limitsData struct {
	// Fields are the inputs, in the order they are shown.
	Fields []limitField
	// Unreadable is a saved setting that cannot be read.
	Unreadable bool
}

type limitField struct {
	Name, Label, Unit, Help string
	Value                   string // empty is off
	Min, Max                int
	ByFile                  bool
}

// limitFields are the form's inputs for what holds now.
func limitFields(l hostdeploy.Limits, s *hostdeploy.LimitStore) []limitField {
	field := func(name, label, unit, help string, value, low, high int, named *int) limitField {
		f := limitField{Name: name, Label: label, Unit: unit, Help: help, Min: low, Max: high, ByFile: named != nil}
		if value != 0 {
			f.Value = strconv.Itoa(value)
		}
		return f
	}
	free := field("free_disk", "Free disk before a deploy", "GiB", "A pull or deploy is refused when the engine's disk has less free. Stop, down, restore and going back are not. 0 checks nothing.",
		l.FreeDiskGiB, 0, hostdeploy.MaxFreeDiskGiB, s.File.FreeDiskGiB)
	free.Value = strconv.Itoa(l.FreeDiskGiB)
	return []limitField{
		field("memory_percent", "Memory limit", "% of host memory", "For each container, 5 to 95. Empty is off.", l.MemoryPercent, hostdeploy.MinMemoryPercent, hostdeploy.MaxMemoryPercent, s.File.MemoryPercent),
		field("processes", "Process limit", "processes", "For each container. Empty is off.", l.Processes, 1, hostdeploy.MaxProcessLimit, s.File.Processes),
		field("log_size", "Log file size", "MiB", "A log file rotates at this size, where the engine writes log files. Empty is off.", l.LogSizeMiB, 1, hostdeploy.MaxLogSizeMiB, s.File.LogSizeMiB),
		field("log_files", "Log files kept", "files", "Needs a log file size. Podman keeps one.", l.LogFiles, 1, hostdeploy.MaxLogFiles, s.File.LogFiles),
		free,
	}
}

// limitsHeld says in one line the limits that hold on a host: "" where this
// Brine deploys nothing, and "unknown" where they cannot be read.
func limitsHeld(store *hostdeploy.LimitStore, host string) string {
	if store == nil {
		return ""
	}
	l, err := store.For(host)
	if err != nil {
		return "unknown"
	}
	value := func(n int, unit string) string {
		if n == 0 {
			return "off"
		}
		return strconv.Itoa(n) + unit
	}
	logs := value(l.LogSizeMiB, " MiB")
	if l.LogFiles > 0 {
		logs += " × " + strconv.Itoa(l.LogFiles)
	}
	return "Memory " + value(l.MemoryPercent, "%") + " · Processes " + value(l.Processes, "") +
		" · Logs " + logs + " · Free disk " + value(l.FreeDiskGiB, " GiB")
}

// limitsOf is the section of the page, or nil where this Brine deploys nothing.
func (h *updatePages) limitsOf() *limitsData {
	store := h.Deploys.Requests.Limits
	if store == nil {
		return nil
	}
	now, err := store.For("")
	if err != nil {
		now = hostdeploy.Limits{FreeDiskGiB: hostdeploy.DefaultFreeDiskGiB}
	}
	return &limitsData{Fields: limitFields(now, store), Unreadable: err != nil}
}

func (h *updatePages) limitsSave(w http.ResponseWriter, r *http.Request) {
	done, ok := h.credentialForm(w, r, "Sign in with a browser session to change these settings.")
	if !ok {
		return
	}
	defer done()
	store := h.Deploys.Requests.Limits
	if store == nil {
		http.Error(w, "This Brine deploys nothing.", http.StatusForbidden)
		return
	}
	// A field the settings file names is disabled, and keeps the value in force.
	now, err := store.For("")
	if err != nil {
		now = hostdeploy.Limits{}
	}
	named := map[string][]string{}
	for _, f := range limitFields(now, store) {
		if f.ByFile {
			named[f.Name] = []string{f.Value}
		}
	}
	if !byFile(r.PostForm, named) {
		h.renderAlert(w, "error", setByFile)
		return
	}
	valid := true
	number := func(name string) int {
		text := strings.TrimSpace(r.PostForm.Get(name))
		if text == "" {
			return 0
		}
		n, err := strconv.Atoi(text)
		valid = valid && err == nil
		return n
	}
	in := hostdeploy.Limits{MemoryPercent: number("memory_percent"), Processes: number("processes"),
		LogSizeMiB: number("log_size"), LogFiles: number("log_files"), FreeDiskGiB: number("free_disk")}
	// An emptied disk field is not a choice to check nothing.
	valid = valid && strings.TrimSpace(r.PostForm.Get("free_disk")) != ""
	problem := hostdeploy.LimitRules
	if valid && in.Valid() {
		problem = ""
		if store.Save(in) != nil {
			problem = "The limits could not be saved."
		}
	}
	if problem != "" {
		audit.Failed(w)
		h.renderAlert(w, "error", problem+" Nothing was changed.")
		return
	}
	h.renderAlert(w, "success", "Saved. Deploy an app to apply them to it.")
}
