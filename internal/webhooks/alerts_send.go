package webhooks

import (
	"bytes"
	"cmp"
	"context"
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
}

// AlertNameFunc names a stack and target from their IDs. It is called outside
// any transaction.
type AlertNameFunc func(context.Context, Resource, Resource) AlertName

// ConfigureAlerts sets how alerts name stacks and hosts, before Run.
func (s *Service) ConfigureAlerts(names AlertNameFunc) {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	s.alertNames = names
}

type alertLine struct {
	Kind  string `json:"kind"`
	Stack string `json:"stack,omitempty"`
	Host  string `json:"host,omitempty"`
	Text  string `json:"message"`
	Link  string `json:"link,omitempty"`
}

type alertMessage struct {
	Title string      `json:"title"`
	Text  string      `json:"message"`
	Link  string      `json:"link,omitempty"`
	Lines []alertLine `json:"alerts"`
}

// line is one alert in words, or false when there is nothing left to say.
func (s *Service) line(ctx context.Context, item alertItem) (alertLine, bool) {
	name := AlertName{Stack: item.Stack.Name, Host: item.Target.Name}
	if s.alertNames != nil {
		name = s.alertNames(ctx, item.Stack, item.Target)
	}
	if item.Kind == "host" && name.Gone {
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
	if name.Stack != "" {
		page = "/stacks/" + url.PathEscape(name.Stack)
	}
	history := page
	if name.Stack != "" {
		history += "?tab=history"
	}
	action := item.Action
	if action == "" {
		action = "run"
	}
	var text, link string
	switch {
	case item.Type == "brine.backup_failed":
		who, text, link = "", "Brine's own backup failed. Open Settings, Backup.", "/settings/backup"
	case item.Kind == "host":
		link = "/hosts/" + url.PathEscape(name.HostID)
		if name.HostID == "" {
			link = "/attention"
		}
		text = "cannot be reached for over 5 minutes. Check the host and its agent."
		if item.State == "back" {
			text = "connected again."
		}
	case item.Kind == approvalWaiting:
		text, link = "a deploy is waiting for approval. Open the stack.", page
	case item.Kind == "auto_deploy_waiting" && item.State == "waiting_for_approval":
		text, link = "an automatic deploy is waiting for approval. Open the stack.", page
	case item.Kind == "auto_deploy_waiting" && item.Action == "stop":
		text, link = "an automatic stop did not run, so the app keeps running ("+item.State+"). Open the stack.", page
	case item.Kind == "auto_deploy_waiting" && item.Action != "deploy":
		text, link = "an automatic "+action+" did not run ("+item.State+"). Open the stack.", page
	case item.Kind == "auto_deploy_waiting":
		text, link = "an automatic deploy is waiting for you ("+item.State+"). Open the stack.", page
	case item.Kind == "app_broke" && item.State == "fine":
		text, link = "fine again.", page
	case item.Type == StorageLate:
		text, link = lateWords[item.State], page
	case item.Type == RestartsSpent:
		text, link = "still unhealthy after its restarts: "+strings.Join(item.Services, ", ")+". Open the stack.", page
	case item.Kind == "app_broke":
		text, link = "broken: "+strings.Join(item.Services, ", ")+". Open the stack.", page
	case item.Kind == "snapshot_failed":
		text, link = "a snapshot save failed ("+strings.Join(item.Services, ", ")+"). Open the stack's History.", history
	case item.Kind == "rollback":
		text, link = "the update failed and was rolled back. Data was not restored; check the stack.", history
	case item.Kind == "deploy_succeeded":
		text, link = "deployed.", history
	case item.Type == MoveWaiting:
		text, link = "its move to another host stopped and needs you. Open the move.", page
		if name.Stack != "" {
			link += "/move"
		}
	case item.Kind == "deploy_failed" && item.State == "unknown":
		text, link = "deploy outcome unknown. Inspect the target before retrying.", history
	case item.Kind == "deploy_failed" && item.State == "rejected":
		text, link = "the deploy did not run. See Activity for why.", "/activity"
	case item.Kind == "deploy_failed":
		text, link = "deploy failed. Open the stack's History before retrying.", history
	case item.Kind == "backup_failed" && item.State == "unknown":
		text, link = "backup outcome unknown. Inspect the target.", page
	case item.Kind == "backup_failed":
		text, link = "backup failed. Open the stack and run it again.", page
	case item.Kind == "schedule_skipped":
		text, link = "a scheduled "+action+" was skipped. Run it by hand if needed.", page
	default:
		text, link = strings.ToLower(typeWords(item.Kind))+". Open the stack.", page
	}
	if who != "" {
		text = who + ": " + text
	}
	return alertLine{Kind: item.Kind, Stack: name.Stack, Host: host, Text: clip(text, maxAlertLine+40), Link: link}, true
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

// sendAlertRequest reports only the transport result. The error of the client
// names the address, which may be a key, so it is never kept.
func (s *Service) sendAlertRequest(ctx context.Context, d savedDestination, m alertMessage) sinkResult {
	req, e := alertRequest(ctx, d, m)
	if e != nil {
		return sinkResult{category: "The address is not allowed."}
	}
	client, refused := s.client, "The address is not allowed or did not resolve."
	if d.Kind == AlertNtfy || d.Kind == AlertWebhook {
		refused += " If it is on a private network, say so under Edit."
	}
	if d.Private {
		client, refused = s.privateClient, "The address did not resolve, or not to this machine or a private network."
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
func (s *Service) TestAlert(ctx context.Context, id string) (string, error) {
	d, e := s.alertDestination(ctx, id)
	if e != nil {
		return "", e
	}
	m := message(d.Origin, []alertLine{{Kind: "test", Text: "Test from Brine. Alerts reach this destination.", Link: "/settings/alerts"}})
	result := s.sendAlertRequest(ctx, d, m)
	if result.category == "" {
		if _, e = s.db.ExecContext(ctx, "UPDATE alert_destinations SET attempts=0,next_at=0,error='',failed=0 WHERE id=? AND secret=?", id, d.sealed); e != nil {
			return "", storage(e)
		}
		s.alertsLost.Store(false)
	}
	return result.category, nil
}

// startAlert sends the next message beside the worker and says whether there was
// one. A failure of the alert tables waits a minute and never holds up the
// worker's other steps.
func (s *Service) startAlert(ctx context.Context) bool {
	if encodeTime(s.now()) < s.alertPause.Load() {
		return false
	}
	failed := func(e error) {
		if e != nil && ctx.Err() == nil {
			s.alertLost()
			s.alertPause.Store(encodeTime(s.now().Add(time.Minute)))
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
func (s *Service) dueDestination(ctx context.Context) (savedDestination, error) {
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
		res, e := s.db.ExecContext(ctx, "DELETE FROM alert_items WHERE destination=? AND (typeof(due)<>'integer' OR typeof(claimed)<>'integer')", next.ID)
		if e != nil {
			return savedDestination{}, storage(e)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			s.alertLost()
		}
		var due int
		if e := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM alert_items WHERE destination=? AND (claimed=1 OR due<=?)", next.ID, encodeTime(now.Add(-alertWindow))).Scan(&due); e != nil {
			return savedDestination{}, storage(e)
		}
		if due > 0 {
			return next, nil
		}
	}
	return savedDestination{}, nil
}

// sendAlerts sends what waits for d in one message and records how it went.
func (s *Service) sendAlerts(ctx context.Context, d savedDestination) error {
	id, sealed, attempts := d.ID, d.sealed, d.attempts
	// A message being retried keeps its lines; newer ones make the next.
	if _, e := s.db.ExecContext(ctx, "UPDATE alert_items SET claimed=1 WHERE destination=? AND due<=? AND NOT EXISTS(SELECT 1 FROM alert_items WHERE destination=? AND claimed=1)", id, encodeTime(s.now()), id); e != nil {
		return storage(e)
	}
	rows, e := s.db.QueryContext(ctx, "SELECT id,body FROM alert_items WHERE destination=? AND claimed=1 ORDER BY id", id)
	if e != nil {
		return storage(e)
	}
	var ids []int64
	var items []alertItem
	for rows.Next() {
		var row int64
		var body []byte
		var item alertItem
		if e := rows.Scan(&row, &body); e != nil {
			rows.Close()
			return storage(e)
		}
		ids = append(ids, row)
		// A damaged line is dropped with the message.
		if json.Unmarshal(body, &item) != nil {
			s.alertLost()
			continue
		}
		items = append(items, item)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return storage(e)
	}
	var lines []alertLine
	for _, item := range items {
		if line, ok := s.line(ctx, item); ok && slices.Contains(d.Kinds, item.Kind) {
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
	saveCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tx, e := s.db.BeginTx(saveCtx, nil)
	if e != nil {
		return storage(e)
	}
	defer tx.Rollback()
	attempts++
	done := result.category == "" || !result.retry || attempts >= maxAttempts
	next, failed := int64(0), int64(0)
	if result.category != "" {
		failed = encodeTime(s.now())
	}
	if !done {
		next = encodeTime(s.now().Add(max(retryDelay(attempts), result.retryAfter)))
	} else {
		attempts = 0
		for _, row := range ids {
			if _, e = tx.ExecContext(saveCtx, "DELETE FROM alert_items WHERE id=?", row); e != nil {
				return storage(e)
			}
		}
	}
	// Nothing sent says nothing of the destination, and one changed meanwhile
	// keeps its fresh state.
	if len(lines) > 0 {
		if _, e = tx.ExecContext(saveCtx, "UPDATE alert_destinations SET attempts=?,next_at=?,error=?,failed=? WHERE id=? AND secret=?", attempts, next, result.category, failed, id, sealed); e != nil {
			return storage(e)
		}
	}
	if e := tx.Commit(); e != nil {
		return storage(e)
	}
	if len(lines) > 0 && result.category == "" {
		s.alertsLost.Store(false)
	}
	return nil
}
