package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosts"
)

func textReadOnly(host string) string {
	return host + "'s agent is read-only. To allow changes, open Hosts → " + host + " → Change and run the new command with deploy access."
}

// hostAccess is what Brine last heard of a host's access.
type hostAccess struct {
	Known    bool
	Deploy   bool
	ReadOnly bool
}

func accessOf(host hosts.Host) hostAccess {
	switch host.Description.GetAccess() {
	case agentapi.Access_ACCESS_DEPLOY:
		return hostAccess{Known: true, Deploy: true}
	case agentapi.Access_ACCESS_READ_ONLY:
		return hostAccess{Known: true, ReadOnly: true}
	}
	return hostAccess{}
}

// changeRefusal is why Brine will not send a change to this host, or "" if it
// will. It is only what Brine last heard: the agent's answer decides.
func changeRefusal(host hosts.Host) string {
	switch a := accessOf(host); {
	case a.ReadOnly:
		return textReadOnly(host.Name)
	case !a.Known:
		return textUnknown
	}
	return ""
}

// timeoutText is a deadline in whole seconds, as the group says it: "5 s".
func timeoutText(d time.Duration) string {
	return strconv.Itoa(int(d.Round(time.Second)/time.Second)) + " s"
}

// hostNotice is what a change tells the page, over a header so that the row can
// be swapped as it always is.
type hostNotice struct {
	Title string `json:"title"`
	Text  string `json:"text"`
	Tone  string `json:"tone,omitempty"`
	// Jobs is the Jobs tab to link to, where a job is why it was not done.
	Jobs string `json:"jobs,omitempty"`
}

func setNotice(w http.ResponseWriter, n hostNotice) {
	b, _ := json.Marshal(map[string]hostNotice{"brine-host-notice": n})
	w.Header().Set("HX-Trigger", asciiJSON(b))
}

// asciiJSON escapes every non-ASCII rune as \uXXXX (a surrogate pair above
// U+FFFF). Browsers read header values as Latin-1, so raw UTF-8 in a header such
// as HX-Trigger arrives garbled; the JSON parser undoes the escapes.
func asciiJSON(b []byte) string {
	var sb strings.Builder
	for _, r := range string(b) {
		switch {
		case r < 0x80:
			sb.WriteRune(r)
		case r > 0xFFFF:
			r1, r2 := utf16.EncodeRune(r)
			fmt.Fprintf(&sb, `\u%04x\u%04x`, r1, r2)
		default:
			fmt.Fprintf(&sb, `\u%04x`, r)
		}
	}
	return sb.String()
}

func refuse(w http.ResponseWriter, status int, title, text string) {
	setNotice(w, hostNotice{Title: title, Text: text})
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, text, status)
}

// refuseForJobs is refuse for a change that a job's run is in the way of, with
// where the stack's jobs are.
func refuseForJobs(w http.ResponseWriter, text, jobs string) {
	setNotice(w, hostNotice{Title: "Not done", Text: text, Jobs: jobs})
	w.Header().Set("X-Brine-Jobs", jobs)
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, text, http.StatusConflict)
}
