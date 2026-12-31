package webhooks

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// pushoverURL is Pushover's one address for messages.
const pushoverURL = "https://api.pushover.net/1/messages.json"

const (
	// alertWindow is how long an alert waits for others, so a burst is one
	// message.
	alertWindow = 30 * time.Second
	// maxAlertLines keeps a message within every service's limit.
	maxAlertLines = 8
	maxAlertLine  = 110
	maxAttempts   = 8
)

// AlertName is what Brine calls the stack and host of an alert. Gone says the
// host is no longer paired, so nothing more is said about it being away.
type AlertName struct {
	Stack, Host, HostID string
	Gone                bool
	// At is the stack's "host/name", which its page's address ends in.
	At string
	// Note is added to the words of a host that is gone.
	Note string
}

// AlertNameFunc names a stack and target from their IDs. It is called outside
// any transaction.
type AlertNameFunc func(context.Context, Resource, Resource) AlertName

type alertLine struct {
	Kind  string `json:"kind"`
	Stack string `json:"stack,omitempty"`
	Host  string `json:"host,omitempty"`
	Text  string `json:"message"`
	Link  string `json:"link,omitempty"`
	// Services and ServiceWords are the services of a broken app and what is
	// wrong with each, in the same order.
	Services     []string `json:"services,omitempty"`
	ServiceWords []string `json:"service_words,omitempty"`
	// What an e-mail shows apart: who it is about, the words without the name,
	// and how bad it is. named says that the words start with a service's name,
	// which is never given a capital.
	who, detail, state string
	named              bool
	tone               mailTone
}

type alertMessage struct {
	Title string      `json:"title"`
	Text  string      `json:"message"`
	Link  string      `json:"link,omitempty"`
	Lines []alertLine `json:"alerts"`
}

