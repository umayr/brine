package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ActionGitPush is a trigger a Git forge calls with its own webhook format. It
// runs the stack's Git auto-deploy.
const ActionGitPush = "git-push"

// maxPushBody bounds a push event. Forges send every commit with its file names.
const maxPushBody = 10 << 20

// maxPushReads is how many push bodies are held at once, and maxTriggerReads
// how many of them one trigger's.
const (
	maxPushReads    = 8
	maxTriggerReads = 2
)

// pushReads counts the push bodies held, in all and by trigger. A trigger that
// holds none has no entry.
type pushReads struct {
	mu        sync.Mutex
	total     int
	byTrigger map[string]int
}

// take gives the trigger a place, or reports that there is none. release frees
// it.
func (p *pushReads) take(id string) (release func(), ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.total >= maxPushReads || p.byTrigger[id] >= maxTriggerReads {
		return nil, false
	}
	if p.byTrigger == nil {
		p.byTrigger = map[string]int{}
	}
	p.total++
	p.byTrigger[id]++
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.total--
		if p.byTrigger[id]--; p.byTrigger[id] == 0 {
			delete(p.byTrigger, id)
		}
	}, true
}

// Push is what a push event says it changed: a branch of a repository, known by
// each of the addresses the forge gives it.
type Push struct {
	Branch string
	URLs   []string
}

// PushMatcher is the part of a TriggerDispatcher that knows a stack's repository.
// Matches reports whether push is to the repository and branch the trigger's
// stack deploys.
type PushMatcher interface {
	Matches(context.Context, Trigger, Push) (bool, error)
}

// PushDeferrer is the part of a TriggerDispatcher that takes on a push that
// was not queued, to act on it soon after.
type PushDeferrer interface {
	Deferred(context.Context, Trigger)
}

// PushSignature is the header value GitHub, Gitea and Forgejo sign a delivery
// with, without its "sha256=".
func PushSignature(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func firstHeader(h http.Header, names ...string) string {
	for _, name := range names {
		if v := h.Get(name); v != "" {
			return v
		}
	}
	return ""
}

// signatureHeader is the signature the delivery carries, or "" when it has none
// that is well formed.
func signatureHeader(h http.Header) string {
	v := h.Get("X-Hub-Signature-256")
	if v != "" {
		var ok bool
		if v, ok = strings.CutPrefix(v, "sha256="); !ok {
			return ""
		}
	} else {
		v = firstHeader(h, "X-Forgejo-Signature", "X-Gitea-Signature")
	}
	if len(v) != 2*sha256.Size {
		return ""
	}
	return v
}

// servePush answers a delivery to a Git push trigger.
func (s *ingress) servePush(w http.ResponseWriter, r *http.Request, id string, dispatcher TriggerDispatcher) {
	reply := func(code int, v map[string]string) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	// Nothing without a signature is read.
	signature := signatureHeader(r.Header)
	if signature == "" {
		reply(401, map[string]string{"error": "webhook authentication failed"})
		return
	}
	if r.Header.Get("Content-Type") != "application/json" {
		reply(415, map[string]string{"error": "set the webhook's content type to application/json"})
		return
	}
	release, ok := s.pushReads.take(id)
	if !ok {
		w.Header().Set("Retry-After", "10")
		reply(429, map[string]string{"error": "webhook admission busy; redeliver later"})
		return
	}
	defer release()
	body, ok := s.readBody(w, r, maxPushBody)
	if !ok {
		return
	}
	event := firstHeader(r.Header, "X-Forgejo-Event", "X-Gitea-Event", "X-GitHub-Event")
	delivery := firstHeader(r.Header, "X-Forgejo-Delivery", "X-Gitea-Delivery", "X-GitHub-Delivery")
	accepted, ignored, err := s.acceptPush(r.Context(), id, event, delivery, signature, body, dispatcher)
	switch {
	case err != nil:
		refuse(w, err)
	case ignored != "":
		reply(200, map[string]string{"status": ignored})
	default:
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(Shown(accepted)[0])
	}
}

// acceptPush authenticates a delivery and queues it. ignored says why an
// authentic delivery starts nothing.
func (s *ingress) acceptPush(ctx context.Context, id, event, delivery, signature string, body []byte, dispatcher TriggerDispatcher) (accepted IncomingRequest, ignored string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	trigger, config, key, err := s.triggerKey(ctx, id)
	if err != nil {
		return accepted, "", err
	}
	defer clear(key)
	// The signature is checked before anything in the body is read.
	if !hmac.Equal([]byte(signature), []byte(PushSignature(key, body))) || trigger.Action != ActionGitPush || !trigger.Enabled || trigger.Expired(s.now()) {
		return accepted, "", ErrUnauthorized
	}
	switch event {
	case "ping":
		return accepted, "ok", nil
	case "push":
	default:
		return accepted, "ignored: not a push", nil
	}
	var payload struct {
		Ref        string `json:"ref"`
		Repository struct {
			CloneURL string `json:"clone_url"`
			SSHURL   string `json:"ssh_url"`
			HTMLURL  string `json:"html_url"`
		} `json:"repository"`
	}
	if !validID(delivery) || json.Unmarshal(body, &payload) != nil {
		return accepted, "", ErrInvalid
	}
	branch, isBranch := strings.CutPrefix(payload.Ref, "refs/heads/")
	if !isBranch {
		return accepted, "ignored: not a branch", nil
	}
	matcher, ok := dispatcher.(PushMatcher)
	if !ok {
		return accepted, "", ErrUnsupported
	}
	repo := payload.Repository
	matches, err := matcher.Matches(ctx, trigger, Push{Branch: branch, URLs: []string{repo.CloneURL, repo.SSHURL, repo.HTMLURL}})
	if err != nil {
		return accepted, "", ErrUnsupported
	}
	if !matches {
		return accepted, "ignored: another repository or branch", nil
	}
	accepted, err = s.admit(ctx, admission{trigger, config, delivery, requestDigest(body)}, dispatcher)
	// Forges do not send again, and what is queued may have pulled already.
	if d, ok := dispatcher.(PushDeferrer); ok && errors.Is(err, ErrBusy) {
		d.Deferred(ctx, trigger)
	}
	return accepted, "", err
}
