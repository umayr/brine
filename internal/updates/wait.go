package updates

// An update rule may wait some days before it takes a new version. Here is what
// that rests on: when Brine first saw each digest, the default days, and which
// later versions were offered before the newest.

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/distribution/reference"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/settingsfile"
)

const (
	// MaxWaitDays is the longest wait, the default's and a rule's.
	MaxWaitDays = 30
	// seenKept is longer than any wait; maxSeen bounds what is kept at all.
	seenKept = 60 * 24 * time.Hour
	maxSeen  = 5000
	// maxPast bounds the versions remembered for each step of an image: one a
	// day through the longest wait.
	maxPast = MaxWaitDays + 1
)

// sighting is when a digest of a repository was first and last seen.
type sighting struct {
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
}

func repository(ref string) string {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return ref
	}
	return named.Name()
}

// DefaultWait is the days a rule that has none of its own waits.
func (c *Checker) DefaultWait() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return settingsfile.Or(c.file.WaitDays, c.st.WaitDays)
}

var ErrWait = errors.New("the wait is between 0 and 30 days")

// SetDefaultWait keeps the days that rules without their own wait.
func (c *Checker) SetDefaultWait(days int) error {
	if days < 0 || days > MaxWaitDays {
		return ErrWait
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.st.WaitDays = days
	return c.save()
}

// FirstSeen is when Brine first saw the digest of ref's repository, which its
// age counts from. One it has no record of is seen only now.
func (c *Checker) FirstSeen(ref, digest string) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.st.Seen[repository(ref)+"@"+digest]; ok {
		return s.First
	}
	return c.now()
}

// see records that the digest is out, whether or not a rule waits.
func (c *Checker) see(ref, digest string, first time.Time) {
	if digest == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := repository(ref) + "@" + digest
	s, ok := c.st.Seen[key]
	if !ok {
		s.First = first
	}
	s.Last = c.now()
	if c.st.Seen == nil {
		c.st.Seen = map[string]sighting{}
	}
	c.st.Seen[key] = s
}

// pruneSeen drops what no check has seen for long; c.mu is held.
func (c *Checker) pruneSeen() (dropped bool) {
	before := len(c.st.Seen)
	maps.DeleteFunc(c.st.Seen, func(_ string, s sighting) bool { return c.now().Sub(s.Last) > seenKept })
	if over := len(c.st.Seen) - maxSeen; over > 0 {
		keys := slices.SortedFunc(maps.Keys(c.st.Seen), func(a, b string) int { return c.st.Seen[a].Last.Compare(c.st.Seen[b].Last) })
		for _, key := range keys[:over] {
			delete(c.st.Seen, key)
		}
	}
	return len(c.st.Seen) != before
}

// fallbacks are the remembered tags to ask about again: for each step the
// newest that will have waited days by the next listing.
func (c *Checker) fallbacks(ref string, past []Newer, days int) (tags []string) {
	if days == 0 {
		return nil
	}
	by := c.now().Add(versionsEvery)
	done := map[string]bool{}
	for _, n := range slices.Backward(past) {
		if !done[n.Step] && !c.FirstSeen(ref, n.Digest).AddDate(0, 0, days).After(by) {
			done[n.Step], tags = true, append(tags, n.Tag)
		}
	}
	return tags
}

// remember is the offers after a listing that answered for listed: asked tags
// it did not answer for are gone from the registry. One of listed with no step
// was asked for, and keeps the step it was offered as.
func remember(past, listed []Newer, asked []string) []Newer {
	answered := func(tag string) bool {
		return slices.ContainsFunc(listed, func(l Newer) bool { return l.Tag == tag })
	}
	out := slices.DeleteFunc(slices.Clone(past), func(n Newer) bool { return slices.Contains(asked, n.Tag) && !answered(n.Tag) })
	for i := range out {
		out[i].Listed = false
	}
	for _, n := range listed {
		if at := slices.IndexFunc(out, func(o Newer) bool { return o.Tag == n.Tag }); at >= 0 {
			out[at].Digest, out[at].Listed = n.Digest, true
		} else if n.Step != "" {
			n.Listed = true
			out = append(out, n)
		}
	}
	count := map[string]int{}
	for i := len(out) - 1; i >= 0; i-- {
		if count[out[i].Step]++; count[out[i].Step] > maxPast {
			out = slices.Delete(out, i, i+1)
		}
	}
	return out
}

// Still asks the registry whether the tag of ref still has the digest, for a
// service that runs the image imageID. Only a clear yes is one. The error says
// that the host could not be asked, or with ErrRegistry that the host could not
// tell.
func (c *Checker) Still(ctx context.Context, s Stack, service, ref, digest, imageID string) (bool, error) {
	d, err := c.source.Deploy(s)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	answer, err := c.source.Ask(ctx, d.Host, &agentapi.CheckImageUpdateRequest{Stack: s.Name, Service: service, Reference: ref, KnownDigest: digest, KnownImageId: imageID})
	if err == nil && answer.GetState() == agentapi.UpdateState_UPDATE_STATE_CANNOT_TELL {
		err = ErrRegistry
	}
	return err == nil && answer.GetState() == agentapi.UpdateState_UPDATE_STATE_UNCHANGED, err
}