// line is one alert in words, or false when there is nothing left to say.
func (s *alerts) line(ctx context.Context, item alertItem) (alertLine, bool) {
	name := AlertName{Stack: item.Stack.Name, Host: item.Target.Name}
	if s.cfg.NameAlert != nil {
		name = s.cfg.NameAlert(ctx, item.Stack, item.Target)
	}
	if (item.Kind == "host" || item.Kind == "disk_full") && name.Gone {
		return alertLine{}, false
	}
	stack, host := name.Stack, name.Host
	if stack == "" && item.Stack.ID != "" {
		stack = "A stack"
	}
	who := stack
	if stack != "" && host != "" {
		who += " on " + host
	} else if stack == "" {
		who = host
	}
	page := "/attention"
	if name.At != "" {
		page = "/stacks/" + name.At
	}
	history, backups, jobs := page, page, page
	if name.At != "" {
		history, backups, jobs = page+"?tab=history", page+"?tab=backups", page+"?tab=jobs"
	}
	action := item.Action
	if action == "" {
		action = "run"
	}
	var text, link string
	var services, words []string
	named := false
	tone, state := toneErr, "Failed"
	is := func(t mailTone, word string) { tone, state = t, word }
	switch {
	case item.Type == "brine.backup_failed":
		who, text, link = "", "Brine's own backup failed. Open Settings, Backup.", "/settings/backup"
	case item.Type == "found.backup" && item.Stack.ID == "":
		is(toneWarn, "Overdue")
		who, text, link = "", "Brine's own backup is overdue. Open Settings, Backup.", "/settings/backup"
	case item.Type == "found.backup" && item.State == "missing":
		is(toneWarn, "Overdue")
		text, link = "no backup recorded within its limit. Open the stack's Backups.", backups
	case item.Type == "found.backup":
		is(toneWarn, "Overdue")
		text, link = "backup overdue. Open the stack's Backups.", backups
	case item.Type == "found.missed":
		is(toneWarn, "Overdue")
		text, link = "job "+item.Job+" missed "+item.State+". Open the stack's Jobs.", jobs
	case item.Type == "found.unsaved":
		is(toneWarn, "Overdue")
		text, link = "save of "+strings.Join(item.Services, ", ")+" missed "+item.State+". Open the stack's Jobs.", jobs
	case item.Type == "found.job" && item.State == "unknown" && item.Run:
		is(toneUnknown, "Unknown")
		text, link = "job "+item.Job+" outcome unknown. Check what it changed before running it again.", jobs
	case item.Type == "found.job" && item.State == "unknown":
		is(toneUnknown, "Unknown")
		text, link = "job "+item.Job+" outcome unknown. Check what it changed before running it again.", history
	case item.Type == "found.job" && item.State == "not_started":
		text, link = "job "+item.Job+" not started again ("+item.Why+"). Open the stack's Jobs.", jobs
	case item.Type == "found.job" && item.Run:
		text, link = "job "+item.Job+" failed. Open the stack's Jobs.", jobs
	case item.Type == "found.job":
		text, link = "job "+item.Job+" failed. Open the stack's History.", history
	case item.Type == "found.engine" && item.State == "back":
		is(toneOK, "Recovered")
		text, link = "container engine answers again.", "/containers?host=local"
	case item.Type == "found.engine":
		is(toneErr, "Unavailable")
		text, link = "container engine unavailable for over 5 minutes. Check the engine.", "/containers?host=local"
	case item.Type == "found.disk":
		is(toneErr, "Full")
		text, link = item.State+" full. Free up space on the engine's disk.", "/hosts/"+url.PathEscape(cmp.Or(name.HostID, "local"))
	case item.Kind == "host":
		link = "/hosts/" + url.PathEscape(name.HostID)
		if name.HostID == "" {
			link = "/attention"
		}
		text = "cannot be reached for over 5 minutes. Check the host and its agent."
		if name.Note != "" {
			text += " " + name.Note
		}
		is(toneErr, "Unreachable")
		if item.State == "back" {
			text = "connected again."
			is(toneOK, "Recovered")
		}
	case item.Kind == approvalWaiting:
		is(toneWarn, "Waiting")
		text, link = "a deploy is waiting for approval. Open the stack.", page
	case item.Kind == "auto_deploy_waiting" && item.State == "waiting_for_approval":
		is(toneWarn, "Waiting")
		text, link = "an automatic deploy is waiting for approval. Open the stack.", page
	case item.Kind == "auto_deploy_waiting" && item.Action == "stop":
		is(toneWarn, "Waiting")
		text, link = "an automatic stop did not run, so the app keeps running ("+item.State+"). Open the stack.", page
	case item.Kind == "auto_deploy_waiting" && item.Action != "deploy":
		is(toneWarn, "Waiting")
		text, link = "an automatic "+action+" did not run ("+item.State+"). Open the stack.", page
	case item.Kind == "auto_deploy_waiting":
		is(toneWarn, "Waiting")
		text, link = "an automatic deploy is waiting for you ("+item.State+"). Open the stack.", page
	case item.Kind == "app_broke" && item.State == "fine":
		is(toneOK, "Recovered")
		text, link = "fine again.", page
	case item.Type == StorageLate:
		text, link = lateWords[item.State], page
		if item.State != "gone" {
			is(toneWarn, "Waiting")
		}
	case item.Type == RestartsSpent:
		is(toneErr, "Unhealthy")
		text, link = "still unhealthy after its restarts: "+strings.Join(item.Services, ", ")+". Open the stack.", page
	case item.Kind == "app_broke":
		is(toneErr, "Broken")
		text, link = "broken: "+strings.Join(item.Services, ", ")+". Open the stack.", page
		// One queued without the words says no more than that.
		if said := servicesSay(item.Services, item.ServiceWords); said != "" {
			text, named = said+". Open the stack.", true
			services, words = item.Services, item.ServiceWords
		}
	case item.Kind == "snapshot_failed":
		text, link = "a snapshot save failed ("+strings.Join(item.Services, ", ")+"). Open the stack's History.", history
	case item.Kind == "rollback":
		is(toneWarn, "Rolled back")
		text, link = "the update failed and was rolled back. Data was not restored; check the stack.", history
	case item.Kind == "deploy_succeeded":
		is(toneOK, "Deployed")
		text, link = "deployed.", history
	case item.Type == MoveWaiting:
		is(toneWarn, "Waiting")
		text, link = "its move to another host stopped and needs you. Open the move.", page
		if name.Stack != "" {
			link += "/move"
		}
	case item.Kind == "deploy_failed" && item.State == "unknown":
		is(toneUnknown, "Unknown")
		text, link = "deploy outcome unknown. Inspect the target before retrying.", history
	case item.Kind == "deploy_failed" && item.State == "rejected":
		is(toneWarn, "Refused")
		text, link = "the deploy was refused before anything started. See Activity for why.", "/activity"
	case item.Kind == "deploy_failed":
		text, link = "deploy failed. Open the stack's History before retrying.", history
	case item.Kind == "backup_failed" && item.State == "unknown":
		is(toneUnknown, "Unknown")
		text, link = "backup outcome unknown. Inspect the target.", page
	case item.Kind == "backup_failed":
		text, link = "backup failed. Open the stack and run it again.", page
	case item.Kind == "schedule_skipped":
		is(toneWarn, "Skipped")
		text, link = "a scheduled "+action+" was skipped. Run it by hand if needed.", page
	default:
		is(toneInfo, "Notice")
		text, link = strings.ToLower(typeWords(item.Kind))+". Open the stack.", page
	}
	detail := text
	if who != "" {
		text = who + ": " + text
	} else if item.Type == "brine.backup_failed" {
		who = "Brine's own backup"
		detail = "The backup failed. Open Settings, Backup."
	} else if item.Type == "found.backup" {
		who = "Brine's own backup"
		detail = "The backup is overdue. Open Settings, Backup."
	}
	return alertLine{Kind: item.Kind, Stack: name.Stack, Host: host, Text: clip(text, maxAlertLine+40), Link: link, Services: services, ServiceWords: words,
		who: who, detail: detail, named: named, state: state, tone: tone}, true
}

