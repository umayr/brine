package web

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// attentionPanelLimit is how many items the dashboard shows before "show all".
const attentionPanelLimit = 6

// attentionQueue is the queue as the Attention page shows it.
type attentionQueue struct {
	Items []attentionItem
	// Others are listed under their own heading and not counted.
	Others []attentionItem
	// NotRead names the paired hosts whose containers were not read, as
	// "alpha and beta". Reread asks the page to read them once, now.
	NotRead string
	Reread  bool
	// Host is the host filter, or "".
	Host string
	// Hidden are the items a person has hidden, listed under the queue.
	Hidden []hiddenEntry
	hidden []attentionItem
}

func (h *homePages) queueOf(r *http.Request, snap attentionSnapshot) attentionQueue {
	return attentionQueue{Items: oneRowOfNoBackup(snap.Items), Others: snap.Others, NotRead: andWords(snap.NotRead), Reread: snap.Reread,
		Hidden: h.hiddenEntries(r, snap.Hidden), hidden: snap.Hidden}
}

// andWords is "a", "a and b" or "a, b and c".
func andWords(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// attentionOn keeps the items of one host, and those that belong to no host,
// such as Brine's own backup. An item whose host is not known is kept: hiding
// it could make a problem look like none.
func attentionOn(items []attentionItem, scope hostScope, stacks []*store.Stack, at func(*store.Stack) string) []attentionItem {
	if scope.ID == "" {
		return items
	}
	of := map[string]string{}
	for _, s := range stacks {
		of[at(s)] = cmp.Or(s.Host, hostdeploy.LocalHost)
	}
	return slices.DeleteFunc(slices.Clone(items), func(item attentionItem) bool {
		u, err := url.Parse(item.Href)
		if err != nil {
			return false
		}
		id := ""
		parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
		switch {
		case stackOf(u.EscapedPath()) != "":
			id = of[stackOf(u.EscapedPath())]
		case parts[0] == "hosts" && len(parts) > 1:
			id = parts[1]
		case parts[0] == "containers" && len(parts) > 1:
			id = hostdeploy.LocalHost
		case parts[0] == "containers":
			id = u.Query().Get("host")
		}
		return id != "" && !scope.Covers(id)
	})
}

// scopedQueue is the queue of the hosts the filter covers.
func (h *homePages) scopedQueue(r *http.Request, snap attentionSnapshot, scope hostScope) attentionQueue {
	snap.Items = attentionOn(snap.Items, scope, snap.Stacks, h.at)
	snap.Hidden = attentionOn(snap.Hidden, scope, snap.Stacks, h.at)
	snap.Others = attentionOn(snap.Others, scope, snap.Stacks, h.at)
	if scope.ID != "" {
		snap.NotRead = slices.DeleteFunc(slices.Clone(snap.NotRead), func(name string) bool { return name != scope.Name })
		snap.Reread = snap.Reread && scope.ID != hostdeploy.LocalHost
	}
	q := h.queueOf(r, snap)
	q.Host = scope.ID
	return q
}

// attentionHosts reads the paired hosts' containers once, for an
// Attention page someone opened, and answers the queue built with them. A
// read newer than attentionReread is used as it is, and a read already
// running is shared. It is never polled: the answer does not ask again.
func (h *homePages) attentionHosts(w http.ResponseWriter, r *http.Request) {
	if !h.hostsReadAllowed(w, r) {
		return
	}
	scope, ok := h.scoped(w, r)
	if !ok {
		return
	}
	var wg sync.WaitGroup
	for _, host := range h.fleet.dir.List() {
		if host.Refused != "" || !host.Connected || (host.Description != nil && host.Description.GetEngine().GetId() == "") {
			continue
		}
		wg.Go(func() {
			_, _ = h.fleet.engines.ReadWithin(r.Context(), host.ID, kindContainers, attentionReread)
		})
	}
	wg.Wait()
	q := h.scopedQueue(r, h.readAttention(r), scope)
	q.Reread = false
	h.renderPacked(w, r, "attention-queue", q)
}

// liveAllowed is whether r may be sent hosts' metrics, as the stream decides.
func (h *homePages) liveAllowed(r *http.Request) bool {
	return h.Auth.Enabled() && auth.IsAccount(r)
}
