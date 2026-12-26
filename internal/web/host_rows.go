package web

import (
	"cmp"
	"net/http"
	"strconv"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// hostRow is one line of the list of hosts, on the Dashboard and the Hosts page.
type hostRow struct {
	hostView
	// Kind is the mark, Sentence its sentence, and Word the few words said
	// beside the name when the host is not simply fine.
	Kind, Sentence, Word, WordKind string
	// Told is set where a notice on the page already says the word.
	Told bool
	// Answers is whether Brine hears from the host now.
	Answers bool
	// Stacks is how many stacks deploy to the host; StacksKnown is false when
	// the stacks could not be read.
	Stacks      int
	StacksKnown bool
}

func hostRowOf(v hostView, now time.Time) hostRow {
	r := hostRow{hostView: v, Kind: hostMark(v.Tone, v.Label), Sentence: v.Label, Answers: true}
	switch {
	case v.Label == hostStillReading:
		r.setReading()
		return r
	case v.Label == hostRefused:
		r.Word, r.Answers = "refused", false
	case v.Label == hostDisconnected:
		r.Answers = false
		r.Word = "not seen since Brine started"
		if v.HasLastSeen {
			r.Word = "no answer"
			if seen, err := time.Parse(time.RFC3339, v.LastSeen.ISO); err == nil {
				r.Word += ", " + shortAge(now.Sub(seen))
			}
		}
		r.Sentence = "Disconnected; " + r.Word
	case v.Label == hostEngineDown, v.Local && v.Label == "Unavailable":
		r.Word = "engine unavailable"
	case v.Tone == "unknown":
		r.Kind, r.Word = levelUnknown, "state unknown"
		if v.Label == hostConnected {
			r.Word = "not used yet"
		}
	}
	r.WordKind = r.Kind
	// Read-only is the owner's choice, so it is said but not flagged.
	if r.Word == "" && v.AccessKnown && v.AccessTone == "warn" {
		r.Word, r.WordKind = "read-only", levelOff
	}
	if v.Note != "" {
		r.Sentence += ". " + v.Note
	}
	return r
}

// hostStillReading is the label of a host that has not answered yet.
const hostStillReading = "Reading"

func (r *hostRow) setReading() {
	r.Kind, r.Sentence, r.Word, r.WordKind = levelReading, hostStillReading, "reading", levelReading
}

func (r *hostRow) setNotRead() {
	r.Kind, r.Sentence, r.Word, r.WordKind = levelUnknown, "Containers not read", "containers not read", levelUnknown
}

// hostRowViews are hostRows as the lists draw them, with each host's stacks
// counted.
func (h *hostPages) hostRowViews(r *http.Request, scope hostScope, live bool, stacks []*store.Stack, stacksUnread bool) []hostRow {
	count := map[string]int{}
	for _, s := range stacks {
		count[cmp.Or(s.Host, hostdeploy.LocalHost)]++
	}
	now := time.Now()
	var out []hostRow
	for _, v := range h.hostRows(r, scope, live) {
		row := hostRowOf(v, now)
		// A host that connects but whose containers were not read is not fine.
		if h.fleet != nil && !v.Local && row.Kind == levelOK && h.fleet.engines.failing(v.ID) {
			row.setNotRead()
		}
		row.Stacks, row.StacksKnown = count[v.ID], !stacksUnread
		out = append(out, row)
	}
	return out
}

// StacksText is the Stacks column.
func (r hostRow) StacksText() string {
	if !r.StacksKnown {
		return "unknown"
	}
	return strconv.Itoa(r.Stacks)
}

// hostsHeadline is the Hosts page's heading.
func hostsHeadline(rows []hostRow) string {
	text := plural(len(rows), "host", "hosts") + "."
	silent, wrong, unknown, reading := 0, 0, 0, 0
	for _, r := range rows {
		switch {
		case !r.Answers:
			silent++
		case r.Kind == levelWrong:
			wrong++
		case r.Kind == levelUnknown:
			unknown++
		case r.Kind == levelReading:
			reading++
		}
	}
	verb := func(n int, one, many string) string {
		if n == 1 {
			return " 1 " + one + "."
		}
		return " " + strconv.Itoa(n) + " " + many + "."
	}
	switch {
	case len(rows) == 0:
		return "No hosts."
	case silent > 0:
		text += verb(silent, "does not answer", "do not answer")
	}
	if wrong > 0 {
		text += verb(wrong, "needs you", "need you")
	}
	if unknown > 0 {
		text += verb(unknown, "is not known", "are not known")
	}
	if reading > 0 {
		text += verb(reading, "is being read", "are being read")
	}
	if silent+wrong+unknown+reading == 0 {
		if len(rows) == 1 {
			return text + " It answers."
		}
		text += " All answer."
	}
	return text
}