// servicesSay says of each service what is wrong with it, those with the same
// word together: "web and db crashed, cache restarting". It is empty unless
// there is a word for each.
func servicesSay(services, words []string) string {
	if len(words) != len(services) {
		return ""
	}
	var order []string
	of := map[string][]string{}
	for i, word := range words {
		if _, seen := of[word]; !seen {
			order = append(order, word)
		}
		of[word] = append(of[word], services[i])
	}
	for i, word := range order {
		names := of[word]
		last := len(names) - 1
		said := names[last]
		if last > 0 {
			said = strings.Join(names[:last], ", ") + " and " + said
		}
		order[i] = said + " " + word
	}
	return strings.Join(order, ", ")
}

func clip(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit-1]) + "…"
}

// message makes one message of the lines, with links below origin.
func message(origin string, lines []alertLine) alertMessage {
	m := alertMessage{Title: "Brine", Lines: lines}
	full := func(path string) string {
		if origin == "" || path == "" {
			return ""
		}
		return origin + path
	}
	texts := []string{}
	for i := range lines {
		lines[i].Link = full(lines[i].Link)
		if i < maxAlertLines {
			texts = append(texts, lines[i].Text)
		}
	}
	m.Link = full("/attention")
	if len(lines) == 1 {
		m.Link = lines[0].Link
	}
	if more := len(lines) - maxAlertLines; more > 0 {
		texts = append(texts, fmt.Sprintf("And %d more.", more))
	}
	m.Text = clip(strings.Join(texts, "\n"), 1000)
	return m
}

var slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func alertRequest(ctx context.Context, d savedDestination, m alertMessage) (*http.Request, error) {
	kind, secret := d.Kind, d.secret
	target, contentType := secret.URL, "application/json"
	var body []byte
	linked := m.Text
	if m.Link != "" {
		linked += "\n" + m.Link
	}
	switch kind {
	case AlertNtfy:
		body, contentType = []byte(m.Text), "text/plain; charset=utf-8"
	case AlertPushover:
		form := url.Values{"token": {secret.Key}, "user": {secret.User}, "title": {m.Title}, "message": {m.Text}}
		if m.Link != "" && len(m.Link) <= 512 {
			form.Set("url", m.Link)
			form.Set("url_title", "Open in Brine")
		}
		target, body, contentType = pushoverURL, []byte(form.Encode()), "application/x-www-form-urlencoded"
	case AlertDiscord:
		body = marshal(map[string]any{"content": linked, "allowed_mentions": map[string]any{"parse": []string{}}})
	case AlertSlack:
		body = marshal(map[string]string{"text": slackEscape.Replace(linked)})
	case AlertWebhook:
		body = marshal(m)
	default:
		return nil, errDestination
	}
	if validateDestination(target, d.Private) != nil {
		return nil, errDestination
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if e != nil {
		return nil, errDestination
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "Brine-Alerts/1")
	if kind == AlertNtfy {
		req.Header.Set("Title", m.Title)
		if m.Link != "" {
			req.Header.Set("Click", m.Link)
		}
	}
	if (kind == AlertNtfy || kind == AlertWebhook) && secret.Key != "" {
		req.Header.Set("Authorization", "Bearer "+secret.Key)
	}
	return req, nil
}

// refusedWords says why an address was not connected to.
func refusedWords(d savedDestination) string {
	switch {
	case d.Private:
		return "The address did not resolve, or not to this machine or a private network."
	case d.Kind == AlertNtfy || d.Kind == AlertWebhook || d.Kind == AlertEmail:
		return "The address is not allowed or did not resolve. If it is on a private network, say so under Edit."
	}
	return "The address is not allowed or did not resolve."
}

// sendAlertRequest reports only the transport result. The error of the client
// names the address, which may be a key, so it is never kept.
func (s *alerts) sendAlertRequest(ctx context.Context, d savedDestination, m alertMessage) sinkResult {
	if d.Kind == AlertEmail {
		return s.sendMail(ctx, d, m)
	}
	req, e := alertRequest(ctx, d, m)
	if e != nil {
		return sinkResult{category: "The address is not allowed."}
	}
	client, refused := s.client, refusedWords(d)
	if d.Private {
		client = s.privateClient
	}
	resp, e := client.Do(req)
	if e != nil {
		if errors.Is(e, errDestination) {
			return sinkResult{category: refused, retry: true}
		}
		return sinkResult{category: "The service could not be reached.", retry: true}
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	result := sinkResult{status: resp.StatusCode}
	if result.status >= 200 && result.status < 300 {
		return result
	}
	result.category = fmt.Sprintf("The service answered HTTP %d.", result.status)
	// Pushover's 429 is a spent monthly allowance, which it asks not to retry.
	result.retry = result.status == 408 || result.status >= 500 || result.status == 429 && d.Kind != AlertPushover
	result.retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), s.now())
	return result
}

// TestAlert sends one message now and says why it was not delivered, or "".
func (s *alerts) TestAlert(ctx context.Context, id string) (string, error) {
	d, e := s.alertDestination(ctx, id)
	if e != nil {
		return "", e
	}
	m := message(d.Origin, []alertLine{{Kind: "test", Text: "Test from Brine. Alerts reach this destination.", Link: "/settings/alerts", who: "Test alert", detail: "Alerts reach this destination.", state: "Test", tone: toneInfo}})
	result := s.sendAlertRequest(ctx, d, m)
	if result.category == "" {
		if e := write(ctx, s.db, "UPDATE alert_destinations SET attempts=0,next_at=0,error='',failed=0 WHERE id=? AND secret=?", id, d.sealed); e != nil {
			return "", e
		}
		s.lost.Store(false)
	}
	return result.category, nil
}

// startAlert sends the next message beside the worker and says whether there was
// one. A failure of the alert tables waits a minute and never holds up the
// worker's other steps.
func (s *alerts) startAlert(ctx context.Context) bool {
	if encodeTime(s.now()) < s.pause.Load() {
		return false
	}
	failed := func(e error) {
		if e != nil && ctx.Err() == nil {
			s.alertLost()
			s.pause.Store(encodeTime(s.now().Add(time.Minute)))
		}
	}
	d, e := s.dueDestination(ctx)
	failed(e)
	if e != nil || d.ID == "" {
		return false
	}
	s.beside(d.ID, func() { failed(s.sendAlerts(ctx, d)) })
	return true
}

// dueDestination is the destination something has been due for longest, of
// those nothing is being sent to, or an empty one.
func (s *alerts) dueDestination(ctx context.Context) (savedDestination, error) {
	now := s.now()
	all, e := s.destinations(ctx, s.db)
	if e != nil {
		return savedDestination{}, e
	}
	busy := s.sendingTo()
	slices.SortStableFunc(all, func(a, b savedDestination) int { return cmp.Compare(a.nextAt, b.nextAt) })
	for _, next := range all {
		if next.Broken || next.nextAt > encodeTime(now) || slices.Contains(busy, next.ID) {
			continue
		}
		// A line whose times are damaged is dropped, so it holds up no other.
		n, e := changed(ctx, s.db, "DELETE FROM alert_items WHERE destination=? AND (typeof(due)<>'integer' OR typeof(claimed)<>'integer')", next.ID)
		if e != nil {
			return savedDestination{}, e
		}
		if n > 0 {
			s.alertLost()
		}
		if n, e := count(ctx, s.db, "SELECT COUNT(*) FROM alert_items WHERE destination=? AND (claimed=1 OR due<=?)", next.ID, encodeTime(now.Add(-alertWindow))); e != nil {
			return savedDestination{}, e
		} else if n > 0 {
			return next, nil
		}
	}
	return savedDestination{}, nil
}

// sendAlerts sends what waits for d in one message and records how it went.
func (s *alerts) sendAlerts(ctx context.Context, d savedDestination) error {
	// A message being retried keeps its lines; newer ones make the next.
	if e := write(ctx, s.db, "UPDATE alert_items SET claimed=1 WHERE destination=? AND due<=? AND NOT EXISTS(SELECT 1 FROM alert_items WHERE destination=? AND claimed=1)", d.ID, encodeTime(s.now()), d.ID); e != nil {
		return e
	}
	bodies, e := all(ctx, s.db, func(body *[]byte) []any { return []any{body} }, "SELECT body FROM alert_items WHERE destination=? AND claimed=1 ORDER BY id", d.ID)
	if e != nil {
		return e
	}
	var lines []alertLine
	for _, body := range bodies {
		var item alertItem
		// A damaged line is dropped with the message.
		if json.Unmarshal(body, &item) != nil {
			s.alertLost()
		} else if line, ok := s.line(ctx, item); ok && slices.Contains(d.Kinds, item.Kind) {
			lines = append(lines, line)
		}
	}
	var result sinkResult
	if len(lines) > 0 {
		result = s.sendAlertRequest(ctx, d, message(d.Origin, lines))
	}
	// A stopping Brine says nothing of the destination.
	if ctx.Err() != nil && result.category != "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	attempts, next, failed := d.attempts+1, int64(0), int64(0)
	if result.category != "" {
		failed = encodeTime(s.now())
	}
	done := result.category == "" || !result.retry || attempts >= maxAttempts
	if done {
		attempts = 0
	} else {
		next = encodeTime(s.now().Add(max(retryDelay(attempts), result.retryAfter)))
	}
	e = s.inTx(ctx, func(tx *sql.Tx) error {
		if done {
			if e := write(ctx, tx, "DELETE FROM alert_items WHERE destination=? AND claimed=1", d.ID); e != nil {
				return e
			}
		}
		// Nothing sent says nothing of the destination, and one changed meanwhile
		// keeps its fresh state.
		if len(lines) == 0 {
			return nil
		}
		return write(ctx, tx, "UPDATE alert_destinations SET attempts=?,next_at=?,error=?,failed=? WHERE id=? AND secret=?", attempts, next, result.category, failed, d.ID, d.sealed)
	})
	if e == nil && len(lines) > 0 && result.category == "" {
		s.lost.Store(false)
	}
	return e
}
